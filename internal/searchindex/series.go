package searchindex

// 本文件是 D1 的「剧集归类」层：series（一部剧一季一行）+ series_resources（剧 ↔ 资源 + 集号判断）。
//
// 三条硬约束（外部评审定的，改代码前先读）：
//  1. discovered_resources 只承担「资源身份」；剧集归属与集数判断住在这里，三者物理分开。
//  2. 推测集号必须可区分且不得参与业务：series_resources.guessed=1 的行，追更 / 自动合并 /
//     下载去重等路径**一律不得读取**它的 episode_number，只许用于展示排序（见 EstablishedEpisodes）。
//  3. 季单独成条：series 唯一键是 (norm_title, season, channel_scope)，S01 与 S02 是两行；
//     图片（kind=photo）不进 series。
//
// 写入必须发生在**采集页事务内**：事务外补写或第二批 UPDATE 会让「资源进库了、剧集没进库」
// 成为可能状态；页事务的 ⑤ 步与 Store.UpsertResource 都在同一 tx 里调本文件。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// 集号来源的置信度。只有 caption / filename 算「明确集号」；另外两档是推测来源。
const (
	confidenceCaption  = 0.9
	confidenceFilename = 0.85
	confidenceContext  = 0.6
	confidenceGuess    = 0.3 // EpisodeSourceSequence：同段连续编号，只用于展示排序
)

// seriesInput 写一条剧集归属所需的全部输入（全部来自已落库的那条资源）。
type seriesInput struct {
	ResourceID string
	Kind       string
	RawName    string
	Caption    string
	SourceID   string
	MessageID  int
	SeenAt     string
}

// seriesWrite 是写入结果：属于哪部剧、集号是多少、这个集号是不是推测的。
type seriesWrite struct {
	SeriesID int64
	Episode  int
	Guessed  bool
}

// SeriesEligible 判断一个资源该不该进 series。
//
// 只收 video / document：图片（photo）的文件名多是 IMG_6025 这类系统名，进 series 只会
// 把「条目数 / 集数」统计口径污染成噪音；音频同理（本期不做）。junk 名（IMG_%、video_%…）
// 直接判为不可归属。
func SeriesEligible(kind, rawName string) bool {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k != kindVideo && k != kindDocument {
		return false
	}
	return !IsJunkName(rawName)
}

// txUpsertSeries 把一条资源归到（剧, 季），并在 series_resources 里写下集号判断。
//
// 调用者必须已经处于写事务里（页事务或 Store.UpsertResource 的事务）。幂等规则：
//   - 已有真实集号（guessed=0）→ 以第一次为准，不覆盖（重复采集同一页不应改判）；
//   - 已有推测集号（guessed=1）且这次仍无集号 → 保留原序号；
//   - 已有推测集号且这次拿到了真实集号 → 单向升级（推测让位给真实）。
func txUpsertSeries(ctx context.Context, tx *sql.Tx, in seriesInput) (seriesWrite, error) {
	var out seriesWrite
	if !SeriesEligible(in.Kind, in.RawName) {
		return out, nil
	}
	title, season, episode, src := Normalize(in.RawName, in.Caption, in.Kind)
	norm := NormalizeTitle(title)
	if norm == "" {
		// 只有集号、没有剧名（文件名就叫 EP12.mp4）——不成剧，静默跳过。
		return out, nil
	}

	now := in.SeenAt
	seriesID, err := ensureSeries(ctx, tx, norm, title, season, now)
	if err != nil {
		return out, err
	}

	var curEp, curGuessed int
	existing := true
	switch err := tx.QueryRowContext(ctx,
		`SELECT episode_number, guessed FROM series_resources
		  WHERE series_id = ? AND resource_id = ?`,
		seriesID, in.ResourceID).Scan(&curEp, &curGuessed); {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		existing = false
	default:
		return out, fmt.Errorf("searchindex: probe series resource: %w", err)
	}

	switch {
	case existing && curGuessed == 0:
		out = seriesWrite{SeriesID: seriesID, Episode: curEp}
	case existing && episode == 0:
		out = seriesWrite{SeriesID: seriesID, Episode: curEp, Guessed: true}
	case existing:
		// 推测 → 真实：单向升级。
		if _, err := tx.ExecContext(ctx, `
UPDATE series_resources
   SET episode_number = ?, episode_source = ?, guessed = 0, confidence = ?
 WHERE series_id = ? AND resource_id = ?`,
			episode, src, confidenceOf(src), seriesID, in.ResourceID); err != nil {
			return out, fmt.Errorf("searchindex: upgrade guessed episode: %w", err)
		}
		out = seriesWrite{SeriesID: seriesID, Episode: episode}
	case episode > 0:
		if _, err := tx.ExecContext(ctx, `
INSERT INTO series_resources
    (series_id, resource_id, episode_number, episode_source, guessed, confidence, release_batch_id)
VALUES (?,?,?,?,0,?,'')`,
			seriesID, in.ResourceID, episode, src, confidenceOf(src)); err != nil {
			return out, fmt.Errorf("searchindex: insert series resource: %w", err)
		}
		out = seriesWrite{SeriesID: seriesID, Episode: episode}
	default:
		seq, batch, err := guessSequence(ctx, tx, seriesID, in)
		if err != nil {
			return out, err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO series_resources
    (series_id, resource_id, episode_number, episode_source, guessed, confidence, release_batch_id)
VALUES (?,?,?,?,1,?,?)`,
			seriesID, in.ResourceID, seq, EpisodeSourceSequence, confidenceGuess, batch); err != nil {
			return out, fmt.Errorf("searchindex: insert guessed series resource: %w", err)
		}
		out = seriesWrite{SeriesID: seriesID, Episode: seq, Guessed: true}
	}

	if err := updateSeriesAggregates(ctx, tx, seriesID, now); err != nil {
		return out, err
	}
	return out, nil
}

// ensureSeries 找到或新建（剧, 季, 频道域）这一行，返回 series.id。
//
// channel_scope 本期恒为 ”：先按「一部剧全频道合并」统计（与归一化试验脚本的口径一致）；
// 字段留着，将来要按频道隔离剧集时改这里的取值即可。
// 剧名以第一次见到的为准，只有旧名是空串时才跟随更新 —— 否则同一部剧的标题会在每次采集后跳动。
func ensureSeries(ctx context.Context, tx *sql.Tx, norm, title string, season int, now string) (int64, error) {
	var id int64
	var curTitle string
	switch err := tx.QueryRowContext(ctx,
		`SELECT id, title FROM series WHERE norm_title = ? AND season = ? AND channel_scope = ''`,
		norm, season).Scan(&id, &curTitle); {
	case err == nil:
		if curTitle == "" && title != "" {
			if _, err := tx.ExecContext(ctx,
				`UPDATE series SET title = ?, updated_at = ? WHERE id = ?`, title, now, id); err != nil {
				return 0, fmt.Errorf("searchindex: update series title: %w", err)
			}
		}
		return id, nil
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.ExecContext(ctx, `
INSERT INTO series
    (norm_title, title, season, channel_scope, resource_count, episode_count,
     first_seen_at, last_seen_at, updated_at)
VALUES (?,?,?,'',0,0,?,?,?)`, norm, title, season, now, now, now)
		if err != nil {
			return 0, fmt.Errorf("searchindex: insert series: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return 0, fmt.Errorf("searchindex: series id: %w", err)
		}
		return id, nil
	default:
		return 0, fmt.Errorf("searchindex: probe series: %w", err)
	}
}

// guessSequence 给「没有明确集号」的资源编一个连续号，并给出它所属的发布批次。
//
// 段（segment）的定义：本剧本季、同一个 source 里，**上一个真实集号锚点之后**的那一段消息。
// 段内按 message_id 升序编号，序号接续（1,2,3…）；遇到新的真实集号锚点，段就换一段、编号
// 从头再来 —— 这就是「第二批同剧消息不得跨批连续编号」。
//
// 时间间隔**只作辅助、不作规则**：频道补档、跨天连载都会让「超过 24 小时即新批次」失效，
// 所以批次 id 只由来源 + 剧 + 锚点 message_id 决定（见 ReleaseBatchID）。
func guessSequence(ctx context.Context, tx *sql.Tx, seriesID int64, in seriesInput) (int, string, error) {
	var anchor sql.NullInt64
	if err := tx.QueryRowContext(ctx, `
SELECT MAX(rs.message_id)
  FROM series_resources sr
  JOIN resource_sources rs ON rs.resource_id = sr.resource_id AND rs.alive = 1
 WHERE sr.series_id = ? AND sr.guessed = 0 AND rs.source_id = ? AND rs.message_id <= ?`,
		seriesID, in.SourceID, in.MessageID).Scan(&anchor); err != nil {
		return 0, "", fmt.Errorf("searchindex: find episode anchor: %w", err)
	}
	lower := int64(0)
	if anchor.Valid {
		lower = anchor.Int64
	}

	var n int
	if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*)
  FROM series_resources sr
  JOIN resource_sources rs ON rs.resource_id = sr.resource_id AND rs.alive = 1
 WHERE sr.series_id = ? AND sr.guessed = 1 AND rs.source_id = ?
   AND rs.message_id > ? AND rs.message_id < ?`,
		seriesID, in.SourceID, lower, in.MessageID).Scan(&n); err != nil {
		return 0, "", fmt.Errorf("searchindex: count guessed in segment: %w", err)
	}
	return n + 1, ReleaseBatchID(in.SourceID, seriesID, lower), nil
}

// ReleaseBatchID 生成「发布批次」标识：同一个真实集号锚点切出来的连续段属于同一批。
//
// 只用来源 + 剧 + 锚点 message_id，不用时间间隔（理由见 guessSequence 的注释）。
func ReleaseBatchID(sourceID string, seriesID, anchorMsgID int64) string {
	return "gb:" + sha1Hex(fmt.Sprintf("gb|%s|%d|%d", sourceID, seriesID, anchorMsgID))
}

// confidenceOf 把集号来源映射到置信度（单一映射，别在别处再写一份）。
func confidenceOf(source string) float64 {
	switch source {
	case EpisodeSourceCaption:
		return confidenceCaption
	case EpisodeSourceFilename:
		return confidenceFilename
	case EpisodeSourceContext:
		return confidenceContext
	case EpisodeSourceSequence:
		return confidenceGuess
	default:
		return 0
	}
}

// updateSeriesAggregates 重算一行的统计列（不累加，直接 count：重复采集天然幂等）。
//
// episode_count 只数**真实集号**（guessed=0）：它是「这部剧有几集」的业务口径，
// 推测号只是展示排序，混进来会让缺集判断失效。
func updateSeriesAggregates(ctx context.Context, tx *sql.Tx, seriesID int64, now string) error {
	if _, err := tx.ExecContext(ctx, `
UPDATE series SET
    resource_count = (SELECT COUNT(*) FROM series_resources WHERE series_id = series.id),
    episode_count  = (SELECT COUNT(DISTINCT episode_number) FROM series_resources
                       WHERE series_id = series.id AND guessed = 0 AND episode_number > 0),
    first_seen_at  = CASE WHEN first_seen_at = '' OR first_seen_at > ? THEN ? ELSE first_seen_at END,
    last_seen_at   = CASE WHEN last_seen_at < ? THEN ? ELSE last_seen_at END,
    updated_at     = ?
 WHERE id = ?`, now, now, now, now, now, seriesID); err != nil {
		return fmt.Errorf("searchindex: update series aggregates: %w", err)
	}
	return nil
}

// EstablishedEpisodes 只返回一部剧的**真实集号**（guessed = 0），升序去重。
//
// **guessed=1 的行不得用于追更 / 自动合并 / 下载去重**：那是同段连续编号出来的展示排序号，
// 和真实集号没有对齐关系（真实第 5 集之后的第一条无集号资源会被标成 1）。任何
// 「有哪些集、缺哪一集、要不要合并」的判断都必须走这个函数。
func (s *Store) EstablishedEpisodes(ctx context.Context, seriesID int64) ([]int, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT episode_number
  FROM series_resources
 WHERE series_id = ? AND guessed = 0 AND episode_number > 0
 ORDER BY episode_number`, seriesID)
	if err != nil {
		return nil, fmt.Errorf("searchindex: established episodes: %w", err)
	}
	defer rows.Close()

	var out []int
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return nil, fmt.Errorf("searchindex: scan episode: %w", err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("searchindex: established episodes: %w", err)
	}
	return out, nil
}

// SeriesRow 是 CLI `-action series` 一行输出。
type SeriesRow struct {
	ID            int64  `json:"id"`
	Title         string `json:"title"`
	NormTitle     string `json:"normTitle"`
	Season        int    `json:"season"`
	ChannelScope  string `json:"channelScope"`
	ResourceCount int    `json:"resourceCount"`
	EpisodeCount  int    `json:"episodeCount"`
	FirstSeenAt   string `json:"firstSeenAt"`
	LastSeenAt    string `json:"lastSeenAt"`
}

// ListSeries 列出剧集（最近活跃在前），limit<=0 时取 50。
func (s *Store) ListSeries(ctx context.Context, limit int) ([]SeriesRow, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, title, norm_title, season, channel_scope, resource_count, episode_count,
       first_seen_at, last_seen_at
  FROM series
 ORDER BY last_seen_at DESC, id ASC
 LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("searchindex: list series: %w", err)
	}
	defer rows.Close()

	out := []SeriesRow{}
	for rows.Next() {
		var r SeriesRow
		if err := rows.Scan(&r.ID, &r.Title, &r.NormTitle, &r.Season, &r.ChannelScope,
			&r.ResourceCount, &r.EpisodeCount, &r.FirstSeenAt, &r.LastSeenAt); err != nil {
			return nil, fmt.Errorf("searchindex: scan series: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("searchindex: list series: %w", err)
	}
	return out, nil
}

// SeriesStats 是 `-action stats` 里 series 相关的可观测数字。
type SeriesStats struct {
	Series          int            `json:"series"`
	SeriesResources int            `json:"seriesResources"`
	Guessed         int            `json:"guessed"`
	WithEpisodes    int            `json:"withEpisodes"`
	EpisodeTotal    int            `json:"episodeTotal"`
	PhotoInSeries   int            `json:"photoInSeries"`
	ByEpisodeSource map[string]int `json:"byEpisodeSource"`
}

// SeriesStats 统计剧集侧的行数与分布。
//
// PhotoInSeries 恒应为 0 —— 它是「图片不进 series」这条原则的现场证据，不是装饰字段。
func (s *Store) SeriesStats(ctx context.Context) (SeriesStats, error) {
	st := SeriesStats{ByEpisodeSource: map[string]int{}}
	if err := s.db.QueryRowContext(ctx, `
SELECT (SELECT COUNT(*) FROM series),
       (SELECT COUNT(*) FROM series_resources),
       (SELECT COUNT(*) FROM series_resources WHERE guessed = 1),
       (SELECT COUNT(*) FROM series WHERE episode_count > 0),
       (SELECT COALESCE(SUM(episode_count),0) FROM series),
       (SELECT COUNT(*) FROM series_resources sr
          JOIN discovered_resources r ON r.id = sr.resource_id
         WHERE r.kind = 'photo')`).
		Scan(&st.Series, &st.SeriesResources, &st.Guessed, &st.WithEpisodes,
			&st.EpisodeTotal, &st.PhotoInSeries); err != nil {
		return st, fmt.Errorf("searchindex: series stats: %w", err)
	}

	rows, err := s.db.QueryContext(ctx, `
SELECT episode_source, COUNT(*) FROM series_resources GROUP BY episode_source ORDER BY episode_source`)
	if err != nil {
		return st, fmt.Errorf("searchindex: series source distribution: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var src string
		var n int
		if err := rows.Scan(&src, &n); err != nil {
			return st, fmt.Errorf("searchindex: scan source distribution: %w", err)
		}
		key := src
		if key == "" {
			key = "none" // 空串表示没有集号，JSON 里给个可读键
		}
		st.ByEpisodeSource[key] = n
	}
	if err := rows.Err(); err != nil {
		return st, fmt.Errorf("searchindex: series source distribution: %w", err)
	}
	return st, nil
}
