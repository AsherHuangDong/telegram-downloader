package searchindex

// 本文件是 v0.3.0 采集内核（Phase C3）。
//
// 分层边界（刻意画死，C4 才接真实现）：
//   - 本文件**不 import 任何 telegram 客户端包**，也不碰 access_hash；它只认三个注入依赖：
//     PageFetcher（取一页消息）、Clock（时间与等待）、以及 *Store（库）。
//   - 「链接 → 可用 peer」是另一个包（internal/telegram.peer_acquire.go）的唯一职责，
//     采集内核拿到的已经是「可读的 source_id」，不再关心 peer 是怎么来的。
//
// 一页一个事务（不变式）：indexed_messages / discovered_resources / resource_sources /
// crawl_state.next_offset 四写同事务，任一失败整页回滚，已提交的前几页保留。
// 这样断点永远指向「完整落库的那一页之后」，不会出现「消息进了库、游标没进库」的半页。

import (
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// 采集上界。20 页 × 100 条 = 2000 条，两条上界先到者停。
const (
	// CrawlMaxPages 单轮最多采多少页。
	CrawlMaxPages = 20
	// CrawlMaxMessages 单轮最多采多少条消息。
	CrawlMaxMessages = 2000
	// CrawlPageSize 每次向 fetcher 要多少条。
	CrawlPageSize = 100
	// crawlFloodRetries FLOOD_WAIT 时同一页最多尝试几次（含首次）。
	crawlFloodRetries = 3
)

// Stopped 取值：本轮为什么停。
const (
	StoppedDone       = "done"       // 已到频道最早
	StoppedPageLimit  = "page_limit" // 撞 20 页上限
	StoppedMsgLimit   = "msg_limit"  // 撞 2000 条上限
	StoppedPermission = "permission" // 频道私有/无效
	StoppedFlood      = "flood"      // FLOOD_WAIT 重试用尽
	StoppedError      = "error"      // 其它错误
)

// crawl_state.phase 取值：本轮采集处在哪个阶段（不是访问结论，后者在 source_channels.access_status）。
//
// C5-1 修一个语义毛病：撞 20 页/2000 条上限时不能留在 running——那会被读成「正在采」，
// 实际是「本轮到点了、还有没采的部分」，所以落 partial，next_offset 指向上界。
const (
	PhaseIdle    = "idle"    // 已到频道最早，本轮采完
	PhaseRunning = "running" // 正在采（每页事务里推进）
	PhasePartial = "partial" // 撞页/条上限，还有未采部分，next_offset 指向未采部分的上界
	PhaseError   = "error"   // 本轮失败（限流/权限/网络），可重试
)

// ErrFloodWait 是 Telegram 的 FLOOD_WAIT 限流。
//
// 用类型而不是字符串：调用方用 errors.As 取 Seconds，绝不解析错误文本。
type ErrFloodWait struct {
	// Seconds 服务端要求等待的秒数。
	Seconds int
}

// Error 实现 error。
func (e *ErrFloodWait) Error() string {
	return fmt.Sprintf("telegram: FLOOD_WAIT %d 秒", e.Seconds)
}

// ErrChannelPrivate 表示频道需要先加入（未加入的群 / 私有频道）才能读。
var ErrChannelPrivate = errors.New("telegram: channel private or join required")

// ErrChannelInvalid 表示频道引用无效或无法解析（无 accessHash 的私有链接、已解散等）。
var ErrChannelInvalid = errors.New("telegram: channel invalid or unresolvable")

// PageEntry 是「一页里的一条消息」，只带采集需要的事实。
type PageEntry struct {
	// MessageID 消息 ID（单调递减翻页键）。
	MessageID int64
	// ChatID 这条消息所在频道的标记 ID（0 表示用 source 的 chat_id）。
	//
	// 历史采集一页只来自一个频道，用 source 的即可；关键词搜索一页可能横跨
	// 好几个频道，必须逐条带上真实的 chat_id，否则资源会挂到错误的频道上，
	// 点下载/预览时定位不到消息。
	ChatID int64
	// Date 消息时间。
	Date time.Time
	// Facts 分类器输入（C2 定稿的四项事实）。
	Facts MsgFacts
	// Links 正文里抽出来的链接（写 listing_hints 用）。
	Links []string
	// DocumentID 媒体文档 ID（C4 的 live fetcher 填；0 表示拿不到）。
	//
	// 它是**内容身份**的唯一可信来源：Telegram 转发不改变 DocumentID，
	// 所以同一条文件从两个源采到必须收敛成 1 行资源（1 资源 N 来源）。
	// 拿不到它时只能退回 nm 指纹（不合并），见 txUpsertResource 的说明。
	DocumentID int64
	// Size 媒体字节数（0 表示未知）。
	Size int64
	// Mime 媒体 MIME（空表示未知）。
	Mime string
}

// PageFetcher 取一页消息。offsetID 是「上界（不含）」，返回 MessageID < offsetID 的消息，
// 按 ID 从大到小（新的在前）。offsetID=0 表示从最新开始。
type PageFetcher interface {
	FetchPage(ctx context.Context, sourceID string, offsetID int64, limit int) ([]PageEntry, error)
}

// Clock 提供时间与等待，测试注入假实现，全程不真 sleep。
type Clock interface {
	Now() time.Time
	Sleep(d time.Duration)
}

// systemClock 是生产实现。
type systemClock struct{}

// Now 返回当前时间。
func (systemClock) Now() time.Time { return time.Now() }

// Sleep 阻塞指定时长。
func (systemClock) Sleep(d time.Duration) { time.Sleep(d) }

// CrawlResult 是一轮采集的结果。
type CrawlResult struct {
	// Pages 实际采了几页。
	Pages int `json:"pages"`
	// Messages 实际扫了几条消息。
	Messages int `json:"messages"`
	// Inserted 新插入的消息行数（重复写为 0）。
	Inserted int `json:"inserted"`
	// Updated 更新已有消息行数。
	Updated int `json:"updated"`
	// Resources 新增的资源行数（合并到已有资源的不计）。
	Resources int `json:"resources"`
	// Hints 新增的文本清单线索行数。
	Hints int `json:"hints"`
	// Stopped 本轮停止原因（见 Stopped* 常量）。
	Stopped string `json:"stopped"`
	// NextOffset 下一轮应从哪个 offset 起（下一页首条的上界）。
	NextOffset int64 `json:"nextOffset"`
}

// Crawler 是采集内核。
type Crawler struct {
	store   *Store
	fetcher PageFetcher
	clock   Clock
	// taskID 是写进 maintenance_log.task_id 的本次进程唯一标识（C4 起由 CLI 注入）。
	// 空串表示「没有进程身份」，此时审计行的 task_id 就是空——只有单元测试会这样。
	taskID string
}

// NewCrawler 组装采集内核；fetcher 与 clock 必须由调用方注入（C4 用真实现，测试用假实现）。
func NewCrawler(store *Store, fetcher PageFetcher, clock Clock) *Crawler {
	if clock == nil {
		clock = systemClock{}
	}
	return &Crawler{store: store, fetcher: fetcher, clock: clock}
}

// sourceRow 是采集需要的源元数据。
type sourceRow struct {
	ChatID       int64
	CursorTop    int64
	AccessStatus string
	RetryCount   int
}

// SetTaskID 设置写进 maintenance_log.task_id 的进程标识（采集自动操作 actor=system）。
//
// 为什么不放进 NewCrawler：PageEntry / PageFetcher / NewCrawler 是 C3 定稿的接口，
// 这里只做一个可选的补充设置，既有调用方与测试一行都不用改。
func (c *Crawler) SetTaskID(id string) {
	if c == nil {
		return
	}
	c.taskID = strings.TrimSpace(id)
}

// loadSource 读源元数据（只取采集要用的列）。
func (c *Crawler) loadSource(ctx context.Context, sourceID string) (sourceRow, error) {
	var s sourceRow
	err := c.store.DB().QueryRowContext(ctx, `
SELECT chat_id, cursor_top, access_status, retry_count
  FROM source_channels WHERE id = ?`, sourceID).
		Scan(&s.ChatID, &s.CursorTop, &s.AccessStatus, &s.RetryCount)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return s, fmt.Errorf("%w: source %q not found", ErrInvalid, sourceID)
		}
		return s, fmt.Errorf("searchindex: load source: %w", err)
	}
	return s, nil
}

// CrawlOnce 从 crawl_state.next_offset 起采一轮。
//
// 返回的 error 只在「需要调用方处理」的失败上非空（permission / flood / 其它错误），
// 正常停止（done / page_limit / msg_limit）返回 nil error，原因看 CrawlResult.Stopped。
func (c *Crawler) CrawlOnce(ctx context.Context, sourceID string) (CrawlResult, error) {
	var res CrawlResult
	if c == nil || c.store == nil || c.fetcher == nil {
		return res, fmt.Errorf("%w: crawler not initialised", ErrInvalid)
	}
	if strings.TrimSpace(sourceID) == "" {
		return res, fmt.Errorf("%w: empty sourceId", ErrInvalid)
	}

	src, err := c.loadSource(ctx, sourceID)
	if err != nil {
		return res, err
	}

	// 断点：只信 crawl_state.next_offset，绝不从 0 重来（否则每轮都重扫全频道）。
	cs, _, err := c.store.LoadCrawlState(ctx, sourceID)
	if err != nil {
		return res, err
	}
	offset := int64(cs.NextOffset)
	res.NextOffset = offset

	for res.Pages < CrawlMaxPages && res.Messages < CrawlMaxMessages {
		limit := CrawlPageSize
		if remain := CrawlMaxMessages - res.Messages; remain < limit {
			limit = remain
		}

		entries, ferr := c.fetchPage(ctx, sourceID, offset, limit)
		if ferr != nil {
			return c.stopOnFetchError(ctx, sourceID, src, res, ferr)
		}
		if len(entries) == 0 {
			res.Stopped = StoppedDone
			break
		}

		// 下一页的 offset = 本页最末（最小）的消息 ID，即第 21 页/第 2001 条的首条上界。
		nextOffset := entries[len(entries)-1].MessageID
		written, werr := c.writePage(ctx, sourceID, src, entries, nextOffset, true)
		if werr != nil {
			res.Stopped = StoppedError
			phaseErr := c.setStatePhase(context.WithoutCancel(ctx), sourceID, PhaseError, werr.Error())
			return res, errors.Join(werr, phaseErr)
		}
		res.Pages++
		res.Messages += len(entries)
		res.Inserted += written.inserted
		res.Updated += written.updated
		res.Resources += written.resources
		res.Hints += written.hints
		offset = nextOffset
		res.NextOffset = nextOffset

		if res.Pages >= CrawlMaxPages {
			res.Stopped = StoppedPageLimit
			break
		}
		if res.Messages >= CrawlMaxMessages {
			res.Stopped = StoppedMsgLimit
			break
		}
	}

	if res.Stopped == "" {
		// 走出循环但既没 done 也没撞上限（理论上不会发生）——按页上限处理。
		res.Stopped = StoppedDone
	}

	// 游标对账：cursor_top 与索引表不一致时以索引表为准，并留审计行。
	if err := c.reconcileCursor(ctx, sourceID); err != nil {
		return res, err
	}
	// 收尾 phase：done → idle；撞上限 → partial（next_offset 已指向未采部分的上界）。
	// flood / permission / error 三种在 stopOnFetchError 里已经落 error，这里不覆盖。
	switch res.Stopped {
	case StoppedDone:
		if err := c.setStatePhase(ctx, sourceID, PhaseIdle, ""); err != nil {
			return res, err
		}
	case StoppedPageLimit, StoppedMsgLimit:
		if err := c.setStatePhase(ctx, sourceID, PhasePartial, ""); err != nil {
			return res, err
		}
	}
	return res, nil
}

// SearchWriteResult 是一页搜索结果落库后的统计。
type SearchWriteResult struct {
	Inserted  int `json:"inserted"`
	Updated   int `json:"updated"`
	Resources int `json:"resources"`
	Hints     int `json:"hints"`
}

// IngestSearchPage 把「关键词搜索命中得一页消息」写进库。
//
// 与 CrawlOnce 的差别只有两点，都是搜索这种形态本身决定的：
//   - 一页里的消息可能来自多个频道，所以逐条用 PageEntry.ChatID 定位频道；
//   - 不推进历史游标（next_offset/cursor_top），理由见 writePage 的说明。
//
// 资源身份仍然按 DocumentID 收敛，所以同一部剧从「已加入频道」和「搜索频道」
// 命中的同一条文件只会落成 1 行资源、多个来源 —— 这就是两条腿合成一份资源的地方。
func (c *Crawler) IngestSearchPage(ctx context.Context, sourceID string, entries []PageEntry) (SearchWriteResult, error) {
	var res SearchWriteResult
	if len(entries) == 0 {
		return res, nil
	}
	src, err := c.loadSource(ctx, sourceID)
	if err != nil {
		return res, err
	}
	st, err := c.writePage(ctx, sourceID, src, entries, 0, false)
	if err != nil {
		return res, err
	}
	res.Inserted = st.inserted
	res.Updated = st.updated
	res.Resources = st.resources
	res.Hints = st.hints
	return res, nil
}

// stopOnFetchError 处理取页失败：区分限流 / 权限 / 其它。
//
// R6 起所有状态写入的错误都**必须向上走**：一旦落库失败（例如 CHECK 挡掉了新枚举值），
// 调用方会拿到错误而不是「打印了、库里没变」的假象。多个错误用 errors.Join 合并。
func (c *Crawler) stopOnFetchError(ctx context.Context, sourceID string, src sourceRow,
	res CrawlResult, err error) (CrawlResult, error) {

	var flood *ErrFloodWait
	switch {
	case errors.As(err, &flood):
		// 重试用尽：不前进 offset，记 error + last_error_kind=flood，等下一轮再来。
		res.Stopped = StoppedFlood
		persistErr := c.recordSourceError(ctx, sourceID, ErrKindFlood, src.RetryCount)
		phaseErr := c.setStatePhase(ctx, sourceID, PhaseError, err.Error())
		return res, errors.Join(err, persistErr, phaseErr)

	case errors.Is(err, ErrChannelPrivate):
		// R3-2：join_required 是**可恢复**状态（用户去 GUI 加入后重探就能读），
		// 所以只记状态、不软删该源的证据行。软删会让资源从可用列表里直接消失，
		// 等用户加回来还得靠重扫重建，代价远大于留一行「源当前不可读」。
		res.Stopped = StoppedPermission
		persistErr := c.setAccessStatus(ctx, sourceID, AccessJoinRequired)
		phaseErr := c.setStatePhase(ctx, sourceID, PhaseError, err.Error())
		return res, errors.Join(err, persistErr, phaseErr)

	case errors.Is(err, ErrChannelInvalid):
		// 频道确实没了（CHANNEL_INVALID / 已解散 / 链接无法解析）→ 允许软删证据，
		// 但只标 alive=0、不删行（不变式 I3），并留 soft_delete 审计。
		res.Stopped = StoppedPermission
		persistErr := c.setAccessStatus(ctx, sourceID, AccessInvalid)
		delErr := c.softDeleteSource(ctx, sourceID, "invalid")
		phaseErr := c.setStatePhase(ctx, sourceID, PhaseError, err.Error())
		return res, errors.Join(err, persistErr, delErr, phaseErr)

	default:
		res.Stopped = StoppedError
		// 客户端不可达（断网 / DNS / 连不上）与服务端取不到要分开记：
		// 前者按派单口径**不计入退避次数**（见 reachability.go），后者照旧推进阶梯。
		kind := ClassifyFetchErrorKind(err)
		persistErr := c.recordSourceError(ctx, sourceID, kind, src.RetryCount)
		note := err.Error()
		if kind == ErrKindOffline {
			note = "客户端不可达，本次不计入重探退避：" + note
		}
		// 网络类错误也要把 phase 落成 error：留在 running 会被读成「还在采」。
		phaseErr := c.setStatePhase(ctx, sourceID, PhaseError, note)
		return res, errors.Join(err, persistErr, phaseErr)
	}
}

// fetchPage 取一页，FLOOD_WAIT 时按 clock.Sleep 等待后重试同一页（最多 crawlFloodRetries 次）。
func (c *Crawler) fetchPage(ctx context.Context, sourceID string, offset int64, limit int) ([]PageEntry, error) {
	var last error
	for attempt := 1; attempt <= crawlFloodRetries; attempt++ {
		entries, err := c.fetcher.FetchPage(ctx, sourceID, offset, limit)
		if err == nil {
			return entries, nil
		}
		var flood *ErrFloodWait
		if !errors.As(err, &flood) {
			return nil, err
		}
		last = err
		if attempt == crawlFloodRetries {
			break
		}
		wait := flood.Seconds
		if wait <= 0 {
			wait = 1
		}
		c.clock.Sleep(time.Duration(wait) * time.Second)
	}
	return nil, last
}

// pageWriteStats 是一页实际写了什么。
type pageWriteStats struct {
	inserted  int
	updated   int
	resources int
	hints     int
}

// writePage 把一个页面整体写入，全部在**一个事务**里：
// 消息 + 资源 + 来源证据 + 清单线索 + crawl_state(next_offset/cursor_top)。
//
// advance=false 表示「只把数据写进库，别动历史游标」：关键词搜索的结果跨频道、
// 按相关性排序，它的最大 message_id 跟「这个频道扫到哪了」毫无关系，写进
// cursor_top 会让下一次历史采集以为已经扫到很高的位置而漏掉中间的消息。
func (c *Crawler) writePage(ctx context.Context, sourceID string, src sourceRow,
	entries []PageEntry, nextOffset int64, advance bool) (pageWriteStats, error) {

	var st pageWriteStats
	tx, err := c.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return st, fmt.Errorf("searchindex: begin page tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := c.clock.Now().UTC().Format(time.RFC3339)
	cursorTop := src.CursorTop
	var seriesIn []seriesInput

	for _, e := range entries {
		if e.MessageID <= 0 {
			// 整页作废：这是测试注入失败路径的入口，也是真实数据异常的保护。
			return pageWriteStats{}, fmt.Errorf("%w: page entry has messageId=%d", ErrInvalid, e.MessageID)
		}
		if e.MessageID > cursorTop {
			cursorTop = e.MessageID
		}

		class := Classify(e.Facts)
		msgID := int(e.MessageID)
		// 逐条取 chat_id：搜索页跨频道，历史页回落到 source 的频道。
		chatID := src.ChatID
		if e.ChatID != 0 {
			chatID = e.ChatID
		}

		// ① 索引行（所有类别都留档，文本类也留，便于复查与人工复核）。
		existed, err := txUpsertMessage(ctx, tx, sourceID, chatID, msgID, e, class, now)
		if err != nil {
			return st, err
		}
		if existed {
			st.updated++
		} else {
			st.inserted++
		}

		// ② 资源行：只有四类媒体才产资源；文本三类永不产资源。
		if IsResourceClass(class) {
			resID, created, err := txUpsertResource(ctx, tx, sourceID, chatID, msgID, e, class, now)
			if err != nil {
				return st, err
			}
			if created {
				st.resources++
			}
			// 剧集归属的输入先攒着，等整页写完再按 message_id 升序处理（见 ⑤）。
			seriesIn = append(seriesIn, seriesInput{
				ResourceID: resID,
				Kind:       strings.ToLower(strings.TrimSpace(e.Facts.MediaKind)),
				RawName:    e.Facts.FileName,
				Caption:    e.Facts.Text,
				SourceID:   sourceID,
				MessageID:  msgID,
				SeenAt:     now,
			})
		}

		// ③ 清单线索：只有 text_listing 写 listing_hints（unknown_text 证据不足，不写）。
		if WantsListingHint(class) {
			isNew, err := txUpsertListingHint(ctx, tx, sourceID, msgID, e, now)
			if err != nil {
				return st, err
			}
			if isNew {
				st.hints++
			}
		}
	}

	// ⑤ 剧集归属（D1）：series / series_resources **必须**在同一页事务里写完 ——
	// 事务外补写或第二批 UPDATE 会让「资源进库了、剧集没进库」成为可能状态。
	// 按 message_id 升序处理，让页内「无明确集号」的连续段编号接续（1,2,3…）。
	sort.SliceStable(seriesIn, func(i, j int) bool { return seriesIn[i].MessageID < seriesIn[j].MessageID })
	for _, in := range seriesIn {
		if _, err := txUpsertSeries(ctx, tx, in); err != nil {
			return st, err
		}
	}

	// ④ crawl_state：next_offset / cursor_top 与本页数据同事务落库。
	// 搜索页（advance=false）保留库里原有的游标，只累计消息数。
	if advance {
		if err := txUpsertCrawlState(ctx, tx, sourceID, nextOffset, cursorTop, len(entries), now); err != nil {
			return st, err
		}
	}

	if err := tx.Commit(); err != nil {
		return st, fmt.Errorf("searchindex: commit page: %w", err)
	}
	return st, nil
}

// txUpsertMessage 写一条索引行，返回「之前是否已存在」。
//
// parse_status 的取值见 parseStatusOf 的说明（v2 CHECK 约束限制了可选值）。
func txUpsertMessage(ctx context.Context, tx *sql.Tx, sourceID string, chatID int64, msgID int,
	e PageEntry, class MsgClass, now string) (bool, error) {

	var one int
	existed := true
	switch err := tx.QueryRowContext(ctx,
		`SELECT 1 FROM indexed_messages WHERE source_id = ? AND message_id = ?`,
		sourceID, msgID).Scan(&one); {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		existed = false
	default:
		return false, fmt.Errorf("searchindex: probe message: %w", err)
	}

	name := e.Facts.FileName
	caption := ""
	if !e.Facts.HasMedia {
		caption = e.Facts.Text
	}
	kind := strings.ToLower(strings.TrimSpace(e.Facts.MediaKind))
	date := e.Date
	if date.IsZero() {
		date = c1Time(now)
	}

	// 内容身份：只有「会进资源表的四类媒体」且拿到 DocumentID 才写 doc:<id>。
	// 文本三类与 webpage 恒为空 —— 守住不变式「content_key <> '' ⇒ 该内容必有 resource_sources 行」，
	// 因为同一事务里 IsResourceClass 为真才会去写资源行。
	contentKey := contentKeyOf(class, e)

	if _, err := tx.ExecContext(ctx, `
INSERT INTO indexed_messages
    (source_id, chat_id, message_id, date, kind, document_id, size, mime, name, caption,
     grouped_id, duration, width, height, fwd_chat_id, fwd_name, fwd_msg_id, edit_date,
     deleted, parse_status, content_key, indexed_at)
VALUES (?,?,?,?,?,?,?,?,?,?,0,0,0,0,0,'',0,0,0,?,?,?)
ON CONFLICT(source_id, message_id) DO UPDATE SET
    chat_id = excluded.chat_id, date = excluded.date, kind = excluded.kind,
    document_id = excluded.document_id, size = excluded.size, mime = excluded.mime,
    name = excluded.name, caption = excluded.caption,
    parse_status = excluded.parse_status, content_key = excluded.content_key,
    indexed_at = excluded.indexed_at`,
		sourceID, chatID, msgID, date.Unix(), kind, e.DocumentID, e.Size, e.Mime, name, caption,
		string(parseStatusOf(class)), contentKey, now,
	); err != nil {
		return false, fmt.Errorf("searchindex: upsert message %s/%d: %w", sourceID, msgID, err)
	}
	return existed, nil
}

// contentKeyOf 返回一条消息的内容身份：只有资源类媒体且 DocumentID > 0 才给 doc:<id>。
func contentKeyOf(class MsgClass, e PageEntry) string {
	if !IsResourceClass(class) || e.DocumentID <= 0 {
		return ""
	}
	return ContentKeyDoc(e.DocumentID)
}

// parseStatusOf 把分类映射到 indexed_messages.parse_status（R6 起写真实枚举值）。
//
// 完整映射表（v3 CHECK 允许 pending/parsed/skipped/failed/needs_review/skipped_listing）：
//
//	video / audio / document / photo → parsed
//	unknown_text                     → needs_review    （疑似清单但证据不足，待人工复核）
//	text_listing                     → skipped_listing （文本清单：线索进 listing_hints）
//	text_note                        → skipped_listing （文本备注：确认不是清单）
//	webpage                          → skipped         （外链页面，既非资源也非清单文本）
//
// **text_listing 与 text_note 落库值相同，区分靠 listing_hints**：同一 (source_id, message_id)
// 在 listing_hints 里有行 ⇔ 它被判成 text_listing；没有行 ⇔ text_note。
// 重建用的查询（crawler_test 的 TestR3TextClassRebuildFromJoin 钉住）：
//
//	SELECT m.message_id,
//	       CASE WHEN h.message_id IS NOT NULL THEN 'text_listing'
//	            WHEN m.parse_status = 'needs_review' THEN 'unknown_text'
//	            WHEN m.parse_status = 'skipped_listing' THEN 'text_note'
//	       END AS class
//	  FROM indexed_messages m
//	  LEFT JOIN listing_hints h
//	         ON h.source_id = m.source_id AND h.message_id = m.message_id;
//
// 也就是说「清单」的权威证据仍是 listing_hints，parse_status 只承担「有没有被跳过、为什么」。
func parseStatusOf(class MsgClass) ParseStatus {
	switch class {
	case ClassVideo, ClassAudio, ClassDocument, ClassPhoto:
		return ParseOK
	case ClassUnknownText:
		return ParseNeedsReview
	case ClassTextListing, ClassTextNote:
		return ParseSkippedListing
	default:
		// webpage 等：不解析、也不是清单。
		return ParseSkip
	}
}

// txUpsertResource 写资源行 + 来源证据，返回（资源 id, 是否新建）。
//
// 返回资源 id 是为了让页事务里的第 ⑤ 步（剧集归属）在同事务内拿到它 ——
// series_resources 的 resource_id 必须和 discovered_resources 的 id 指向同一行，
// 不能出事务再按标题反查。
//
// 身份规则与 Store.UpsertResource 一致（同一套键函数），但必须在本页事务里执行，
// 所以这里自带 SQL 副本；一致性由 crawler_test 的「与 Store 路径同 id」用例守住。
//
// 两条路（R3-1）：
//  1. **强身份**（DocumentID > 0）：content_key = doc:<id>。先按 content_key 查已有行，
//     查到就直接复用它的 id、只追加 resource_sources 并重算 source_count ——
//     这就是「同一文件跨两个源只成 1 行资源」。**不能**依赖 INSERT ... ON CONFLICT(id)，
//     因为 ux_resource_content 是另一条唯一约束，插第二条会直接报 UNIQUE 冲突。
//  2. **弱身份**（DocumentID <= 0）：content_key 留空，id 走 nm 指纹。指纹里刻意拼了
//     source_id + message_id + document_id：没有内容身份时只能保证「同一条来源消息重复写幂等」，
//     绝不把不同消息误合并成同一资源（宁多行，不吞行）。
func txUpsertResource(ctx context.Context, tx *sql.Tx, sourceID string, chatID int64, msgID int,
	e PageEntry, class MsgClass, now string) (string, bool, error) {

	title := strings.TrimSpace(e.Facts.FileName)
	if title == "" {
		title = firstLine(e.Facts.Text)
	}
	if title == "" {
		title = fmt.Sprintf("msg-%d", msgID)
	}
	norm := NormalizeTitle(title)
	suspectKey := SuspectKey(title, e.Size, e.Mime)
	contentKey := contentKeyOf(class, e)

	var resourceID string
	var existed bool

	if contentKey != "" {
		switch err := tx.QueryRowContext(ctx,
			`SELECT id FROM discovered_resources WHERE content_key = ? LIMIT 1`,
			contentKey).Scan(&resourceID); {
		case err == nil:
			existed = true // 跨源命中：复用这一行
		case errors.Is(err, sql.ErrNoRows):
			resourceID = "doc:" + sha1Hex(contentKey)
			existed = false
		default:
			return "", false, fmt.Errorf("searchindex: probe resource by content key: %w", err)
		}
	} else {
		fp := strings.Join([]string{
			"nm", suspectKey, "", "", "", "",
			sourceID, fmt.Sprint(msgID), fmt.Sprint(e.DocumentID),
		}, "|")
		resourceID = "nm:" + sha1Hex(fp)

		var one int
		switch err := tx.QueryRowContext(ctx,
			`SELECT 1 FROM discovered_resources WHERE id = ?`, resourceID).Scan(&one); {
		case err == nil:
			existed = true
		case errors.Is(err, sql.ErrNoRows):
			existed = false
		default:
			return "", false, fmt.Errorf("searchindex: probe resource: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO discovered_resources
    (id, content_key, suspect_key, episode_key, title, norm_title, season, episode,
     quality, codec, subtitle, kind, size, mime, document_id, source_count,
     parse_status, resource_status, download_status, first_seen_at, last_seen_at)
VALUES (?,?,?,'',?,?,0,0,'','','',?,?,?,?,1,?,'discovered','none',?,?)
ON CONFLICT(id) DO UPDATE SET
    content_key = CASE WHEN excluded.content_key <> '' THEN excluded.content_key ELSE discovered_resources.content_key END,
    suspect_key = CASE WHEN excluded.suspect_key <> '' THEN excluded.suspect_key ELSE discovered_resources.suspect_key END,
    title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE discovered_resources.title END,
    norm_title = CASE WHEN excluded.norm_title <> '' THEN excluded.norm_title ELSE discovered_resources.norm_title END,
    kind = CASE WHEN excluded.kind <> '' THEN excluded.kind ELSE discovered_resources.kind END,
    size = CASE WHEN excluded.size > 0 THEN excluded.size ELSE discovered_resources.size END,
    mime = CASE WHEN excluded.mime <> '' THEN excluded.mime ELSE discovered_resources.mime END,
    document_id = CASE WHEN excluded.document_id > 0 THEN excluded.document_id ELSE discovered_resources.document_id END,
    last_seen_at = excluded.last_seen_at`,
		resourceID, contentKey, suspectKey, title, norm,
		strings.ToLower(strings.TrimSpace(e.Facts.MediaKind)),
		e.Size, e.Mime, e.DocumentID, string(ParseOK), now, now,
	); err != nil {
		return "", false, fmt.Errorf("searchindex: upsert resource: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO resource_sources
    (resource_id, source_id, chat_id, message_id, document_id, size, name, caption, link, seen_at, alive)
VALUES (?,?,?,?,?,?,?,?,'',?,1)
ON CONFLICT(resource_id, source_id, message_id) DO UPDATE SET
    chat_id = CASE WHEN excluded.chat_id <> 0 THEN excluded.chat_id ELSE resource_sources.chat_id END,
    document_id = CASE WHEN excluded.document_id > 0 THEN excluded.document_id ELSE resource_sources.document_id END,
    size = CASE WHEN excluded.size > 0 THEN excluded.size ELSE resource_sources.size END,
    name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE resource_sources.name END,
    caption = CASE WHEN excluded.caption <> '' THEN excluded.caption ELSE resource_sources.caption END,
    alive = 1,
    seen_at = excluded.seen_at`,
		resourceID, sourceID, chatID, msgID, e.DocumentID, e.Size,
		e.Facts.FileName, e.Facts.Text, now,
	); err != nil {
		return "", false, fmt.Errorf("searchindex: upsert resource source: %w", err)
	}

	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(DISTINCT source_id) FROM resource_sources WHERE resource_id = ? AND alive = 1`,
		resourceID).Scan(&n); err != nil {
		return "", false, fmt.Errorf("searchindex: count sources: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE discovered_resources SET source_count = ? WHERE id = ?`, n, resourceID); err != nil {
		return "", false, fmt.Errorf("searchindex: update source count: %w", err)
	}
	return resourceID, !existed, nil
}

// txUpsertListingHint 写一条文本清单线索，返回「是否新建」。三条文本类里只有 text_listing 会走到这。
func txUpsertListingHint(ctx context.Context, tx *sql.Tx, sourceID string, msgID int,
	e PageEntry, now string) (bool, error) {

	var one int
	existed := true
	switch err := tx.QueryRowContext(ctx,
		`SELECT 1 FROM listing_hints WHERE source_id = ? AND message_id = ?`,
		sourceID, msgID).Scan(&one); {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		existed = false
	default:
		return false, fmt.Errorf("searchindex: probe hint: %w", err)
	}

	links, err := json.Marshal(nonNilStrings(e.Links))
	if err != nil {
		return false, fmt.Errorf("searchindex: marshal links: %w", err)
	}
	names, err := json.Marshal(listingNames(e.Facts))
	if err != nil {
		return false, fmt.Errorf("searchindex: marshal names: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO listing_hints (source_id, message_id, text, links_json, names_json, created_at)
VALUES (?,?,?,?,?,?)
ON CONFLICT(source_id, message_id) DO UPDATE SET
    text = excluded.text, links_json = excluded.links_json, names_json = excluded.names_json`,
		sourceID, msgID, e.Facts.Text, string(links), string(names), now,
	); err != nil {
		return false, fmt.Errorf("searchindex: upsert hint: %w", err)
	}
	return !existed, nil
}

// txUpsertCrawlState 在同一页事务里推进 next_offset 与 cursor_top。
func txUpsertCrawlState(ctx context.Context, tx *sql.Tx, sourceID string, nextOffset, cursorTop int64,
	scanned int, now string) error {

	if _, err := tx.ExecContext(ctx, `
INSERT INTO crawl_state (source_id, phase, next_offset, scanned, parsed, resources, started_at, updated_at, note)
VALUES (?, 'running', ?, ?, 0, 0, ?, ?, '')
ON CONFLICT(source_id) DO UPDATE SET
    phase = 'running',
    next_offset = excluded.next_offset,
    scanned = crawl_state.scanned + excluded.scanned,
    started_at = CASE WHEN crawl_state.started_at = '' THEN excluded.started_at ELSE crawl_state.started_at END,
    updated_at = excluded.updated_at`,
		sourceID, nextOffset, scanned, now, now,
	); err != nil {
		return fmt.Errorf("searchindex: upsert crawl state: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE source_channels SET cursor_top = ?, updated_at = ? WHERE id = ? AND cursor_top < ?`,
		cursorTop, now, sourceID, cursorTop,
	); err != nil {
		return fmt.Errorf("searchindex: update cursor top: %w", err)
	}
	return nil
}

// reconcileCursor 用索引表重算 cursor_top；不一致就改回并留一行 op=reconcile 审计。
func (c *Crawler) reconcileCursor(ctx context.Context, sourceID string) error {
	var maxID sql.NullInt64
	if err := c.store.DB().QueryRowContext(ctx,
		`SELECT MAX(message_id) FROM indexed_messages WHERE source_id = ?`, sourceID).Scan(&maxID); err != nil {
		return fmt.Errorf("searchindex: read max message: %w", err)
	}
	want := int64(0)
	if maxID.Valid {
		want = maxID.Int64
	}

	var have int64
	if err := c.store.DB().QueryRowContext(ctx,
		`SELECT cursor_top FROM source_channels WHERE id = ?`, sourceID).Scan(&have); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("searchindex: read cursor top: %w", err)
	}
	if have == want {
		return nil
	}

	now := c.clock.Now().UTC().Format(time.RFC3339)
	tx, err := c.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("searchindex: begin reconcile: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		`UPDATE source_channels SET cursor_top = ?, updated_at = ? WHERE id = ?`,
		want, now, sourceID); err != nil {
		return fmt.Errorf("searchindex: fix cursor top: %w", err)
	}
	detail, _ := json.Marshal(map[string]int64{"before": have, "after": want})
	if err := c.appendMaintenance(ctx, tx, "reconcile", sourceID, string(detail), "system", now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("searchindex: commit reconcile: %w", err)
	}
	return nil
}

// softDeleteSource 把某来源的全部证据行标记 alive=0（不删行，不变式 I3），并留审计。
func (c *Crawler) softDeleteSource(ctx context.Context, sourceID, reason string) error {
	now := c.clock.Now().UTC().Format(time.RFC3339)
	tx, err := c.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("searchindex: begin soft delete: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		`UPDATE resource_sources SET alive = 0 WHERE source_id = ? AND alive = 1`, sourceID)
	if err != nil {
		return fmt.Errorf("searchindex: soft delete sources: %w", err)
	}
	n, _ := res.RowsAffected()
	detail, _ := json.Marshal(map[string]any{"reason": reason, "marked": n})
	if err := c.appendMaintenance(ctx, tx, "soft_delete", sourceID, string(detail), "system", now); err != nil {
		return err
	}
	return tx.Commit()
}

// setAccessStatus 更新源的 access_status。
func (c *Crawler) setAccessStatus(ctx context.Context, sourceID string, st AccessStatus) error {
	now := c.clock.Now().UTC().Format(time.RFC3339)
	_, err := c.store.DB().ExecContext(ctx,
		`UPDATE source_channels SET access_status = ?, updated_at = ? WHERE id = ?`,
		string(st), now, sourceID)
	if err != nil {
		return fmt.Errorf("searchindex: set access status: %w", err)
	}
	return nil
}

// setStatePhase 更新采集阶段与备注。
func (c *Crawler) setStatePhase(ctx context.Context, sourceID, phase, note string) error {
	now := c.clock.Now().UTC().Format(time.RFC3339)
	_, err := c.store.DB().ExecContext(ctx, `
INSERT INTO crawl_state (source_id, phase, next_offset, scanned, parsed, resources, started_at, updated_at, note)
VALUES (?,?,0,0,0,0,?,?,?)
ON CONFLICT(source_id) DO UPDATE SET
    phase = excluded.phase, updated_at = excluded.updated_at,
    note = CASE WHEN excluded.note <> '' THEN excluded.note ELSE crawl_state.note END`,
		sourceID, phase, now, now, note)
	if err != nil {
		return fmt.Errorf("searchindex: set phase: %w", err)
	}
	return nil
}

// recordSourceError 记源级错误（last_error_kind/at）并推进重探退避。
//
// **客户端不可达（kind=offline）不计入阶梯**（P2，2027-01-01）：
// 只写 last_error_kind/last_error_at，retry_count 与 next_retry_at 一个字不动，
// 另追加一行 maintenance_log(op=probe_offline) 留「这次为什么没算」的审计。
// 于是退避阶梯的计步依据就是「客户端可达时长」：没网的时间一步都不算。
func (c *Crawler) recordSourceError(ctx context.Context, sourceID, kind string, retryCount int) error {
	now := c.clock.Now().UTC()

	if !CountsTowardBackoff(kind) {
		tx, err := c.store.DB().BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("searchindex: begin offline error: %w", err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, `
UPDATE source_channels
   SET last_error_kind = ?, last_error_at = ?, updated_at = ?
 WHERE id = ?`,
			kind, now.Format(time.RFC3339), now.Format(time.RFC3339), sourceID); err != nil {
			return fmt.Errorf("searchindex: record offline error: %w", err)
		}
		detail, _ := json.Marshal(map[string]any{
			"kind":       kind,
			"note":       "客户端不可达，未计入重探退避",
			"retryCount": retryCount,
		})
		if err := c.appendMaintenance(ctx, tx, "probe_offline", sourceID, string(detail), "system",
			now.Format(time.RFC3339)); err != nil {
			return err
		}
		return tx.Commit()
	}

	nextAt := NextRetryAt(now, retryCount+1)

	_, err := c.store.DB().ExecContext(ctx, `
UPDATE source_channels
   SET last_error_kind = ?, last_error_at = ?, retry_count = retry_count + 1,
       next_retry_at = ?, updated_at = ?
 WHERE id = ?`,
		kind, now.Format(time.RFC3339), nextAt, now.Format(time.RFC3339), sourceID)
	if err != nil {
		return fmt.Errorf("searchindex: record source error: %w", err)
	}
	return nil
}

// RetryBackoff 返回第 n 次重试的等待时长：1h / 6h / 24h / 72h，第 4 次后为 0（停止自动重试）。
//
// n 从 1 开始（第一次失败后的等待）。0 与 >4 都返回 0（不自动重试）。
func RetryBackoff(n int) time.Duration {
	switch n {
	case 1:
		return time.Hour
	case 2:
		return 6 * time.Hour
	case 3:
		return 24 * time.Hour
	case 4:
		return 72 * time.Hour
	default:
		return 0
	}
}

// NextRetryAt 返回下次自动重探时间；退避为 0 表示停止自动重探，返回空串。
func NextRetryAt(now time.Time, n int) string {
	d := RetryBackoff(n)
	if d == 0 {
		return ""
	}
	return now.Add(d).UTC().Format(time.RFC3339)
}

// ForceProbe 是人工强制重探：只留审计行，不动 retry_count、不动 next_retry_at。
func (c *Crawler) ForceProbe(ctx context.Context, sourceID string) error {
	if strings.TrimSpace(sourceID) == "" {
		return fmt.Errorf("%w: empty sourceId", ErrInvalid)
	}
	now := c.clock.Now().UTC().Format(time.RFC3339)
	tx, err := c.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("searchindex: begin force probe: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := c.appendMaintenance(ctx, tx, "probe_force", sourceID, "{}", "human", now); err != nil {
		return err
	}
	return tx.Commit()
}

// appendMaintenance 追加一行审计。
//
// task_id 统一取 c.taskID（C4 起 = 本进程唯一 ID），采集自动操作的 actor 恒为 system。
func (c *Crawler) appendMaintenance(ctx context.Context, tx *sql.Tx, op, target, detail, actor, at string) error {
	if detail == "" {
		detail = "{}"
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO maintenance_log (op, target, detail_json, actor, actor_ref, task_id, at)
VALUES (?,?,?,?,'',?,?)`, op, target, detail, actor, c.taskID, at); err != nil {
		return fmt.Errorf("searchindex: append maintenance: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 小工具
// ---------------------------------------------------------------------------

// firstLine 取第一段非空行（做资源标题的兜底）。
func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			return t
		}
	}
	return ""
}

// nonNilStrings 把 nil 切片变成空切片，保证 JSON 是 [] 而不是 null。
func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

// listingNames 从文本里挑出「像文件名」的 token（只用于 listing_hints.names_json）。
func listingNames(f MsgFacts) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 4)
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok == "" || len([]rune(tok)) > 200 || seen[tok] || !hasListingSuffix(tok) {
			return
		}
		seen[tok] = true
		out = append(out, tok)
	}
	add(f.FileName)
	for _, tok := range strings.FieldsFunc(f.Text, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '，' || r == ',' || r == '　'
	}) {
		add(tok)
	}
	return out
}

// c1Time 把 RFC3339 字符串解析回时间（解析失败返回零值）。
func c1Time(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// sha1Hex 返回 sha1 的十六进制串（与 store.go 派生 nm 资源 id 的写法一致）。
func sha1Hex(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}
