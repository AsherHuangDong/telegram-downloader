package searchindex

import (
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// ErrInvalid 表示调用方传入的数据不合法（不会写库）。
var ErrInvalid = errors.New("searchindex: invalid argument")

// Store 是 search_index.db 的访问入口。并发安全由 database/sql 保证。
type Store struct {
	db   *sql.DB
	path string
	// migrationBackup 是本次 Open 期间迁移前的备份路径；没有迁移时为空。
	migrationBackup string
	// migrationBackfill 是本次 Open 期间 v4 全量回填的摘要（没有回填时为空）。
	migrationBackfill string
}

// Open 打开（必要时创建）索引库，并幂等迁移到当前 schema 版本。
//
// 连接参数：
//   - journal_mode(WAL)：读写不互相阻塞，异常退出后可自动恢复；
//   - busy_timeout(5000)：与其它进程（如未来的 tgsearch -mode resources）抢写时等 5s 而不是立刻失败；
//   - synchronous(NORMAL)：WAL 下的常规取舍（崩溃不丢已提交事务，极端断电可能丢最后一笔）。
//
// MaxOpenConns=1：本库的写是批量事务，串行化能彻底避免 SQLITE_BUSY；
// 读走同一个连接足够（Phase B 的查询都是毫秒级）。
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: empty path", ErrInvalid)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("searchindex: mkdir: %w", err)
	}
	dsn := "file:" + filepath.ToSlash(path) +
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("searchindex: open: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("searchindex: ping: %w", err)
	}
	s := &Store{db: db, path: path}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	backup, backfill, err := s.migrate(ctx)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	s.migrationBackup = backup
	s.migrationBackfill = backfill
	return s, nil
}

// Close 关闭连接。
func (s *Store) Close() error { return s.db.Close() }

// Path 返回库文件路径。
func (s *Store) Path() string { return s.path }

// DB 暴露底层连接（只给测试与诊断用）。
func (s *Store) DB() *sql.DB { return s.db }

// MigrationBackup 返回本次 Open 期间 v1 → v2 迁移前的自动备份路径。
//
// 没有发生迁移（全新库、或已经是 v2）时返回空串。迁移前的备份是唯一可回退点，
// 诊断输出应该把它打出来，用户才知道万一要退版本该拿哪个文件。
func (s *Store) MigrationBackup() string { return s.migrationBackup }

// MigrationBackfill 返回本次 Open 期间 v4 全量回填的摘要（一行文本，没有回填时为空）。
//
// 迁移是自动的，用户不需要跑命令，所以摘要必须在 Open 之后打出来 —— 否则「升级完了、
// 剧集表多少行」只有 God 知道。
func (s *Store) MigrationBackfill() string { return s.migrationBackfill }

func nowUTC() string { return time.Now().UTC().Format(time.RFC3339) }

// ---------------------------------------------------------------------------
// 来源频道
// ---------------------------------------------------------------------------

// UpsertSource 写入或更新一个来源频道。
//
// 合并规则（Phase A 定稿）：同一 chat_id 只保留一条；search_channel 解析出 chat_id 后
// 若该 chat 已在库中，则就地升级为 joined_channel，id 不变（历史采集记录保留）。
func (s *Store) UpsertSource(ctx context.Context, src SourceChannel) (string, bool, error) {
	if !src.Kind.Valid() {
		return "", false, fmt.Errorf("%w: kind=%q", ErrInvalid, src.Kind)
	}
	if src.Ref == "" && src.ChatID == 0 && src.Username == "" {
		return "", false, fmt.Errorf("%w: need ref, username or chatId", ErrInvalid)
	}
	now := nowUTC()
	if src.AddedAt == "" {
		src.AddedAt = now
	}
	src.UpdatedAt = now
	if src.CrawlPages <= 0 {
		src.CrawlPages = 5
	}
	if src.CrawlMode == "" {
		src.CrawlMode = "head"
	}
	if src.AccessStatus == "" {
		src.AccessStatus = AccessUnknown
	}

	// 先按 chat_id 找已有记录（仅当 chat_id != 0），否则按 (kind, ref) 找。
	existingID := ""
	if src.ChatID != 0 {
		_ = s.db.QueryRowContext(ctx,
			`SELECT id FROM source_channels WHERE chat_id = ? LIMIT 1`, src.ChatID).Scan(&existingID)
	}
	if existingID == "" {
		_ = s.db.QueryRowContext(ctx,
			`SELECT id FROM source_channels WHERE kind = ? AND ref = ? LIMIT 1`,
			string(src.Kind), src.Ref).Scan(&existingID)
	}

	if existingID != "" {
		// 就地更新（保留 id 与 added_at；kind 可升级 joined）。
		_, err := s.db.ExecContext(ctx, `
UPDATE source_channels SET
    kind = CASE WHEN ? = 'joined_channel' THEN 'joined_channel' ELSE kind END,
    ref = CASE WHEN ref = '' THEN ? ELSE ref END,
    chat_id = CASE WHEN chat_id = 0 THEN ? ELSE chat_id END,
    access_hash = CASE WHEN ? <> 0 THEN ? ELSE access_hash END,
    username = CASE WHEN username = '' THEN ? ELSE username END,
    title = CASE WHEN ? <> '' THEN ? ELSE title END,
    chat_kind = CASE WHEN ? <> '' THEN ? ELSE chat_kind END,
    enabled = ?,
    access_status = CASE WHEN ? <> 'unknown' THEN ? ELSE access_status END,
    crawl_mode = ?, crawl_pages = ?, interval_min = ?,
    updated_at = ?
WHERE id = ?`,
			string(src.Kind), src.Ref, src.ChatID,
			src.AccessHash, src.AccessHash,
			src.Username,
			src.Title, src.Title,
			src.ChatKind, src.ChatKind,
			boolToInt(src.Enabled),
			string(src.AccessStatus), string(src.AccessStatus),
			src.CrawlMode, src.CrawlPages, src.IntervalMin,
			src.UpdatedAt, existingID,
		)
		if err != nil {
			return "", false, fmt.Errorf("searchindex: update source: %w", err)
		}
		return existingID, false, nil
	}

	id := src.ID
	if id == "" {
		id = sourceID(src)
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO source_channels
    (id, kind, ref, chat_id, access_hash, username, title, chat_kind, enabled,
     access_status, crawl_mode, crawl_pages, interval_min, last_crawl_at, last_status,
     cursor_top, cursor_oldest, added_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO NOTHING`,
		id, string(src.Kind), src.Ref, src.ChatID, src.AccessHash, src.Username, src.Title, src.ChatKind,
		boolToInt(src.Enabled), string(src.AccessStatus), src.CrawlMode, src.CrawlPages, src.IntervalMin,
		src.LastCrawlAt, src.LastStatus, src.CursorTop, src.CursorOldest, src.AddedAt, src.UpdatedAt,
	)
	if err != nil {
		return "", false, fmt.Errorf("searchindex: insert source: %w", err)
	}
	return id, true, nil
}

// sourceID 生成稳定 id：joined:<chatID> / search:<username> / search:id:<chatID>。
func sourceID(src SourceChannel) string {
	switch {
	case src.Kind == SourceJoined && src.ChatID != 0:
		return "joined:" + strconv.FormatInt(src.ChatID, 10)
	case src.Username != "":
		return "search:" + strings.ToLower(strings.TrimPrefix(src.Username, "@"))
	case src.ChatID != 0:
		return "search:id:" + strconv.FormatInt(src.ChatID, 10)
	default:
		sum := sha1.Sum([]byte(src.Ref))
		return "ref:" + hex.EncodeToString(sum[:8])
	}
}

// SetSourceEnabled 独立启停单个来源（A/B 两条互不影响）。
func (s *Store) SetSourceEnabled(ctx context.Context, id string, enabled bool) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE source_channels SET enabled = ?, updated_at = ? WHERE id = ?`,
		boolToInt(enabled), nowUTC(), id)
	if err != nil {
		return fmt.Errorf("searchindex: set enabled: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: source %q not found", ErrInvalid, id)
	}
	return nil
}

// ListSources 列出来源；enabledOnly=true 只返回启用的。
func (s *Store) ListSources(ctx context.Context, enabledOnly bool) ([]SourceChannel, error) {
	q := `SELECT id, kind, ref, chat_id, access_hash, username, title, chat_kind, enabled,
                 access_status, crawl_mode, crawl_pages, interval_min, last_crawl_at, last_status,
                 cursor_top, cursor_oldest, added_at, updated_at
          FROM source_channels`
	if enabledOnly {
		q += ` WHERE enabled = 1`
	}
	q += ` ORDER BY kind, id`
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("searchindex: list sources: %w", err)
	}
	defer rows.Close()
	var out []SourceChannel
	for rows.Next() {
		var (
			src     SourceChannel
			kind    string
			access  string
			enabled int
		)
		if err := rows.Scan(&src.ID, &kind, &src.Ref, &src.ChatID, &src.AccessHash, &src.Username,
			&src.Title, &src.ChatKind, &enabled, &access, &src.CrawlMode, &src.CrawlPages,
			&src.IntervalMin, &src.LastCrawlAt, &src.LastStatus, &src.CursorTop, &src.CursorOldest,
			&src.AddedAt, &src.UpdatedAt); err != nil {
			return nil, fmt.Errorf("searchindex: scan source: %w", err)
		}
		src.Kind = SourceKind(kind)
		src.AccessStatus = AccessStatus(access)
		src.Enabled = enabled != 0
		out = append(out, src)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// 消息（幂等批量写 + 事务）
// ---------------------------------------------------------------------------

// WriteStats 是一次批量写的口径。
type WriteStats struct {
	Inserted  int `json:"inserted"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
}

// UpsertMessages 在一个事务里批量写消息。
//
// 幂等：主键 (source_id, message_id)，重复写只更新，不新增行。
// 回滚：任一条不合法（source 为空 / messageID<=0）都会返回错误并整批回滚。
func (s *Store) UpsertMessages(ctx context.Context, msgs []IndexedMessage) (WriteStats, error) {
	var st WriteStats
	if len(msgs) == 0 {
		return st, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return st, fmt.Errorf("searchindex: begin messages tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	existsStmt, err := tx.PrepareContext(ctx,
		`SELECT 1 FROM indexed_messages WHERE source_id = ? AND message_id = ?`)
	if err != nil {
		return st, fmt.Errorf("searchindex: prepare exists: %w", err)
	}
	defer existsStmt.Close()

	writeStmt, err := tx.PrepareContext(ctx, `
INSERT INTO indexed_messages
    (source_id, chat_id, message_id, date, kind, document_id, size, mime, name, caption,
     grouped_id, duration, width, height, fwd_chat_id, fwd_name, fwd_msg_id, edit_date,
     deleted, parse_status, content_key, indexed_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(source_id, message_id) DO UPDATE SET
    chat_id = excluded.chat_id, date = excluded.date, kind = excluded.kind,
    document_id = excluded.document_id, size = excluded.size, mime = excluded.mime,
    name = excluded.name, caption = excluded.caption, grouped_id = excluded.grouped_id,
    duration = excluded.duration, width = excluded.width, height = excluded.height,
    fwd_chat_id = excluded.fwd_chat_id, fwd_name = excluded.fwd_name, fwd_msg_id = excluded.fwd_msg_id,
    edit_date = excluded.edit_date, deleted = excluded.deleted,
    parse_status = excluded.parse_status, content_key = excluded.content_key,
    indexed_at = excluded.indexed_at`)
	if err != nil {
		return st, fmt.Errorf("searchindex: prepare upsert: %w", err)
	}
	defer writeStmt.Close()

	for i, m := range msgs {
		if strings.TrimSpace(m.SourceID) == "" {
			return WriteStats{}, fmt.Errorf("%w: message[%d] empty sourceId", ErrInvalid, i)
		}
		if m.MessageID <= 0 {
			return WriteStats{}, fmt.Errorf("%w: message[%d] messageId=%d", ErrInvalid, i, m.MessageID)
		}
		if m.Parse == "" {
			m.Parse = ParsePending
		}
		if m.IndexedAt == "" {
			m.IndexedAt = nowUTC()
		}
		if m.ContentKey == "" {
			m.ContentKey = ContentKeyDoc(m.DocumentID)
		}

		var one int
		existed := true
		switch err := existsStmt.QueryRowContext(ctx, m.SourceID, m.MessageID).Scan(&one); {
		case err == sql.ErrNoRows:
			existed = false
		case err != nil:
			return WriteStats{}, fmt.Errorf("searchindex: probe message: %w", err)
		}

		if _, err := writeStmt.ExecContext(ctx,
			m.SourceID, m.ChatID, m.MessageID, m.Date, m.Kind, m.DocumentID, m.Size, m.Mime, m.Name,
			m.Caption, m.GroupedID, m.Duration, m.Width, m.Height, m.FwdChatID, m.FwdName, m.FwdMsgID,
			m.EditDate, boolToInt(m.Deleted), string(m.Parse), m.ContentKey, m.IndexedAt,
		); err != nil {
			return WriteStats{}, fmt.Errorf("searchindex: upsert message %s/%d: %w", m.SourceID, m.MessageID, err)
		}
		if existed {
			st.Updated++
		} else {
			st.Inserted++
		}
	}
	if err := tx.Commit(); err != nil {
		return WriteStats{}, fmt.Errorf("searchindex: commit messages: %w", err)
	}
	return st, nil
}

// CountMessages 返回消息行数（可按 source 过滤）。
func (s *Store) CountMessages(ctx context.Context, sourceID string) (int, error) {
	q := `SELECT COUNT(*) FROM indexed_messages`
	args := []any{}
	if sourceID != "" {
		q += ` WHERE source_id = ?`
		args = append(args, sourceID)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// ---------------------------------------------------------------------------
// 资源（三层身份）
// ---------------------------------------------------------------------------

// UpsertResult 是一次资源写入的结果。
type UpsertResult struct {
	ResourceID string `json:"resourceId"`
	Created    bool   `json:"created"`
	Merged     bool   `json:"merged"`  // 通过 content_key(doc:) 合并到已有资源
	Suspect    bool   `json:"suspect"` // 存在同 suspect_key 的其它资源（仅提示，不合并）
	Sources    int    `json:"sources"` // 该资源当前的来源数
}

// UpsertResource 写入一条资源及其来源证据。
//
// 三层判定（不变式 I1/I2/I3）：
//   - ContentKey 非空（doc:<id>）：按 content_key 找已有 → 合并为同一条（source_count 累加），
//     这是唯一允许「跨来源合并」的情形。
//   - ContentKey 为空：**绝不合并**，即使 suspect_key 相同；id 由「疑似键 + 集键 + 版本 +
//     来源证据」共同决定，所以不同消息永不互相吞掉，同消息重复写仍然幂等。
//   - 同 episode_key、不同 quality/codec/subtitle 一律各自成行（不同版本并存）。
func (s *Store) UpsertResource(ctx context.Context, r Resource, srcs []ResourceSource) (UpsertResult, error) {
	var res UpsertResult
	if len(srcs) == 0 {
		return res, fmt.Errorf("%w: resource needs at least one source", ErrInvalid)
	}
	if r.Title == "" && r.NormTitle == "" {
		return res, fmt.Errorf("%w: empty title", ErrInvalid)
	}
	if r.NormTitle == "" {
		r.NormTitle = NormalizeTitle(r.Title)
	}
	if r.SuspectKey == "" {
		r.SuspectKey = SuspectKey(r.Title, r.Size, r.Mime)
	}
	if r.EpisodeKey == "" && r.Episode > 0 {
		r.EpisodeKey = EpisodeKey(r.NormTitle, r.Season, r.Episode)
	}
	if r.ResourceStatus == "" {
		r.ResourceStatus = ResDiscovered
	}
	if r.DownloadStatus == "" {
		r.DownloadStatus = DlNone
	}
	if r.Parse == "" {
		r.Parse = ParseOK
	}
	now := nowUTC()
	if r.FirstSeenAt == "" {
		r.FirstSeenAt = now
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("searchindex: begin resource tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 1) 定位已有资源：doc 型按 content_key 查（唯一），nm 型按证据指纹查（幂等但不合并异源）。
	var existed bool
	if r.ContentKey != "" {
		err := tx.QueryRowContext(ctx,
			`SELECT id FROM discovered_resources WHERE content_key = ? LIMIT 1`,
			r.ContentKey).Scan(&res.ResourceID)
		switch {
		case err == nil:
			existed = true
		case errors.Is(err, sql.ErrNoRows):
			sum := sha1.Sum([]byte(r.ContentKey))
			res.ResourceID = "doc:" + hex.EncodeToString(sum[:])
		default:
			return res, fmt.Errorf("searchindex: find resource by content: %w", err)
		}
	} else {
		// 无内容身份：用「证据指纹」做幂等键，避免不同视频被合并。
		// 指纹包含首条来源证据（source_id + message_id + document_id），因此不同消息 → 不同资源。
		first := srcs[0]
		fp := strings.Join([]string{
			"nm", r.SuspectKey, r.EpisodeKey, r.Quality, r.Codec, r.Subtitle,
			first.SourceID, strconv.Itoa(first.MessageID), strconv.FormatInt(first.DocumentID, 10),
		}, "|")
		sum := sha1.Sum([]byte(fp))
		res.ResourceID = "nm:" + hex.EncodeToString(sum[:])

		var one int
		err := tx.QueryRowContext(ctx,
			`SELECT 1 FROM discovered_resources WHERE id = ?`, res.ResourceID).Scan(&one)
		switch {
		case err == nil:
			existed = true
		case errors.Is(err, sql.ErrNoRows):
		default:
			return res, fmt.Errorf("searchindex: probe resource id: %w", err)
		}
	}
	res.Created = !existed
	res.Merged = existed && r.ContentKey != ""

	// 2) 写资源行（doc 型允许合并更新；nm 型只在同指纹下更新）。
	if _, err := tx.ExecContext(ctx, `
INSERT INTO discovered_resources
    (id, content_key, suspect_key, episode_key, title, norm_title, season, episode,
     quality, codec, subtitle, kind, size, mime, document_id, source_count,
     parse_status, resource_status, download_status, first_seen_at, last_seen_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
    title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE discovered_resources.title END,
    norm_title = CASE WHEN excluded.norm_title <> '' THEN excluded.norm_title ELSE discovered_resources.norm_title END,
    season = CASE WHEN excluded.season <> 0 THEN excluded.season ELSE discovered_resources.season END,
    episode = CASE WHEN excluded.episode <> 0 THEN excluded.episode ELSE discovered_resources.episode END,
    quality = CASE WHEN excluded.quality <> '' THEN excluded.quality ELSE discovered_resources.quality END,
    codec = CASE WHEN excluded.codec <> '' THEN excluded.codec ELSE discovered_resources.codec END,
    subtitle = CASE WHEN excluded.subtitle <> '' THEN excluded.subtitle ELSE discovered_resources.subtitle END,
    size = CASE WHEN excluded.size > 0 THEN excluded.size ELSE discovered_resources.size END,
    mime = CASE WHEN excluded.mime <> '' THEN excluded.mime ELSE discovered_resources.mime END,
    document_id = CASE WHEN excluded.document_id <> 0 THEN excluded.document_id ELSE discovered_resources.document_id END,
    suspect_key = CASE WHEN excluded.suspect_key <> '' THEN excluded.suspect_key ELSE discovered_resources.suspect_key END,
    episode_key = CASE WHEN excluded.episode_key <> '' THEN excluded.episode_key ELSE discovered_resources.episode_key END,
    parse_status = excluded.parse_status,
    resource_status = CASE
        WHEN excluded.resource_status = 'discovered' THEN discovered_resources.resource_status
        ELSE excluded.resource_status END,
    last_seen_at = excluded.last_seen_at`,
		res.ResourceID, r.ContentKey, r.SuspectKey, r.EpisodeKey, r.Title, r.NormTitle, r.Season, r.Episode,
		r.Quality, r.Codec, r.Subtitle, r.Kind, r.Size, r.Mime, r.DocumentID, 1,
		string(r.Parse), string(r.ResourceStatus), string(r.DownloadStatus), r.FirstSeenAt, now,
	); err != nil {
		return res, fmt.Errorf("searchindex: upsert resource: %w", err)
	}

	// 3) 写来源证据（只增/复活，不删行 —— 不变式 I3）。
	for _, src := range srcs {
		if src.MessageID <= 0 || src.SourceID == "" {
			return res, fmt.Errorf("%w: source evidence needs sourceId and messageId", ErrInvalid)
		}
		if src.SeenAt == "" {
			src.SeenAt = now
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO resource_sources
    (resource_id, source_id, chat_id, message_id, document_id, size, name, caption, link, seen_at, alive)
VALUES (?,?,?,?,?,?,?,?,?,?,1)
ON CONFLICT(resource_id, source_id, message_id) DO UPDATE SET
    chat_id = CASE WHEN excluded.chat_id <> 0 THEN excluded.chat_id ELSE resource_sources.chat_id END,
    document_id = CASE WHEN excluded.document_id <> 0 THEN excluded.document_id ELSE resource_sources.document_id END,
    size = CASE WHEN excluded.size > 0 THEN excluded.size ELSE resource_sources.size END,
    name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE resource_sources.name END,
    caption = CASE WHEN excluded.caption <> '' THEN excluded.caption ELSE resource_sources.caption END,
    link = CASE WHEN excluded.link <> '' THEN excluded.link ELSE resource_sources.link END,
    alive = 1,
    seen_at = excluded.seen_at`,
			res.ResourceID, src.SourceID, src.ChatID, src.MessageID, src.DocumentID, src.Size,
			src.Name, src.Caption, src.Link, src.SeenAt,
		); err != nil {
			return res, fmt.Errorf("searchindex: upsert resource source: %w", err)
		}
	}

	// 4) 重算来源数（去重到 source_id 维度）并回写。
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(DISTINCT source_id) FROM resource_sources WHERE resource_id = ? AND alive = 1`,
		res.ResourceID).Scan(&n); err != nil {
		return res, fmt.Errorf("searchindex: count sources: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE discovered_resources SET source_count = ? WHERE id = ?`, n, res.ResourceID); err != nil {
		return res, fmt.Errorf("searchindex: update source count: %w", err)
	}

	// 5) 疑似重复提示：同 suspect_key 的其它资源存在即置 true（绝不合并）。
	if r.SuspectKey != "" {
		var others int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM discovered_resources WHERE suspect_key = ? AND id <> ?`,
			r.SuspectKey, res.ResourceID).Scan(&others); err != nil {
			return res, fmt.Errorf("searchindex: probe suspect: %w", err)
		}
		res.Suspect = others > 0
	}
	res.Sources = n

	// 6) 剧集归属（D1）：与资源行同事务写。这里是**第二条写路径**（测试与备用入口），
	// 必须和采集页事务调用同一个 txUpsertSeries，否则两条路会算出两套剧集数字。
	if _, err := txUpsertSeries(ctx, tx, seriesInput{
		ResourceID: res.ResourceID,
		Kind:       r.Kind,
		RawName:    srcs[0].Name,
		Caption:    srcs[0].Caption,
		SourceID:   srcs[0].SourceID,
		MessageID:  srcs[0].MessageID,
		SeenAt:     now,
	}); err != nil {
		return res, err
	}

	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("searchindex: commit resource: %w", err)
	}
	return res, nil
}

// MarkSourceAlive 把某条来源证据标记为失效（频道删帖），不删行（不变式 I3）。
// 标记后重算该资源的 source_count（只数 alive=1 的来源）。
func (s *Store) MarkSourceAlive(ctx context.Context, resourceID, sourceID string, messageID int, alive bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("searchindex: begin alive tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		`UPDATE resource_sources SET alive = ? WHERE resource_id = ? AND source_id = ? AND message_id = ?`,
		boolToInt(alive), resourceID, sourceID, messageID)
	if err != nil {
		return fmt.Errorf("searchindex: mark alive: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: source evidence %s/%s/%d not found", ErrInvalid, resourceID, sourceID, messageID)
	}
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(DISTINCT source_id) FROM resource_sources WHERE resource_id = ? AND alive = 1`,
		resourceID).Scan(&n); err != nil {
		return fmt.Errorf("searchindex: recount sources: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE discovered_resources SET source_count = ? WHERE id = ?`, n, resourceID); err != nil {
		return fmt.Errorf("searchindex: update source count: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("searchindex: commit alive: %w", err)
	}
	return nil
}

// SetResourceStatus 更新资源状态与下载状态（两者独立列）。
func (s *Store) SetResourceStatus(ctx context.Context, id string, rs ResourceStatus, ds DownloadStatus) error {
	sets := []string{}
	args := []any{}
	if rs != "" {
		sets = append(sets, "resource_status = ?")
		args = append(args, string(rs))
	}
	if ds != "" {
		sets = append(sets, "download_status = ?")
		args = append(args, string(ds))
	}
	if len(sets) == 0 {
		return fmt.Errorf("%w: nothing to update", ErrInvalid)
	}
	args = append(args, id)
	res, err := s.db.ExecContext(ctx, `UPDATE discovered_resources SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		return fmt.Errorf("searchindex: set resource status: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: resource %q not found", ErrInvalid, id)
	}
	return nil
}

// ResourceSources 返回一条资源的全部来源证据（按 seen_at 倒序）。
func (s *Store) ResourceSources(ctx context.Context, resourceID string) ([]ResourceSource, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT resource_id, source_id, chat_id, message_id, document_id, size, name, caption, link, seen_at, alive
  FROM resource_sources WHERE resource_id = ? ORDER BY seen_at DESC, message_id DESC`, resourceID)
	if err != nil {
		return nil, fmt.Errorf("searchindex: list resource sources: %w", err)
	}
	defer rows.Close()
	var out []ResourceSource
	for rows.Next() {
		var (
			rs    ResourceSource
			alive int
		)
		if err := rows.Scan(&rs.ResourceID, &rs.SourceID, &rs.ChatID, &rs.MessageID, &rs.DocumentID,
			&rs.Size, &rs.Name, &rs.Caption, &rs.Link, &rs.SeenAt, &alive); err != nil {
			return nil, fmt.Errorf("searchindex: scan resource source: %w", err)
		}
		rs.Alive = alive != 0
		out = append(out, rs)
	}
	return out, rows.Err()
}

// GetResource 读取一条资源。
func (s *Store) GetResource(ctx context.Context, id string) (Resource, error) {
	var (
		r     Resource
		parse string
		resSt string
		dlSt  string
	)
	err := s.db.QueryRowContext(ctx, `
SELECT id, content_key, suspect_key, episode_key, title, norm_title, season, episode,
       quality, codec, subtitle, kind, size, mime, document_id, source_count,
       parse_status, resource_status, download_status, first_seen_at, last_seen_at
  FROM discovered_resources WHERE id = ?`, id).
		Scan(&r.ID, &r.ContentKey, &r.SuspectKey, &r.EpisodeKey, &r.Title, &r.NormTitle, &r.Season, &r.Episode,
			&r.Quality, &r.Codec, &r.Subtitle, &r.Kind, &r.Size, &r.Mime, &r.DocumentID, &r.SourceCount,
			&parse, &resSt, &dlSt, &r.FirstSeenAt, &r.LastSeenAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return r, fmt.Errorf("%w: resource %q not found", ErrInvalid, id)
		}
		return r, fmt.Errorf("searchindex: get resource: %w", err)
	}
	r.Parse = ParseStatus(parse)
	r.ResourceStatus = ResourceStatus(resSt)
	r.DownloadStatus = DownloadStatus(dlSt)
	return r, nil
}

// CountResources 返回资源行数。
func (s *Store) CountResources(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM discovered_resources`).Scan(&n)
	return n, err
}

// CountResourceSources 返回来源证据行数。
func (s *Store) CountResourceSources(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM resource_sources`).Scan(&n)
	return n, err
}

// FeedItem 是列表展示用的一行（聚合到 episode 的提示字段单独给出，不做合并）。
type FeedItem struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	EpisodeKey     string `json:"episodeKey"`
	Episode        int    `json:"episode"`
	Quality        string `json:"quality"`
	Size           int64  `json:"size"`
	Kind           string `json:"kind"`
	SourceCount    int    `json:"sourceCount"`
	ResourceStatus string `json:"resourceStatus"`
	DownloadStatus string `json:"downloadStatus"`
	LastSeenAt     string `json:"lastSeenAt"`
}

// Feed 按最近发现时间倒序分页。
func (s *Store) Feed(ctx context.Context, limit, offset int) ([]FeedItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, title, episode_key, episode, quality, size, kind, source_count,
       resource_status, download_status, last_seen_at
  FROM discovered_resources
 ORDER BY last_seen_at DESC, id
 LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("searchindex: feed: %w", err)
	}
	defer rows.Close()
	var out []FeedItem
	for rows.Next() {
		var it FeedItem
		if err := rows.Scan(&it.ID, &it.Title, &it.EpisodeKey, &it.Episode, &it.Quality, &it.Size,
			&it.Kind, &it.SourceCount, &it.ResourceStatus, &it.DownloadStatus, &it.LastSeenAt); err != nil {
			return nil, fmt.Errorf("searchindex: scan feed: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// Stats 是库的概况。
type Stats struct {
	SchemaVersion    int            `json:"schemaVersion"`
	Sources          int            `json:"sources"`
	SourcesEnabled   int            `json:"sourcesEnabled"`
	Messages         int            `json:"messages"`
	Resources        int            `json:"resources"`
	ResourceSources  int            `json:"resourceSources"`
	ByResourceStatus map[string]int `json:"byResourceStatus"`
	BySourceKind     map[string]int `json:"bySourceKind"`
}

// Stats 汇总当前库的计数。
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	st := Stats{ByResourceStatus: map[string]int{}, BySourceKind: map[string]int{}}
	var err error
	if st.SchemaVersion, err = SchemaVersion(ctx, s.db); err != nil {
		return st, fmt.Errorf("searchindex: schema version: %w", err)
	}
	if st.Sources, err = scalar(ctx, s.db, `SELECT COUNT(*) FROM source_channels`); err != nil {
		return st, err
	}
	if st.SourcesEnabled, err = scalar(ctx, s.db, `SELECT COUNT(*) FROM source_channels WHERE enabled = 1`); err != nil {
		return st, err
	}
	if st.Messages, err = scalar(ctx, s.db, `SELECT COUNT(*) FROM indexed_messages`); err != nil {
		return st, err
	}
	if st.Resources, err = scalar(ctx, s.db, `SELECT COUNT(*) FROM discovered_resources`); err != nil {
		return st, err
	}
	if st.ResourceSources, err = scalar(ctx, s.db, `SELECT COUNT(*) FROM resource_sources`); err != nil {
		return st, err
	}
	for _, pair := range []struct {
		q   string
		dst map[string]int
	}{
		{`SELECT resource_status, COUNT(*) FROM discovered_resources GROUP BY resource_status`, st.ByResourceStatus},
		{`SELECT kind, COUNT(*) FROM source_channels GROUP BY kind`, st.BySourceKind},
	} {
		rows, err := s.db.QueryContext(ctx, pair.q)
		if err != nil {
			return st, fmt.Errorf("searchindex: stats group: %w", err)
		}
		for rows.Next() {
			var k string
			var n int
			if err := rows.Scan(&k, &n); err != nil {
				rows.Close()
				return st, fmt.Errorf("searchindex: scan stats: %w", err)
			}
			pair.dst[k] = n
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return st, err
		}
	}
	return st, nil
}

// ---------------------------------------------------------------------------
// 采集进度
// ---------------------------------------------------------------------------

// SaveCrawlState 写入（覆盖）某个源的采集进度。
func (s *Store) SaveCrawlState(ctx context.Context, cs CrawlState) error {
	if cs.SourceID == "" {
		return fmt.Errorf("%w: crawl state needs sourceId", ErrInvalid)
	}
	if cs.Phase == "" {
		cs.Phase = "idle"
	}
	if cs.StartedAt == "" {
		cs.StartedAt = nowUTC()
	}
	cs.UpdatedAt = nowUTC()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO crawl_state (source_id, phase, next_offset, scanned, parsed, resources, started_at, updated_at, note)
VALUES (?,?,?,?,?,?,?,?,?)
ON CONFLICT(source_id) DO UPDATE SET
    phase = excluded.phase, next_offset = excluded.next_offset,
    scanned = excluded.scanned, parsed = excluded.parsed, resources = excluded.resources,
    started_at = excluded.started_at, updated_at = excluded.updated_at, note = excluded.note`,
		cs.SourceID, cs.Phase, cs.NextOffset, cs.Scanned, cs.Parsed, cs.Resources, cs.StartedAt, cs.UpdatedAt, cs.Note)
	if err != nil {
		return fmt.Errorf("searchindex: save crawl state: %w", err)
	}
	return nil
}

// LoadCrawlState 读取某个源的采集进度；不存在返回 zero + false。
func (s *Store) LoadCrawlState(ctx context.Context, sourceID string) (CrawlState, bool, error) {
	var cs CrawlState
	err := s.db.QueryRowContext(ctx, `
SELECT source_id, phase, next_offset, scanned, parsed, resources, started_at, updated_at, note
  FROM crawl_state WHERE source_id = ?`, sourceID).
		Scan(&cs.SourceID, &cs.Phase, &cs.NextOffset, &cs.Scanned, &cs.Parsed, &cs.Resources,
			&cs.StartedAt, &cs.UpdatedAt, &cs.Note)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return cs, false, nil
		}
		return cs, false, fmt.Errorf("searchindex: load crawl state: %w", err)
	}
	return cs, true, nil
}

// ---------------------------------------------------------------------------
// 备份 / 恢复 / 自检
// ---------------------------------------------------------------------------

// BackfillReport 是「历史数据补 chat_id」的结果。
type BackfillReport struct {
	// Resources 补上的资源来源行数。
	Resources int64 `json:"resources"`
	// Messages 补上的消息索引行数。
	Messages int64 `json:"messages"`
}

// BackfillChatIDs 把「来源已经有 chat_id、资源/消息行却是 0」的历史数据补齐。
//
// 为什么会有这种历史数据（真实成因，不是假设）：早期采集时 ref 解析出的 chat_id
// 没有回写进 source_channels，页事务就按 src.ChatID=0 写了 resource_sources.chat_id。
// 这些行在资源发现页上看着正常，一旦点下载/预览就报「会话 ID 不能为空」——
// 用户看到的是「明明列表里有、点下去就失败」。
//
// 只在来源自身 chat_id 已知时才回填（来源是 0 的行保持 0，那是真的解析不出来）。
// 全程一个事务 + 一行 maintenance_log 审计。
func (s *Store) BackfillChatIDs(ctx context.Context) (BackfillReport, error) {
	var rep BackfillReport
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return rep, fmt.Errorf("searchindex: begin backfill: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	const fix = `EXISTS (SELECT 1 FROM source_channels sc
	        WHERE sc.id = %s.source_id AND sc.chat_id <> 0)`

	res, err := tx.ExecContext(ctx, `
UPDATE resource_sources
   SET chat_id = (SELECT sc.chat_id FROM source_channels sc WHERE sc.id = resource_sources.source_id)
 WHERE chat_id = 0 AND `+fmt.Sprintf(fix, "resource_sources"))
	if err != nil {
		return rep, fmt.Errorf("searchindex: backfill resources: %w", err)
	}
	rep.Resources, _ = res.RowsAffected()

	msg, err := tx.ExecContext(ctx, `
UPDATE indexed_messages
   SET chat_id = (SELECT sc.chat_id FROM source_channels sc WHERE sc.id = indexed_messages.source_id)
 WHERE chat_id = 0 AND `+fmt.Sprintf(fix, "indexed_messages"))
	if err != nil {
		return rep, fmt.Errorf("searchindex: backfill messages: %w", err)
	}
	rep.Messages, _ = msg.RowsAffected()

	if rep.Resources > 0 || rep.Messages > 0 {
		detail := fmt.Sprintf(`{"resources":%d,"messages":%d}`, rep.Resources, rep.Messages)
		if _, err := tx.ExecContext(ctx, `
INSERT INTO maintenance_log (op, target, detail_json, actor, actor_ref, task_id, at)
VALUES ('backfill_chat_ids','resource_sources',?,'human','','',?)`, detail, nowUTC()); err != nil {
			return rep, fmt.Errorf("searchindex: backfill audit: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return rep, fmt.Errorf("searchindex: commit backfill: %w", err)
	}
	return rep, nil
}

// Backup 用 VACUUM INTO 生成一致性快照（可在库打开状态下执行，不影响读写）。
// 目标文件必须不存在（SQLite 的要求），已存在会被覆盖前先删除。
func (s *Store) Backup(ctx context.Context, dest string) error {
	if strings.TrimSpace(dest) == "" {
		return fmt.Errorf("%w: empty backup path", ErrInvalid)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("searchindex: mkdir backup: %w", err)
	}
	if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("searchindex: clear backup target: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO `+sqlQuote(dest)); err != nil {
		return fmt.Errorf("searchindex: vacuum into: %w", err)
	}
	return nil
}

// Restore 把备份文件恢复成目标库。
//
// 步骤：校验备份（能打开 + integrity_check + 表齐全）→ 复制到 <dst>.tmp → 原子 rename。
// 要求：目标库当前没有被任何进程打开（Windows 下打开中的文件无法替换）。
func Restore(ctx context.Context, backupPath, dstPath string) error {
	if strings.TrimSpace(backupPath) == "" || strings.TrimSpace(dstPath) == "" {
		return fmt.Errorf("%w: empty path", ErrInvalid)
	}
	if err := VerifyFile(ctx, backupPath); err != nil {
		return fmt.Errorf("searchindex: backup not usable: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return fmt.Errorf("searchindex: mkdir restore: %w", err)
	}
	tmp := dstPath + ".tmp"
	if err := copyFile(backupPath, tmp); err != nil {
		return fmt.Errorf("searchindex: copy backup: %w", err)
	}
	if err := os.Rename(tmp, dstPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("searchindex: rename restore: %w", err)
	}
	return nil
}

// Verify 对已打开的库跑 integrity_check。
func (s *Store) Verify(ctx context.Context) error {
	var out string
	if err := s.db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&out); err != nil {
		return fmt.Errorf("searchindex: integrity_check: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(out), "ok") {
		return fmt.Errorf("searchindex: integrity_check failed: %s", out)
	}
	return nil
}

// VerifyFile 打开一个独立的库文件做完整性 + 表结构检查（恢复前预检用）。
func VerifyFile(ctx context.Context, path string) error {
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("searchindex: stat: %w", err)
	}
	dsn := "file:" + filepath.ToSlash(path) + "?_pragma=busy_timeout(2000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("searchindex: open verify: %w", err)
	}
	defer db.Close()
	var out string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&out); err != nil {
		return fmt.Errorf("searchindex: integrity_check: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(out), "ok") {
		return fmt.Errorf("searchindex: integrity_check failed: %s", out)
	}
	// 五张核心表 + 迁移表必须都在。
	want := []string{"schema_migrations", "source_channels", "indexed_messages", "discovered_resources", "resource_sources", "crawl_state"}
	have := map[string]bool{}
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		return fmt.Errorf("searchindex: list tables: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return err
		}
		have[n] = true
	}
	missing := []string{}
	for _, t := range want {
		if !have[t] {
			missing = append(missing, t)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("searchindex: backup missing tables: %s", strings.Join(missing, ","))
	}
	return nil
}

// ---------------------------------------------------------------------------
// 小工具
// ---------------------------------------------------------------------------

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func scalar(ctx context.Context, db *sql.DB, q string, args ...any) (int, error) {
	var n int
	if err := db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("searchindex: scalar: %w", err)
	}
	return n, nil
}

// sqlQuote 把路径转成 SQL 单引号字面量（VACUUM INTO 的路径不支持绑定参数）。
func sqlQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
