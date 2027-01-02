// Package service 的资源发现查询接口（Phase D2）。
//
// 本文件只做一件事：把 search_index.db 里的「发现到的剧集 / 图片 / 线索」以
// **只读**方式暴露给前端，供 D3 的资源发现页使用。它不采集、不迁移、不写库。
//
// 四条硬约束（D2 需求里点名，改代码前先读）：
//
//	R1. 库不存在时返回 INDEX_MISSING，**绝不创建任何文件**。
//	    历史教训：CLI 曾在 -db 指向空目录时悄悄建出一个空库，用户以为「没数据」。
//	    所以这里先 os.Stat，再以 mode=ro 打开，两道都挡；也绝不调用 searchindex.Open
//	    （那个函数会 MkdirAll + 迁移）。
//	R2. 单连接长驻：成功打开后缓存 *sql.DB，禁止每次查询重开（WAL 下重开要付
//	    -shm 协商与 schema 解析的固定成本）。查询本身是短事务：每次调用开一个
//	    只读事务，读完立即关。
//	R3. 打开失败 / 锁超时 → INDEX_BUSY（可重试），绝不静默返回空列表假装没数据。
//	R4. 库版本低于本程序（v3 及更早）→ INDEX_NEEDS_MIGRATION。GUI 只读，
//	    **不自动迁移**：迁移是显式动作，走 Resources.Migrate()（D3 按钮，带二次确认）。
//	    那个方法才会用读写连接 + BEGIN IMMEDIATE 抢写锁，且迁移前自动备份。
package service

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // 与 searchindex 同一个驱动；这里显式导入以免依赖间接注册

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/searchindex"
)

// 资源发现页的错误码（前端按 code 分支）。
//
// 单一来源就是这几个常量，别在别处再写字面量。
const (
	// CodeIndexMissing 索引库文件不存在（GUI 只读，绝不代为创建）。
	CodeIndexMissing apperr.Code = "INDEX_MISSING"
	// CodeIndexBusy 索引库被占用或锁超时（可重试）。
	CodeIndexBusy apperr.Code = "INDEX_BUSY"
	// CodeIndexNeedsMigration 索引库版本低于本程序（GUI 不自动迁移）。
	CodeIndexNeedsMigration apperr.Code = "INDEX_NEEDS_MIGRATION"
	// CodeIndexTooNew 索引库版本高于本程序（需升级客户端）。
	CodeIndexTooNew apperr.Code = "INDEX_TOO_NEW"
	// CodeIndexFailed 其它读库失败（损坏、IO 错误等）。
	CodeIndexFailed apperr.Code = "INDEX_FAILED"
)

// indexSchemaVersion 是本服务能读的库结构版本，必须等于 searchindex 的 schemaVersion。
//
// 故意不导出 searchindex 的常量（D2 的纪律是不动 schema 包），改为在
// resources_test.go 里开一个全新迁移库做等值断言：库一升级而这里没跟，测试当场失败。
const indexSchemaVersion = 4

// defaultQueryTimeout 是一次查询的总时限。只读短事务，超时说明库被卡住，
// 报错比让 UI 转圈强。
const defaultQueryTimeout = 10 * time.Second

// migrateTimeout 是「升级索引」这次写事务的总时限。
//
// 真库（3974 资源）v3→v4 迁移含全量回填，实测 2 秒级；给到 120s 是为了留出
// busy_timeout(5s) 的重试与慢盘余量，而不是让界面无限等。
const migrateTimeout = 120 * time.Second

// ResourcesService 是资源发现页的查询服务（Wails 绑定名为 Resources）。
type ResourcesService struct {
	// dataDir 是应用数据根目录（main 传 cfg.DataDir，即 TD_GUI_DATA_DIR 或 %APPDATA%）。
	dataDir string
	// busyTimeoutMS 是 SQLite 的 busy_timeout，测试会调小以免每个用例等 5 秒。
	busyTimeoutMS int

	mu  sync.Mutex
	db  *sql.DB
	dsn string

	// peer 是「按 access_hash 预热频道」的实现（telegram.Client）。
	// 为 nil 时不预热：Play/Preview 会在 resolvePeer 处报「无法定位会话」。
	peer peerImporter

	// searcher 是「在线搜索」的实现（main 注入 telegram.Client 的搜索内核）。
	// 为 nil 时 Search 明确报「未接入」，不会假装成功。
	searcher ResourceSearchFunc

	// expander 是「把线索里的消息链接取回并落库」的实现（main 注入）。
	// 为 nil 时 ExpandHint 明确报「未接入」，不会假装成功。
	expander HintExpandFunc
}

// NewResourcesService 创建资源发现查询服务。dataDir 为空时按 TD_GUI_DATA_DIR →
// %APPDATA%\TelegramDownloader 兜底解析（**只读，不 mkdir**）。
func NewResourcesService(dataDir string, peer ...peerImporter) *ResourcesService {
	s := &ResourcesService{dataDir: dataDir, busyTimeoutMS: 5000}
	if len(peer) > 0 {
		s.peer = peer[0]
	}
	return s
}

// Close 关闭长驻连接；没打开过时是空操作。
func (s *ResourcesService) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// IndexPath 返回本服务读的库文件路径（诊断用，也会出现在错误文案里）。
func (s *ResourcesService) IndexPath() string {
	dir := strings.TrimSpace(s.dataDir)
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv("TD_GUI_DATA_DIR"))
	}
	if dir == "" {
		dir = filepath.Join(os.Getenv("APPDATA"), "TelegramDownloader")
	}
	return filepath.Join(dir, "search_index.db")
}

// conn 返回长驻的只读连接，必要时打开一次。
//
// 失败时**不缓存**错误：用户可能刚采集完、刚迁移完，下一次调用应该能自愈。
func (s *ResourcesService) conn() (*sql.DB, *ErrorPayload) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		return s.db, nil
	}

	path := s.IndexPath()
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil, ptr(Failuref(CodeIndexMissing,
				"索引库不存在，先用采集命令生成："+path))
		}
		return nil, ptr(Failuref(CodeIndexFailed, "索引库无法访问："+err.Error()))
	}

	// mode=ro + query_only 双保险：任何写语句都会在这里被 SQLite 拒掉。
	dsn := "file:" + filepath.ToSlash(path) +
		"?mode=ro&_pragma=query_only(1)&_pragma=foreign_keys(1)" +
		"&_pragma=busy_timeout(" + strconv.Itoa(s.busyTimeoutMS) + ")"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, ptr(classifyOpenErr(err))
	}
	// 只读连接池不该只有 1 个连接：状态条、列表、详情是三个独立请求，页面加载时
	// 会并发打到服务上。单连接会把它们排成一条串行队列，一旦某个请求稍慢，
	// 其余请求就在 sql.DB 的取连接阶段等超时，界面报
	// 「开启只读事务失败：context deadline exceeded」（2026-12-31 真机复现）。
	// mode=ro + query_only 是每连接生效的，多连接不会破坏只读约束。
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)

	ctx, cancel := context.WithTimeout(context.Background(), defaultQueryTimeout)
	defer cancel()
	if err = db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, ptr(classifyOpenErr(err))
	}

	ver, err := searchindex.SchemaVersion(ctx, db)
	if err != nil {
		_ = db.Close()
		if strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return nil, ptr(Failuref(CodeIndexNeedsMigration,
				"索引库尚未初始化（缺少 schema_migrations），请先跑一次采集命令完成建库"))
		}
		return nil, ptr(Failuref(CodeIndexFailed, "读取库版本失败："+err.Error()))
	}
	switch {
	case ver < indexSchemaVersion:
		_ = db.Close()
		return nil, ptr(Failuref(CodeIndexNeedsMigration, fmt.Sprintf(
			"索引库版本 %d，本程序需要 %d：请先执行一次迁移（GUI 只读，不会自动迁移）",
			ver, indexSchemaVersion)))
	case ver > indexSchemaVersion:
		_ = db.Close()
		return nil, ptr(Failuref(CodeIndexTooNew, fmt.Sprintf(
			"索引库版本 %d 高于本程序支持的 %d：请升级客户端", ver, indexSchemaVersion)))
	}

	s.db = db
	s.dsn = dsn
	return db, nil
}

// classifyOpenErr 把打开阶段的错误分成「可重试的忙」与「真的坏了」。
func classifyOpenErr(err error) ErrorPayload {
	if isBusyErr(err) {
		return Failuref(CodeIndexBusy, "索引库正被采集进程占用，稍后重试（"+err.Error()+"）")
	}
	return Failuref(CodeIndexFailed, "索引库打开失败："+err.Error())
}

// isBusyErr 判断是不是 SQLite 的「锁/忙」类错误。
//
// 实测两种文案都会出现：modernc 直译 `database is locked (5) (SQLITE_BUSY)`，
// 以及打开阶段裸的 `SQLITE_BUSY`。只做一处映射，别在调用点各写一份。
func isBusyErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "sqlite_locked") ||
		strings.Contains(msg, "database is locked")
}

// readTx 开一个只读短事务；调用方负责 defer rollback。
func (s *ResourcesService) readTx(ctx context.Context) (*sql.Tx, *ErrorPayload) {
	db, fail := s.conn()
	if fail != nil {
		return nil, fail
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		if isBusyErr(err) {
			return nil, ptr(Failuref(CodeIndexBusy, "索引库正忙，稍后重试（"+err.Error()+"）"))
		}
		return nil, ptr(Failuref(CodeIndexFailed, "开启只读事务失败："+err.Error()))
	}
	return tx, nil
}

// ---------------------------------------------------------------------------
// ① 剧集列表
// ---------------------------------------------------------------------------

// SeriesFilter 是 ListSeries 的入参。
type SeriesFilter struct {
	// Kind "video" 只看含视频资源的剧；"all"（或缺省）不按类型过滤。
	Kind string `json:"kind"`
	// Q 关键词，在 SQL 里过滤 norm_title / title（不做前端全量过滤）。
	Q string `json:"q"`
	// Sort recent（默认，按 last_seen_at）/ count（resource_count）/ episode（episode_count）。
	Sort string `json:"sort"`
	// Cursor 上一页返回的 nextCursor；切换 Sort 时必须重置。
	Cursor string `json:"cursor"`
	// Limit 每页条数，缺省 50，上限 100。
	Limit int `json:"limit"`
}

// SeriesItem 是剧集列表的一行。
//
// P1（2027-01-01）给列表行补了三件事，目的都是「不点进去也能判断」：
//   - TotalSize：这部剧所有资源（不含图片）的字节合计；
//   - MissingCount / MissingSummary：缺集判定结果（口径见 searchindex.EpisodeGapSummary）；
//   - SourceCount / SourceChannels：来源频道数与前几个可显示的名字。
//
// 三个字段全部由**只读查询**算出来，不写库、不改采集与索引写入。
type SeriesItem struct {
	ID            int64  `json:"id"`
	Title         string `json:"title"`
	NormTitle     string `json:"normTitle"`
	Season        int    `json:"season"`
	ResourceCount int    `json:"resourceCount"`
	EpisodeCount  int    `json:"episodeCount"`
	// GuessedCount 是该剧里「推测集号」的条数，只用于展示时加“推测”标记，
	// 不得参与「有没有这一集」的判断（见 searchindex.EstablishedEpisodes）。
	GuessedCount int `json:"guessedCount"`
	// TotalSize 是本剧资源字节合计（kind=photo 不计，与集列表口径一致）。
	TotalSize int64 `json:"totalSize"`
	// MissingCount 是 [最小集号, 最大集号] 内缺的集数；0 有两种情况：
	// 不缺集，或真实集号不足 2 个（此时 MissingSummary 为空串，前端据此不显示缺口）。
	MissingCount int `json:"missingCount"`
	// MissingSummary 是给人看的一句话：「缺 3 集：3、7-9」/「集号连号，不缺集」/「」（不判断）。
	MissingSummary string `json:"missingSummary"`
	// SourceCount 是本剧的来源频道数（去重，只数 alive 的来源行）。
	SourceCount int `json:"sourceCount"`
	// SourceChannels 是前几个来源频道（最多 3 个），label 已按 title → username → 频道 ID 兜底。
	SourceChannels []SourceBrief `json:"sourceChannels"`
	FirstSeenAt    string        `json:"firstSeenAt"`
	LastSeenAt     string        `json:"lastSeenAt"`
}

// SourceBrief 是列表行上的一个来源频道。
type SourceBrief struct {
	ChatID int64  `json:"chatId"`
	Label  string `json:"label"`
}

// seriesSourcePreview 是列表行最多显示几个来源频道名（其余用「+N」表示）。
const seriesSourcePreview = 3

// SeriesPage 是剧集列表的一页。
type SeriesPage struct {
	Items []SeriesItem `json:"items"`
	// NextCursor 为空表示没有下一页。
	NextCursor string `json:"nextCursor"`
	// TotalHint 是同一过滤条件下的总条数（给「共 N 部」用，不保证与分页严格一致）。
	TotalHint int64 `json:"totalHint"`
	// Status ok / empty。
	Status string `json:"status"`
}

// 分页排序方式的取值。
const (
	sortRecent  = "recent"
	sortCount   = "count"
	sortEpisode = "episode"
)

// 每页条数口径。
const (
	seriesDefaultLimit = 50
	seriesMaxLimit     = 100
)

// ListSeries 列出剧集（keyset 分页）。
//
// 分页键：recent 用 (last_seen_at, id)，count 用 (resource_count, id)，
// episode 用 (episode_count, id)。cursor 里带上了排序名，切换排序却复用旧 cursor
// 会被明确拒绝（否则会静默错位、漏行）。
func (s *ResourcesService) ListSeries(filter SeriesFilter) (SeriesPage, *ErrorPayload) {
	sort := strings.ToLower(strings.TrimSpace(filter.Sort))
	if sort == "" {
		sort = sortRecent
	}
	switch sort {
	case sortRecent, sortCount, sortEpisode:
	default:
		return SeriesPage{}, ptr(Failuref(apperr.CodeInvalidArgument, "不支持的排序："+filter.Sort))
	}
	kind := strings.ToLower(strings.TrimSpace(filter.Kind))
	if kind != "" && kind != "all" && kind != "video" {
		return SeriesPage{}, ptr(Failuref(apperr.CodeInvalidArgument, "不支持的 kind："+filter.Kind))
	}
	limit := clampLimit(filter.Limit)

	cur, fail := decodeSeriesCursor(filter.Cursor, sort)
	if fail != nil {
		return SeriesPage{}, fail
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultQueryTimeout)
	defer cancel()
	tx, fail := s.readTx(ctx)
	if fail != nil {
		return SeriesPage{}, fail
	}
	defer func() { _ = tx.Rollback() }()

	where := []string{"1=1"}
	args := []any{}
	if q := strings.TrimSpace(filter.Q); q != "" {
		clause, qArgs := titleMatchClause("s.title", "s.norm_title", q)
		where = append(where, clause)
		args = append(args, qArgs...)
	}
	if kind == "video" {
		// 只保留「至少有一条视频资源」的剧；图片不进 series，这里排除的是
		// 仅由 document 构成的剧（PDF/字幕包之类）。
		where = append(where, `EXISTS (SELECT 1 FROM series_resources sr
		                               JOIN discovered_resources r ON r.id = sr.resource_id
		                              WHERE sr.series_id = s.id AND r.kind = 'video')`)
	}

	total, err := countSeries(ctx, tx, where, args)
	if err != nil {
		return SeriesPage{}, ptr(classifyQueryErr(err))
	}

	q := seriesSelectSQL(sort, where, cur != nil)
	qArgs := append([]any{}, args...)
	if cur != nil {
		qArgs = append(qArgs, cur.args(sort)...)
	}
	qArgs = append(qArgs, limit+1) // 多取一条判断有没有下一页

	rows, err := tx.QueryContext(ctx, q, qArgs...)
	if err != nil {
		return SeriesPage{}, ptr(classifyQueryErr(err))
	}
	defer rows.Close()

	items := []SeriesItem{}
	for rows.Next() {
		var it SeriesItem
		if err := rows.Scan(&it.ID, &it.Title, &it.NormTitle, &it.Season, &it.ResourceCount,
			&it.EpisodeCount, &it.GuessedCount, &it.FirstSeenAt, &it.LastSeenAt); err != nil {
			return SeriesPage{}, ptr(Failuref(CodeIndexFailed, "读取剧集行失败："+err.Error()))
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return SeriesPage{}, ptr(classifyQueryErr(err))
	}

	page := SeriesPage{Items: items, TotalHint: total, Status: "ok"}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = encodeSeriesCursor(sort, cursorKeyOf(sort, last), last.ID)
	}
	// P1：给**本页**补大小 / 缺集 / 来源频道。放在截断之后，只补真正会显示的那几行。
	if err := s.enrichSeries(ctx, tx, page.Items); err != nil {
		return SeriesPage{}, ptr(classifyQueryErr(err))
	}
	if len(page.Items) == 0 {
		page.Status = "empty"
	}
	return page, nil
}

// looseDropRunes 是在「宽松匹配」里要丢掉的标点与分隔符。
//
// 库里的剧名保留原始写法（例如「橙•琼明神女录」「琼明神女录 #黄果短剧」），
// 用户手打关键词时几乎不会带上这些点和井号，只做原样子串匹配就会出现
// 「明明库里有，搜了却是空的」。这里把两边都折叠成「只留汉字/字母/数字」再比。
const looseDropRunes = "•·-—–_|#,.，。:：;；!！?？、/\\()（）[]【】{}<>《》“”‘’ \t"

// looseQuery 把关键词折叠成宽松形式（去掉 looseDropRunes 里的字符并转小写）。
func looseQuery(q string) string {
	var b strings.Builder
	b.Grow(len(q))
	for _, r := range strings.ToLower(q) {
		if strings.ContainsRune(looseDropRunes, r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// looseOrSelf 返回宽松形式；关键词里全是标点时（折叠后为空串）退回原文，
// 免得空串 LIKE '%%' 把整库都当命中。
func looseOrSelf(q string) string {
	if lq := looseQuery(q); lq != "" {
		return lq
	}
	return q
}

// looseTitleExpr 返回「折叠掉标点后」的列表达式，与 looseQuery 用同一份字符集。
func looseTitleExpr(col string) string {
	expr := "lower(" + col + ")"
	for _, r := range looseDropRunes {
		expr = "replace(" + expr + ", '" + string(r) + "', '')"
	}
	return expr
}

// titleMatchClause 生成标题/资源名的关键词条件：原样子串 + 折叠标点后的子串。
//
// 两条都带上而不是二选一：原样匹配能吃到索引（常见情况仍然快），
// 折叠匹配兜住「写法不同但有同一个名字」的情况。
func titleMatchClause(titleCol, normCol, q string) (string, []any) {
	pat := "%" + q + "%"
	clauses := []string{normCol + " LIKE ?", titleCol + " LIKE ?"}
	args := []any{pat, pat}
	if lq := looseQuery(q); lq != "" {
		lpat := "%" + lq + "%"
		clauses = append(clauses,
			looseTitleExpr(normCol)+" LIKE ?",
			looseTitleExpr(titleCol)+" LIKE ?")
		args = append(args, lpat, lpat)
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return seriesDefaultLimit
	}
	if limit > seriesMaxLimit {
		return seriesMaxLimit
	}
	return limit
}

// seriesSelectSQL 拼一条列表查询。排序与 keyset 都在这里，别在别处再写一份。
func seriesSelectSQL(sort string, where []string, withCursor bool) string {
	var w strings.Builder
	if withCursor {
		switch sort {
		case sortCount:
			w.WriteString(" AND (s.resource_count < ? OR (s.resource_count = ? AND s.id > ?))")
		case sortEpisode:
			w.WriteString(" AND (s.episode_count < ? OR (s.episode_count = ? AND s.id > ?))")
		default:
			w.WriteString(" AND (s.last_seen_at < ? OR (s.last_seen_at = ? AND s.id > ?))")
		}
	}
	order := "s.last_seen_at DESC, s.id ASC"
	switch sort {
	case sortCount:
		order = "s.resource_count DESC, s.id ASC"
	case sortEpisode:
		order = "s.episode_count DESC, s.id ASC"
	}
	return `SELECT s.id, s.title, s.norm_title, s.season, s.resource_count, s.episode_count,
       (SELECT COUNT(*) FROM series_resources sr WHERE sr.series_id = s.id AND sr.guessed = 1),
       s.first_seen_at, s.last_seen_at
  FROM series s
 WHERE ` + strings.Join(where, " AND ") + w.String() + `
 ORDER BY ` + order + `
 LIMIT ?`
}

// enrichSeries 给列表行补 P1 的三件事：字节合计 / 缺集 / 来源频道。
//
// 三条查询全部以「本页 id 集合」为 IN 条件、一次取回整页，**不做 N+1**：
// 一页 50 部剧，逐部再发三次查询就是 150 次往返，在只读事务里也会把首屏拖慢。
//
// 口径（不许在别处再造一份）：
//   - 大小只累加 kind<>'photo' 的资源，和集列表「图片不进剧集详情」保持一致；
//   - 缺集只吃真实集号（series_resources.guessed=0），口径在 searchindex.EpisodeGap；
//   - 来源只数 alive=1 的 resource_sources，label 按 title → username → 频道 ID 兜底。
func (s *ResourcesService) enrichSeries(ctx context.Context, tx *sql.Tx, items []SeriesItem) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]any, 0, len(items))
	in := make([]string, 0, len(items))
	index := make(map[int64]*SeriesItem, len(items))
	for i := range items {
		ids = append(ids, items[i].ID)
		in = append(in, "?")
		index[items[i].ID] = &items[i]
	}
	inSQL := strings.Join(in, ",")

	// ① 字节合计。
	sizeRows, err := tx.QueryContext(ctx, `
SELECT sr.series_id, COALESCE(SUM(r.size), 0)
  FROM series_resources sr
  JOIN discovered_resources r ON r.id = sr.resource_id
 WHERE sr.series_id IN (`+inSQL+`) AND r.kind <> 'photo'
 GROUP BY sr.series_id`, ids...)
	if err != nil {
		return err
	}
	for sizeRows.Next() {
		var id, size int64
		if err := sizeRows.Scan(&id, &size); err != nil {
			sizeRows.Close()
			return err
		}
		if it := index[id]; it != nil {
			it.TotalSize = size
		}
	}
	sizeRows.Close()
	if err := sizeRows.Err(); err != nil {
		return err
	}

	// ② 真实集号（GROUP_CONCAT 取回来在 Go 里解析：排序与去重都由 EpisodeGap 负责）。
	epRows, err := tx.QueryContext(ctx, `
SELECT series_id, GROUP_CONCAT(DISTINCT episode_number)
  FROM series_resources
 WHERE series_id IN (`+inSQL+`) AND guessed = 0 AND episode_number > 0
 GROUP BY series_id`, ids...)
	if err != nil {
		return err
	}
	for epRows.Next() {
		var id int64
		var raw sql.NullString
		if err := epRows.Scan(&id, &raw); err != nil {
			epRows.Close()
			return err
		}
		it := index[id]
		if it == nil {
			continue
		}
		missing, summary := searchindex.EpisodeGap(splitEpisodeNumbers(raw.String))
		it.MissingCount = len(missing)
		it.MissingSummary = summary
	}
	epRows.Close()
	if err := epRows.Err(); err != nil {
		return err
	}

	// ③ 来源频道：按「资源条数」降序，取前几个名字，同时给出频道总数。
	srcRows, err := tx.QueryContext(ctx, `
SELECT sr.series_id, sc.chat_id,
       COALESCE(NULLIF(sc.title, ''), NULLIF(sc.username, '')),
       COUNT(*) AS n
  FROM series_resources sr
  JOIN resource_sources rs ON rs.resource_id = sr.resource_id AND rs.alive = 1
  JOIN source_channels sc ON sc.id = rs.source_id
 WHERE sr.series_id IN (`+inSQL+`)
 GROUP BY sr.series_id, sc.chat_id, 3
 ORDER BY sr.series_id ASC, n DESC, sc.chat_id ASC`, ids...)
	if err != nil {
		return err
	}
	for srcRows.Next() {
		var id, chatID int64
		var name string
		var n int
		if err := srcRows.Scan(&id, &chatID, &name, &n); err != nil {
			srcRows.Close()
			return err
		}
		it := index[id]
		if it == nil {
			continue
		}
		it.SourceCount++
		if len(it.SourceChannels) < seriesSourcePreview {
			it.SourceChannels = append(it.SourceChannels, SourceBrief{
				ChatID: chatID,
				Label:  seriesSourceLabel(name, chatID),
			})
		}
	}
	srcRows.Close()
	return srcRows.Err()
}

// seriesSourceLabel 给来源频道挑一个可显示的名字：title / username → 「频道 <chatID>」。
//
// 不退回 source_channels.id（"src:..."）：那是内部主键，出现在界面上等于没给人看。
func seriesSourceLabel(name string, chatID int64) string {
	if t := strings.TrimSpace(name); t != "" {
		return t
	}
	if chatID != 0 {
		return "频道 " + strconv.FormatInt(chatID, 10)
	}
	return "频道未知"
}

// splitEpisodeNumbers 解析 GROUP_CONCAT 出来的 "1,2,3"；坏值直接跳过。
func splitEpisodeNumbers(raw string) []int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			continue
		}
		out = append(out, n)
	}
	return out
}

func countSeries(ctx context.Context, tx *sql.Tx, where []string, args []any) (int64, error) {
	var n int64
	err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM series s WHERE `+strings.Join(where, " AND "), args...).Scan(&n)
	return n, err
}

// cursorKeyOf 取出某行在该排序下的分页键。
func cursorKeyOf(sort string, it SeriesItem) string {
	switch sort {
	case sortCount:
		return strconv.Itoa(it.ResourceCount)
	case sortEpisode:
		return strconv.Itoa(it.EpisodeCount)
	default:
		return it.LastSeenAt
	}
}

// seriesCursor 是解码后的 keyset 位置。
type seriesCursor struct {
	sortName string
	key      string
	id       int64
}

// args 返回 keyset 的三个占位参数。
func (c *seriesCursor) args(sort string) []any {
	switch sort {
	case sortCount, sortEpisode:
		n, err := strconv.ParseInt(c.key, 10, 64)
		if err != nil {
			n = 0
		}
		return []any{n, n, c.id}
	default:
		return []any{c.key, c.key, c.id}
	}
}

// encodeSeriesCursor 生成 nextCursor：base64url("<sort>|<key>|<id>")。
//
// recent 的 key 就是 last_seen_at（与需求一致），count/episode 用计数值，
// 三者共用一个格式，前端只需要原样回传。
func encodeSeriesCursor(sort, key string, id int64) string {
	raw := sort + "|" + key + "|" + strconv.FormatInt(id, 10)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeSeriesCursor(cursor, sort string) (*seriesCursor, *ErrorPayload) {
	cursor = strings.TrimSpace(cursor)
	if cursor == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return nil, ptr(Failuref(apperr.CodeInvalidArgument, "cursor 不是合法的分页游标"))
	}
	parts := strings.SplitN(string(raw), "|", 3)
	if len(parts) != 3 {
		return nil, ptr(Failuref(apperr.CodeInvalidArgument, "cursor 结构不合法"))
	}
	id, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return nil, ptr(Failuref(apperr.CodeInvalidArgument, "cursor 里的 id 不是整数"))
	}
	if parts[0] != sort {
		return nil, ptr(Failuref(apperr.CodeInvalidArgument,
			"cursor 属于排序 "+parts[0]+"，与当前排序 "+sort+" 不一致：切换排序请重置 cursor"))
	}
	return &seriesCursor{sortName: parts[0], key: parts[1], id: id}, nil
}

// ---------------------------------------------------------------------------
// ② 剧集详情
// ---------------------------------------------------------------------------

// SeriesEpisode 是详情页里的一集（或一条无集号的资源）。
type SeriesEpisode struct {
	Episode int `json:"episode"`
	// Guessed 为 true 表示这是推测集号，只可展示排序，不得用于追更/合并/去重。
	Guessed       bool   `json:"guessed"`
	EpisodeSource string `json:"episodeSource"`
	// ReleaseBatchID 是「被真实集号锚点切开的连续段」标识。推测号在不同批次会重号，
	// 所以排序键必须是 (release_batch_id, episode_number)，不能只看 episode_number。
	ReleaseBatchID string `json:"releaseBatchId"`
	ResourceID     string `json:"resourceId"`
	// DocumentID 是 Telegram 文档 ID（下载入队的 ItemSpec.docId 要用它做内容寻址）。
	DocumentID int64  `json:"documentId"`
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	Mime       string `json:"mime"`
	Kind       string `json:"kind"`
	ChatID     int64  `json:"chatId"`
	MessageID  int    `json:"messageId"`
	// LocalState none / enqueued / downloading / downloaded（文件层面的进度）。
	LocalState string `json:"localState"`
	// InLibrary 是否已进片库。**与 LocalState 分开**：已下载 ≠ 已在片库。
	InLibrary bool `json:"inLibrary"`
}

// SeriesDetail 是 GetSeries 的返回。
type SeriesDetail struct {
	Series   SeriesItem      `json:"series"`
	Episodes []SeriesEpisode `json:"episodes"`
	// Missing 是缺的集号（升序），口径与列表行完全一致（searchindex.EpisodeGap）。
	// 空切片表示「不缺」或「真实集号不足 2 个，不做判断」——后者见 MissingSummary 为空串。
	Missing []int `json:"missing"`
	// MissingSummary 与列表行同一句，前端直接显示，不要在 TS 里再拼一遍。
	MissingSummary string `json:"missingSummary"`
	Status         string `json:"status"`
}

// GetSeries 返回一部剧的详情与集列表。
//
// 集列表排序键是 (release_batch_id, episode_number)：同一个 release_batch_id 内
// 集号才有可比性；跨批次重号的推测集按批次分开排，才不会串成「1,1,2,2」。
// **图片（kind=photo）一律不出现在剧集详情里**——即便历史脏数据把它挂进了 series。
func (s *ResourcesService) GetSeries(id int64) (SeriesDetail, *ErrorPayload) {
	if id <= 0 {
		return SeriesDetail{}, ptr(Failuref(apperr.CodeInvalidArgument, "剧集 ID 必须为正整数"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), defaultQueryTimeout)
	defer cancel()
	tx, fail := s.readTx(ctx)
	if fail != nil {
		return SeriesDetail{}, fail
	}
	defer func() { _ = tx.Rollback() }()

	var out SeriesDetail
	err := tx.QueryRowContext(ctx, `
SELECT s.id, s.title, s.norm_title, s.season, s.resource_count, s.episode_count,
       (SELECT COUNT(*) FROM series_resources sr WHERE sr.series_id = s.id AND sr.guessed = 1),
       s.first_seen_at, s.last_seen_at
  FROM series s WHERE s.id = ?`, id).
		Scan(&out.Series.ID, &out.Series.Title, &out.Series.NormTitle, &out.Series.Season,
			&out.Series.ResourceCount, &out.Series.EpisodeCount, &out.Series.GuessedCount,
			&out.Series.FirstSeenAt, &out.Series.LastSeenAt)
	if err == sql.ErrNoRows {
		return SeriesDetail{}, ptr(Failuref(apperr.CodeNotFound, "剧集不存在（可能已被清理）"))
	}
	if err != nil {
		return SeriesDetail{}, ptr(classifyQueryErr(err))
	}

	rows, err := tx.QueryContext(ctx, `
SELECT sr.episode_number, sr.guessed, sr.episode_source, sr.release_batch_id,
       r.id, r.title, r.size, r.mime, r.kind, r.download_status,
       COALESCE((SELECT rs.chat_id FROM resource_sources rs
                  WHERE rs.resource_id = r.id AND rs.alive = 1 AND rs.chat_id <> 0
                  ORDER BY rs.message_id ASC LIMIT 1),
                (SELECT sc.chat_id FROM resource_sources rs
                   JOIN source_channels sc ON sc.id = rs.source_id
                  WHERE rs.resource_id = r.id AND rs.alive = 1 AND sc.chat_id <> 0
                  ORDER BY rs.message_id ASC LIMIT 1),
                0),
       COALESCE((SELECT rs.message_id FROM resource_sources rs
                  WHERE rs.resource_id = r.id AND rs.alive = 1
                  ORDER BY rs.message_id ASC LIMIT 1), 0),
       COALESCE(r.document_id, 0)
  FROM series_resources sr
  JOIN discovered_resources r ON r.id = sr.resource_id
 WHERE sr.series_id = ? AND r.kind <> 'photo'
 ORDER BY sr.release_batch_id ASC, sr.episode_number ASC, r.id ASC`, id)
	if err != nil {
		return SeriesDetail{}, ptr(classifyQueryErr(err))
	}
	defer rows.Close()

	out.Episodes = []SeriesEpisode{}
	for rows.Next() {
		var ep SeriesEpisode
		var guessed int
		var ds string
		if err := rows.Scan(&ep.Episode, &guessed, &ep.EpisodeSource, &ep.ReleaseBatchID,
			&ep.ResourceID, &ep.Name, &ep.Size, &ep.Mime, &ep.Kind, &ds,
			&ep.ChatID, &ep.MessageID, &ep.DocumentID); err != nil {
			return SeriesDetail{}, ptr(Failuref(CodeIndexFailed, "读取剧集明细失败："+err.Error()))
		}
		ep.Guessed = guessed == 1
		ep.LocalState = localStateOf(ds)
		// TODO(D3)：片库（history.db 的下载完成记录）与本库之间还没有可靠关联键——
		// 下载历史按「聊天 + 消息」记，片库按落盘文件名认，两边都没有 content_key。
		// 在补上这条关联之前 InLibrary 恒为 false，只用 LocalState 表达「文件已下载」。
		// 不许把两者合并成一个字段（需求明写：已下载 ≠ 已在片库）。
		ep.InLibrary = false
		out.Episodes = append(out.Episodes, ep)
	}
	if err := rows.Err(); err != nil {
		return SeriesDetail{}, ptr(classifyQueryErr(err))
	}

	// P1：缺集在**详情里也算一遍**，但用的是同一处口径（searchindex.EpisodeGap），
	// 而且只吃真实集号——推测集（guessed=true）不参与，理由见 episodes.go 的注释。
	established := make([]int, 0, len(out.Episodes))
	var totalSize int64
	for _, ep := range out.Episodes {
		totalSize += ep.Size
		if !ep.Guessed && ep.Episode > 0 {
			established = append(established, ep.Episode)
		}
	}
	// 详情头也报「多大」：集列表已经把每集大小读出来了，合计不额外查库。
	out.Series.TotalSize = totalSize
	out.Missing, out.MissingSummary = searchindex.EpisodeGap(established)
	if out.Missing == nil {
		out.Missing = []int{}
	}
	out.Series.MissingCount = len(out.Missing)
	out.Series.MissingSummary = out.MissingSummary
	out.Status = "ok"
	return out, nil
}

// localStateOf 把库里的 download_status 映射成前端的四态。
//
// failed 归到 none：文件没落地就等于没有，前端不该把它显示成「下载中」。
func localStateOf(ds string) string {
	switch searchindex.DownloadStatus(ds) {
	case searchindex.DlQueued:
		return "enqueued"
	case searchindex.DlDownloading:
		return "downloading"
	case searchindex.DlDownloaded:
		return "downloaded"
	default:
		return "none"
	}
}

// ---------------------------------------------------------------------------
// ③ 图片
// ---------------------------------------------------------------------------

// PhotoFilter 是 ListPhotos 的入参。
type PhotoFilter struct {
	Q      string `json:"q"`
	Cursor string `json:"cursor"`
	Limit  int    `json:"limit"`
}

// PhotoItem 是图片 tab 的一行。
type PhotoItem struct {
	ResourceID string `json:"resourceId"`
	// DocumentID 同 SeriesEpisode：下载入队要用它做内容寻址。
	DocumentID int64  `json:"documentId"`
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	Mime       string `json:"mime"`
	ChatID     int64  `json:"chatId"`
	MessageID  int    `json:"messageId"`
	LastSeenAt string `json:"lastSeenAt"`
	LocalState string `json:"localState"`
	InLibrary  bool   `json:"inLibrary"`
}

// PhotoPage 是图片 tab 的一页。
type PhotoPage struct {
	Items      []PhotoItem `json:"items"`
	NextCursor string      `json:"nextCursor"`
	TotalHint  int64       `json:"totalHint"`
	Status     string      `json:"status"`
}

// ListPhotos 列出图片资源（kind=photo），keyset 分页口径与剧集列表一致。
func (s *ResourcesService) ListPhotos(filter PhotoFilter) (PhotoPage, *ErrorPayload) {
	limit := clampLimit(filter.Limit)
	cur, fail := decodePhotoCursor(filter.Cursor)
	if fail != nil {
		return PhotoPage{}, fail
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultQueryTimeout)
	defer cancel()
	tx, fail := s.readTx(ctx)
	if fail != nil {
		return PhotoPage{}, fail
	}
	defer func() { _ = tx.Rollback() }()

	where := []string{"r.kind = 'photo'"}
	args := []any{}
	if q := strings.TrimSpace(filter.Q); q != "" {
		clause, qArgs := titleMatchClause("r.title", "r.norm_title", q)
		where = append(where, clause)
		args = append(args, qArgs...)
	}
	whereSQL := strings.Join(where, " AND ")

	var total int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM discovered_resources r WHERE `+whereSQL,
		args...).Scan(&total); err != nil {
		return PhotoPage{}, ptr(classifyQueryErr(err))
	}

	q := `SELECT r.id, r.title, r.size, r.mime,
       COALESCE((SELECT rs.chat_id FROM resource_sources rs
                  WHERE rs.resource_id = r.id AND rs.alive = 1 AND rs.chat_id <> 0
                  ORDER BY rs.message_id ASC LIMIT 1),
                (SELECT sc.chat_id FROM resource_sources rs
                   JOIN source_channels sc ON sc.id = rs.source_id
                  WHERE rs.resource_id = r.id AND rs.alive = 1 AND sc.chat_id <> 0
                  ORDER BY rs.message_id ASC LIMIT 1),
                0),
       COALESCE((SELECT rs.message_id FROM resource_sources rs
                  WHERE rs.resource_id = r.id AND rs.alive = 1
                  ORDER BY rs.message_id ASC LIMIT 1), 0),
       r.last_seen_at, r.download_status, COALESCE(r.document_id, 0)
  FROM discovered_resources r
 WHERE ` + whereSQL
	qArgs := append([]any{}, args...)
	if cur != nil {
		q += ` AND (r.last_seen_at < ? OR (r.last_seen_at = ? AND r.id > ?))`
		qArgs = append(qArgs, cur.lastSeenAt, cur.lastSeenAt, cur.resourceID)
	}
	q += ` ORDER BY r.last_seen_at DESC, r.id ASC LIMIT ?`
	qArgs = append(qArgs, limit+1)

	rows, err := tx.QueryContext(ctx, q, qArgs...)
	if err != nil {
		return PhotoPage{}, ptr(classifyQueryErr(err))
	}
	defer rows.Close()

	items := []PhotoItem{}
	for rows.Next() {
		var it PhotoItem
		var ds string
		if err := rows.Scan(&it.ResourceID, &it.Name, &it.Size, &it.Mime, &it.ChatID,
			&it.MessageID, &it.LastSeenAt, &ds, &it.DocumentID); err != nil {
			return PhotoPage{}, ptr(Failuref(CodeIndexFailed, "读取图片行失败："+err.Error()))
		}
		it.LocalState = localStateOf(ds)
		it.InLibrary = false // 同 GetSeries：片库关联未建立，见那里的 TODO
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return PhotoPage{}, ptr(classifyQueryErr(err))
	}

	page := PhotoPage{Items: items, TotalHint: total, Status: "ok"}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = encodePhotoCursor(last.LastSeenAt, last.ResourceID)
	}
	if len(page.Items) == 0 {
		page.Status = "empty"
	}
	return page, nil
}

// ---------------------------------------------------------------------------
// ④ 线索
// ---------------------------------------------------------------------------

// HintFilter 是 ListHints 的入参。
type HintFilter struct {
	Q      string `json:"q"`
	Cursor string `json:"cursor"`
	Limit  int    `json:"limit"`
}

// HintItem 是线索 tab 的一行：文本清单 + 来源频道 + 时间。
type HintItem struct {
	SourceID     string `json:"sourceId"`
	SourceTitle  string `json:"sourceTitle"`
	SourceHandle string `json:"sourceHandle"`
	// SourceLabel 是前端可直接显示的名字：title → username → sourceId 依次兜底。
	// 真实库里 source_channels.title 常见空串（采集阶段没落频道标题），
	// 直接显示 SourceTitle 会是一行空白，所以这里给一个不撒谎的兜底值。
	SourceLabel string   `json:"sourceLabel"`
	MessageID   int      `json:"messageId"`
	Text        string   `json:"text"`
	Links       []string `json:"links"`
	Names       []string `json:"names"`
	CreatedAt   string   `json:"createdAt"`
}

// HintPage 是线索 tab 的一页。
type HintPage struct {
	Items      []HintItem `json:"items"`
	NextCursor string     `json:"nextCursor"`
	TotalHint  int64      `json:"totalHint"`
	Status     string     `json:"status"`
}

// ListHints 列出文本清单线索（listing_hints，与资源表无关联，只是线索）。
//
// 排序 recent：created_at DESC, source_id ASC, message_id DESC；keyset 三元组。
func (s *ResourcesService) ListHints(filter HintFilter) (HintPage, *ErrorPayload) {
	limit := clampLimit(filter.Limit)

	ctx, cancel := context.WithTimeout(context.Background(), defaultQueryTimeout)
	defer cancel()
	tx, fail := s.readTx(ctx)
	if fail != nil {
		return HintPage{}, fail
	}
	defer func() { _ = tx.Rollback() }()

	where := []string{"1=1"}
	args := []any{}
	if q := strings.TrimSpace(filter.Q); q != "" {
		// 线索是整段文字，同样按「原样 + 折叠标点」两条腿匹配：
		// 用户搜「橙琼明神女录」也要能命中写着「橙•琼明神女录 EP3」的线索。
		where = append(where, "(h.text LIKE ? OR "+looseTitleExpr("h.text")+" LIKE ?)")
		args = append(args, "%"+q+"%", "%"+looseOrSelf(q)+"%")
	}
	whereSQL := strings.Join(where, " AND ")

	var total int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM listing_hints h WHERE `+whereSQL,
		args...).Scan(&total); err != nil {
		return HintPage{}, ptr(classifyQueryErr(err))
	}

	cur, fail := decodeHintCursor(filter.Cursor)
	if fail != nil {
		return HintPage{}, fail
	}

	q := `SELECT h.source_id, COALESCE(s.title, ''), COALESCE(s.username, ''),
       h.message_id, h.text, h.links_json, h.names_json, h.created_at
  FROM listing_hints h
  LEFT JOIN source_channels s ON s.id = h.source_id
 WHERE ` + whereSQL
	qArgs := append([]any{}, args...)
	if cur != nil {
		q += ` AND (h.created_at < ? OR (h.created_at = ? AND (h.source_id > ?
		            OR (h.source_id = ? AND h.message_id < ?))))`
		qArgs = append(qArgs, cur.createdAt, cur.createdAt, cur.sourceID, cur.sourceID, cur.messageID)
	}
	q += ` ORDER BY h.created_at DESC, h.source_id ASC, h.message_id DESC LIMIT ?`
	qArgs = append(qArgs, limit+1)

	rows, err := tx.QueryContext(ctx, q, qArgs...)
	if err != nil {
		return HintPage{}, ptr(classifyQueryErr(err))
	}
	defer rows.Close()

	items := []HintItem{}
	for rows.Next() {
		var it HintItem
		var linksJSON, namesJSON string
		if err := rows.Scan(&it.SourceID, &it.SourceTitle, &it.SourceHandle, &it.MessageID,
			&it.Text, &linksJSON, &namesJSON, &it.CreatedAt); err != nil {
			return HintPage{}, ptr(Failuref(CodeIndexFailed, "读取线索行失败："+err.Error()))
		}
		it.Links = decodeStringArray(linksJSON)
		it.Names = decodeStringArray(namesJSON)
		it.SourceLabel = hintSourceLabel(it.SourceTitle, it.SourceHandle, it.SourceID)
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return HintPage{}, ptr(classifyQueryErr(err))
	}

	page := HintPage{Items: items, TotalHint: total, Status: "ok"}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = encodeHintCursor(last.CreatedAt, last.SourceID, last.MessageID)
	}
	if len(page.Items) == 0 {
		page.Status = "empty"
	}
	return page, nil
}

// hintSourceLabel 给线索行挑一个可显示的名字：title → username → sourceId。
//
// 实测真库（C:\Users\Public\d1probe\search_index.db）里 4 个 source_channels 的 title
// 全是空串、username 也全空，所以只认 title 的话线索页会整列空白。
func hintSourceLabel(title, handle, sourceID string) string {
	if t := strings.TrimSpace(title); t != "" {
		return t
	}
	if h := strings.TrimSpace(handle); h != "" {
		return h
	}
	return sourceID
}

// hintCursor 是线索列表的 keyset 位置。
type hintCursor struct {
	createdAt string
	sourceID  string
	messageID int
}

func encodeHintCursor(createdAt, sourceID string, messageID int) string {
	raw := "h|" + createdAt + "|" + sourceID + "|" + strconv.Itoa(messageID)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeHintCursor(cursor string) (*hintCursor, *ErrorPayload) {
	cursor = strings.TrimSpace(cursor)
	if cursor == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return nil, ptr(Failuref(apperr.CodeInvalidArgument, "cursor 不是合法的分页游标"))
	}
	parts := strings.SplitN(string(raw), "|", 4)
	if len(parts) != 4 || parts[0] != "h" {
		return nil, ptr(Failuref(apperr.CodeInvalidArgument, "cursor 结构不合法"))
	}
	msgID, err := strconv.Atoi(parts[3])
	if err != nil {
		return nil, ptr(Failuref(apperr.CodeInvalidArgument, "cursor 里的消息 ID 不是整数"))
	}
	return &hintCursor{createdAt: parts[1], sourceID: parts[2], messageID: msgID}, nil
}

// decodeStringArray 把库里的 JSON 数组列解析成 []string；坏数据当空数组（展示层容错）。
func decodeStringArray(raw string) []string {
	out := []string{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []string{}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

// ---------------------------------------------------------------------------
// ⑤ 索引状态
// ---------------------------------------------------------------------------

// IndexStatus 是资源发现页顶部状态条需要的全部数字。
type IndexStatus struct {
	SchemaVersion int    `json:"schemaVersion"`
	OK            bool   `json:"ok"`
	ErrorCode     string `json:"errorCode"`
	// Collecting 采集是否正在进行。R-D2：只由 crawl_state.phase = 'running' 决定。
	//
	// 文件 mtime 不参与这个判定：真库里上一轮是撞 20 页上限停下的（phase=partial），
	// 但库刚写完，若按 mtime 算就会在界面上一直说「正在采集」，等于骗人。
	Collecting bool `json:"collecting"`
	// CrawlPhase 是各源 phase 的聚合结果（running > error > partial > idle > none），原样给出。
	CrawlPhase string `json:"crawlPhase"`
	// PhaseLabel 是 CrawlPhase 的中文说法，前端直接显示，不要在 TS 里再抄一份映射。
	PhaseLabel string `json:"phaseLabel"`
	// CrawlStates 逐个源原样带出 phase（多源可能处在不同阶段），供 D3 显示分源状态。
	CrawlStates []CrawlStateItem `json:"crawlStates"`
	// LastCommitAt 只是库文件（含 -wal）最近一次写入时间，仅作展示，不参与 collecting。
	LastCommitAt  string `json:"lastCommitAt"`
	Path          string `json:"path"`
	Resources     int64  `json:"resources"`
	Series        int64  `json:"series"`
	SeriesRes     int64  `json:"seriesResources"`
	Messages      int64  `json:"messages"`
	Hints         int64  `json:"hints"`
	PhotoInSeries int64  `json:"photoInSeries"`
	// Sources 启用中的来源总数（source_channels）。
	//
	// 为什么不拿 CrawlStates 的长度顶替：关键词搜索出来的频道也是来源，
	// 但它没有「扫到哪一页」这个概念，crawl_state 里没有行。用 crawl_state
	// 计数会让状态条写着「3 来源」，而资源列表里明明有一二十个频道的剧。
	Sources int64 `json:"sources"`
	// Migration 只在 Migrate() 的返回值里出现（刷新状态时为 null）。
	Migration *MigrationInfo `json:"migration"`
}

// CrawlStateItem 是 crawl_state 的一行原样快照。
type CrawlStateItem struct {
	SourceID   string `json:"sourceId"`
	Phase      string `json:"phase"`
	PhaseLabel string `json:"phaseLabel"`
	NextOffset int64  `json:"nextOffset"`
	UpdatedAt  string `json:"updatedAt"`
	Note       string `json:"note"`
}

// phaseLabel 把 crawl_state.phase 翻成中文。
//
// 取值以 internal/searchindex 的 Phase* 常量为主（idle/running/partial/error），
// 同时兜住历史库里可能出现的别的写法（done / page_limit / msg_limit / permission / flood）。
func phaseLabel(phase string) string {
	switch phase {
	case "running":
		return "正在采集"
	case "idle", "done":
		return "已采集完成"
	case "partial", "page_limit":
		return "上次撞页数上限，可继续"
	case "msg_limit":
		return "上次撞条数上限，可继续"
	case "permission":
		return "权限不足"
	case "flood":
		return "触发限流，稍后重试"
	case "error":
		return "采集出错"
	case "", "none":
		return "尚未采集"
	default:
		return "状态未知（" + phase + "）"
	}
}

// IndexStatus 返回索引库的可观测状态。
//
// collecting 的唯一判据是 crawl_state 里存在 phase = 'running' 的源；文件 mtime 只用来
// 算 lastCommitAt（给人看「上次写入是什么时候」），不参与 collecting。
func (s *ResourcesService) IndexStatus() (IndexStatus, *ErrorPayload) {
	st := IndexStatus{Path: s.IndexPath()}

	ctx, cancel := context.WithTimeout(context.Background(), defaultQueryTimeout)
	defer cancel()
	tx, fail := s.readTx(ctx)
	if fail != nil {
		st.ErrorCode = fail.Code
		return st, fail
	}
	defer func() { _ = tx.Rollback() }()

	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&st.SchemaVersion); err != nil {
		return st, ptr(classifyQueryErr(err))
	}

	rows, err := tx.QueryContext(ctx, `
SELECT source_id, phase, next_offset, updated_at, COALESCE(note, '')
  FROM crawl_state
 ORDER BY source_id ASC`)
	if err != nil {
		return st, ptr(classifyQueryErr(err))
	}
	defer rows.Close()

	st.CrawlStates = []CrawlStateItem{}
	hasPartial, hasError := false, false
	distinct := []string{}
	for rows.Next() {
		var cs CrawlStateItem
		if err := rows.Scan(&cs.SourceID, &cs.Phase, &cs.NextOffset, &cs.UpdatedAt, &cs.Note); err != nil {
			return st, ptr(Failuref(CodeIndexFailed, "读取采集状态失败："+err.Error()))
		}
		cs.PhaseLabel = phaseLabel(cs.Phase)
		st.CrawlStates = append(st.CrawlStates, cs)
		seen := false
		for _, p := range distinct {
			if p == cs.Phase {
				seen = true
				break
			}
		}
		if !seen {
			distinct = append(distinct, cs.Phase)
		}
		switch cs.Phase {
		case "running":
			st.Collecting = true
		case "partial", "page_limit", "msg_limit":
			hasPartial = true
		case "error", "permission", "flood":
			hasError = true
		}
	}
	if err := rows.Err(); err != nil {
		return st, ptr(classifyQueryErr(err))
	}

	switch {
	case len(distinct) == 1:
		// 所有源处在同一个 phase：原样带出，不做归一（done 就写 done，permission 就写 permission）。
		st.CrawlPhase = distinct[0]
	case st.Collecting:
		st.CrawlPhase = "running"
	case hasError:
		st.CrawlPhase = "error"
	case hasPartial:
		st.CrawlPhase = "partial"
	case len(st.CrawlStates) > 0:
		st.CrawlPhase = "idle"
	default:
		st.CrawlPhase = "none"
	}
	st.PhaseLabel = phaseLabel(st.CrawlPhase)

	if err := tx.QueryRowContext(ctx, `
SELECT (SELECT COUNT(*) FROM discovered_resources),
       (SELECT COUNT(*) FROM series),
       (SELECT COUNT(*) FROM series_resources),
       (SELECT COUNT(*) FROM indexed_messages),
       (SELECT COUNT(*) FROM listing_hints),
       (SELECT COUNT(*) FROM series_resources sr
          JOIN discovered_resources r ON r.id = sr.resource_id
         WHERE r.kind = 'photo'),
       (SELECT COUNT(*) FROM source_channels)`).
		Scan(&st.Resources, &st.Series, &st.SeriesRes, &st.Messages, &st.Hints,
			&st.PhotoInSeries, &st.Sources); err != nil {
		return st, ptr(classifyQueryErr(err))
	}

	if mtime, ok := s.latestWriteTime(ctx, tx); ok {
		st.LastCommitAt = mtime.UTC().Format(time.RFC3339)
	}
	st.OK = true
	return st, nil
}

// Migrate 是 GUI 上「升级索引」的显式动作（默认不会自动迁移）。
//
// 语义（D3 要求）：
//   - 只在这个动作里用读写连接：数据目录 → 库路径 → searchindex.Migrate（内部
//     用 `_txlock=immediate` 抢写锁 + busy_timeout(5000)，迁移前自动备份 pre-v4）；
//   - 抢不到写锁 → INDEX_BUSY（可重试），库版本保持不变；
//   - 其它失败 → INDEX_FAILED，同样回滚、版本不变；
//   - 库比程序新 → INDEX_TOO_NEW；
//   - 成功后返回**新的** IndexStatus（前端直接替换状态条，不用再拉一次）。
//
// 迁移前先把自己的只读长连接关掉：WAL 下读写可以并存，但迁移要抢写锁，
// 留着一个我们自己持有的连接只会让「是谁占着库」这件事更难看清。
func (s *ResourcesService) Migrate() (IndexStatus, *ErrorPayload) {
	path := s.IndexPath()
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return IndexStatus{Path: path}, ptr(Failuref(CodeIndexMissing,
				"索引库不存在，先采集一次再升级："+path))
		}
		return IndexStatus{Path: path}, ptr(Failuref(CodeIndexFailed, "索引库无法访问："+err.Error()))
	}

	_ = s.Close()

	ctx, cancel := context.WithTimeout(context.Background(), migrateTimeout)
	defer cancel()

	rep, err := searchindex.Migrate(ctx, path)
	if err != nil {
		code := CodeIndexFailed
		msg := "升级索引失败（库版本未变）：" + err.Error()
		switch {
		case isBusyErr(err):
			code = CodeIndexBusy
			msg = "索引库正被占用（可能正在采集），稍后重试（" + err.Error() + "）"
		case errors.Is(err, searchindex.ErrSchemaTooNew):
			code = CodeIndexTooNew
			msg = "索引库版本高于本程序：" + err.Error()
		}
		// 失败也把能读到的状态带回去（读不到就只带码与路径），前端据此决定是否给重试。
		st, _ := s.IndexStatus()
		if st.Path == "" {
			st.Path = path
		}
		st.ErrorCode = string(code)
		return st, ptr(Failuref(code, msg))
	}

	st, fail := s.IndexStatus()
	if fail != nil {
		return st, fail
	}
	st.Migration = &MigrationInfo{
		FromVersion:    rep.FromVersion,
		ToVersion:      rep.ToVersion,
		BackupPath:     rep.BackupPath,
		Backfill:       rep.Backfill,
		AlreadyCurrent: rep.AlreadyCurrent,
	}
	return st, nil
}

// MigrateInfo 是 Migrate 成功后带回的一次性迁移信息（前端展示「备份在哪」）。
//
// 单独嵌一层而不是摊平：IndexStatus 是每次刷新都在的状态快照，迁移信息是
// 「刚才那一下发生了什么」，两者语义不同，混在一起容易被当成常态字段。
type MigrationInfo struct {
	FromVersion    int    `json:"fromVersion"`
	ToVersion      int    `json:"toVersion"`
	BackupPath     string `json:"backupPath"`
	Backfill       string `json:"backfill"`
	AlreadyCurrent bool   `json:"alreadyCurrent"`
}

// latestWriteTime 取「这批数据是什么时候采进来的」。
//
// 优先读库内时间（resource_sources.seen_at 的最近一条），只有在库里没有任何
// 采集记录时才退回文件 mtime。原因是 mtime 跟数据无关：复制、备份、解压一个
// 几天前的库都会让 mtime 变成"刚刚"，界面就会把旧数据显示成「刚写过」，而用户
// 正是靠这行判断自己的采集是不是还在跑。
//
// 查询走调用方已经打开的只读事务（IndexStatus 的 tx）：既不额外占一个连接，
// 也不会和时间戳来自不同快照的计数对不上。
func (s *ResourcesService) latestWriteTime(ctx context.Context, tx *sql.Tx) (time.Time, bool) {
	if tx != nil {
		for _, q := range []string{
			`SELECT COALESCE(MAX(seen_at),'') FROM resource_sources`,
			`SELECT COALESCE(MAX(last_seen_at),'') FROM series`,
		} {
			var raw string
			if err := tx.QueryRowContext(ctx, q).Scan(&raw); err != nil || raw == "" {
				continue
			}
			// 库里统一存 UTC 的 RFC3339；解析失败就换下一条来源，绝不猜。
			if t, err := time.Parse(time.RFC3339, raw); err == nil {
				return t.UTC(), true
			}
		}
	}

	var latest time.Time
	ok := false
	for _, p := range []string{s.IndexPath(), s.IndexPath() + "-wal"} {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		if !ok || fi.ModTime().After(latest) {
			latest = fi.ModTime()
			ok = true
		}
	}
	return latest, ok
}

// encodePhotoCursor 图片列表的游标。
//
// 图片的主键是 TEXT（r.id），剧集是自增整数，两者的 keyset 语义不同，所以游标格式
// 也必须分开（"p|last_seen_at|resource_id"），避免把剧集游标误用到图片列表上。
func encodePhotoCursor(lastSeenAt, resourceID string) string {
	raw := "p|" + lastSeenAt + "|" + resourceID
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// photoCursor 是图片列表的 keyset 位置。
type photoCursor struct {
	lastSeenAt string
	resourceID string
}

func decodePhotoCursor(cursor string) (*photoCursor, *ErrorPayload) {
	cursor = strings.TrimSpace(cursor)
	if cursor == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return nil, ptr(Failuref(apperr.CodeInvalidArgument, "cursor 不是合法的分页游标"))
	}
	parts := strings.SplitN(string(raw), "|", 3)
	if len(parts) != 3 || parts[0] != "p" {
		return nil, ptr(Failuref(apperr.CodeInvalidArgument, "cursor 不是图片列表的游标"))
	}
	return &photoCursor{lastSeenAt: parts[1], resourceID: parts[2]}, nil
}

// classifyQueryErr 把查询阶段的错误统一翻译成前端能懂的码。
func classifyQueryErr(err error) ErrorPayload {
	if isBusyErr(err) {
		return Failuref(CodeIndexBusy, "索引库正被占用，稍后重试（"+err.Error()+"）")
	}
	return Failuref(CodeIndexFailed, "读索引库失败："+err.Error())
}

// peerImporter 是「让频道变成可访问」的最小接口，由 telegram.Client 实现。
//
// 两条路并存：
//   - ImportChannelPeer：索引库里已有 access_hash 时直接注入（快，零网络）；
//   - WarmChannels：真采集库的 access_hash 实测全是 0，只能靠「当前账号的对话列表
//     + 公开用户名」把实体灌进 peer 缓存（一次 RPC）。
//
// 用接口而不是直接依赖 telegram 包：这里只读查询层，测试传假实现即可覆盖分支。
type peerImporter interface {
	ImportChannelPeer(ctx context.Context, channelID, accessHash int64) error
	WarmChannels(ctx context.Context, chatIDs []int64, usernames map[int64]string) (map[int64]bool, error)
}

// PeerPrep 是 PreparePeers 的结果，前端只用来决定「能不能直接播放/下载」。
type PeerPrep struct {
	// Ready 是已预热（或本来就缓存着）的频道数。
	Ready int `json:"ready"`
	// ReadyIds 是预热成功的频道 ID，前端按它把这几个频道记成「本次会话已就绪」。
	ReadyIds []int64 `json:"readyIds"`
	// Missing 是索引库里找不到 access_hash 的频道数。
	Missing int `json:"missing"`
	// Failed 是预热失败的频道数（多为未登录、频道已失效）。
	Failed int `json:"failed"`
	// Notes 是给人看的原因，最多 3 条。
	Notes []string `json:"notes"`
}

// preparePeerTimeout 是一次预热调用的总时限；通常只有 1~3 个频道。
const preparePeerTimeout = 20 * time.Second

// PreparePeers 为「采集来的频道」预热 peer 缓存。
//
// 为什么必须在前端点播放/下载之前调用：这些频道从未在会话列表里打开过，
// peers 缓存里没有 access_hash，resolvePeer 只能拿 AccessHash 0 去问服务端，
// 被拒后表现为「无法定位会话（not_found）」或任务一建就失败。
//
// 这里只读库取 (chat_id, access_hash)，交给 telegram.Client 写进 peers 缓存
// （bbolt，与登录态同一份；写一次之后重启也有效）。
func (s *ResourcesService) PreparePeers(chatIDs []int64) (PeerPrep, *ErrorPayload) {
	ids := make([]int64, 0, len(chatIDs))
	seen := make(map[int64]bool, len(chatIDs))
	for _, id := range chatIDs {
		if id == 0 || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return PeerPrep{Notes: []string{"这条资源没有来源频道，无法直接播放或下载"}}, nil
	}
	if s.peer == nil {
		return PeerPrep{}, ptr(Failuref(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，无法预热频道"))
	}

	db, perr := s.conn()
	if perr != nil {
		return PeerPrep{}, perr
	}

	ctx, cancel := context.WithTimeout(context.Background(), preparePeerTimeout)
	defer cancel()

	var out PeerPrep
	// pending 是「库里没有 access_hash」的频道，交给 WarmChannels 用对话列表/用户名去换。
	pending := make([]int64, 0, len(ids))
	usernames := make(map[int64]string, len(ids))

	for _, id := range ids {
		var hash int64
		var username string
		err := db.QueryRowContext(ctx, `
SELECT COALESCE(access_hash, 0), COALESCE(username, '') FROM source_channels
 WHERE chat_id = ?
 ORDER BY updated_at DESC LIMIT 1`, id).Scan(&hash, &username)
		if errors.Is(err, sql.ErrNoRows) {
			out.Missing++
			out.Notes = appendPeerNote(out.Notes,
				"频道 "+strconv.FormatInt(id, 10)+" 不在索引库的来源里（可能是旧采集留下的行）")
			continue
		}
		if err != nil {
			return PeerPrep{}, ptr(classifyQueryErr(err))
		}
		if username != "" {
			usernames[id] = username
		}
		if hash != 0 {
			if err := s.peer.ImportChannelPeer(ctx, id, hash); err == nil {
				out.Ready++
				out.ReadyIds = append(out.ReadyIds, id)
				continue
			}
		}
		pending = append(pending, id)
	}

	if len(pending) > 0 {
		ready, err := s.peer.WarmChannels(ctx, pending, usernames)
		if err != nil {
			out.Failed += len(pending)
			out.Notes = appendPeerNote(out.Notes, apperr.MessageOf(err))
			return out, nil
		}
		for _, id := range pending {
			if ready[id] {
				out.Ready++
				out.ReadyIds = append(out.ReadyIds, id)
				continue
			}
			out.Failed++
			out.Notes = appendPeerNote(out.Notes,
				"频道 "+strconv.FormatInt(id, 10)+" 尚未加入当前账号（也没有公开用户名），打不开")
		}
	}
	return out, nil
}

// appendPeerNote 最多保留 3 条说明，避免一次把一堆失败原因全砸到界面上。
func appendPeerNote(notes []string, note string) []string {
	if len(notes) >= 3 {
		return notes
	}
	return append(notes, note)
}

// ── 在线搜索（Phase E）：把「已加入频道 + 搜到的频道」搜成同一份资源 ──────────────

// ResourceSearchRequest 是界面「在线搜索」的入参。
type ResourceSearchRequest struct {
	// Query 是关键词，必填。
	Query string `json:"query"`
	// Scope 取 channels（只在频道搜索里找）/ joined（只搜已加入）/ all（两者都搜），默认 all。
	Scope string `json:"scope"`
	// Pages 是每条腿最多翻几页（搜索频道真的翻页），默认 2、上限 20。
	Pages int `json:"pages"`
	// Cursor 是上一次结果里的 nextCursor，给了就从那里续翻。
	Cursor string `json:"cursor"`
}

// ResourceSearchReport 是界面要显示的搜索摘要（落库结果另见 IndexStatus）。
type ResourceSearchReport struct {
	Query      string `json:"query"`
	Scope      string `json:"scope"`
	Pages      int    `json:"pages"`
	Channels   int    `json:"channels"`
	Scanned    int    `json:"scanned"`
	Resources  int    `json:"resources"`
	// Inserted 是这批结果里**新入库**的资源条数（重复命中的是 0）。
	//
	// 界面用它区分「这一页真的带来新东西」与「这一页命中的消息库里早就有」，
	// 后者以前只显示「新增资源 0」，看着像翻页没生效。
	Inserted int `json:"inserted"`
	Hints    int `json:"hints"`
	// ExpandedInserted 是这次搜索**自动**从「文本清单」线索里取回并新增的资源条数。
	//
	// 用户诉求：搜剧集时不该先去线索里手动「取回链接」，内容要直接拿过来。
	// 所以搜索一边返回命中、一边把清单里的链接取回落库；这里把「其中多少是新资源」
	// 单独报出来，界面才能说明「新增 N 条里有 M 条是清单展开来的」。
	ExpandedInserted int `json:"expandedInserted"`
	// ExpandedLinks 参与自动展开的清单链接数；ExpandSkipped 是受预算上限没展开的条数。
	ExpandedLinks int `json:"expandedLinks"`
	ExpandSkipped int `json:"expandSkipped"`
	// ExpandedFetched 成功取回并落库的消息条数。
	ExpandedFetched int `json:"expandedFetched"`
	// ExpandError 自动展开这一步失败的原因（搜索本身已经成功，不推翻结果）。
	ExpandError string `json:"expandError,omitempty"`
	// ExpandFailed 取不回来的清单链接（逐条给原因，不吞）。
	ExpandFailed []HintLinkFailure `json:"expandFailed,omitempty"`
	NextCursor   string            `json:"nextCursor,omitempty"`
	HasMore      bool              `json:"hasMore"`
	ElapsedMs    int64             `json:"elapsedMs"`
	// Throttled 表示本次一条消息都没拿到（多为频率限制），文案里会提示稍后再试。
	Throttled bool `json:"throttled,omitempty"`
}

// ResourceSearchFunc 是真正去 Telegram 搜索并落库的实现，由 main 注入。
//
// 用函数而不是接口：本包不依赖 internal/telegram（查询层不该被连接层绑住），
// 搜索要打开可写的索引库，也由注入方负责，service 只负责参数校验与错误翻译。
type ResourceSearchFunc func(ctx context.Context, indexPath string, req ResourceSearchRequest) (ResourceSearchReport, error)

// NewResourcesServiceWithSearch 是带「在线搜索」的构造入口。
//
// 搜索实现只能从 Go 侧注入，故意不做成导出方法：Wails 会把导出方法绑到前端，
// 那样界面就能改掉搜索实现（传 null 直接把功能打哑）。
func NewResourcesServiceWithSearch(dataDir string, peer peerImporter, searcher ResourceSearchFunc) *ResourcesService {
	s := NewResourcesService(dataDir)
	if peer != nil {
		s.peer = peer
	}
	s.searcher = searcher
	return s
}

// Search 跑一次「在线搜索」：请求真发到 Telegram，结果写进索引库，返回摘要。
//
// 搜完会关掉长驻只读连接，让下一次 status/series 查询重新打开，避免界面拿着
// 搜索前的快照继续显示旧数字。
func (s *ResourcesService) Search(req ResourceSearchRequest) (ResourceSearchReport, *ErrorPayload) {
	req.Query = strings.TrimSpace(req.Query)
	if req.Query == "" {
		return ResourceSearchReport{}, ptr(Failuref(apperr.CodeInvalidArgument, "搜索关键词不能为空"))
	}
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope == "" {
		scope = "all"
	}
	if scope != "channels" && scope != "joined" && scope != "all" {
		return ResourceSearchReport{}, ptr(Failuref(apperr.CodeInvalidArgument, "未知搜索范围："+req.Scope))
	}
	if req.Pages <= 0 {
		req.Pages = 2
	}
	if req.Pages > 20 {
		req.Pages = 20
	}
	req.Scope = scope

	s.mu.Lock()
	fn := s.searcher
	s.mu.Unlock()
	if fn == nil {
		return ResourceSearchReport{}, ptr(Failuref(CodeIndexFailed,
			"在线搜索未接入（需要已登录的 Telegram 连接）"))
	}

	ctx, cancel := context.WithTimeout(context.Background(), searchTimeout)
	defer cancel()

	// 先断掉长驻只读连接：搜索要写库（必要时还会升级 schema），
	// 让只读连接抱着旧快照既可能挡住迁移，也会在搜完之后继续显示旧数字。
	_ = s.Close()

	started := time.Now()
	rep, err := fn(ctx, s.IndexPath(), req)
	if err != nil {
		if isBusyErr(err) {
			return ResourceSearchReport{}, ptr(Failuref(CodeIndexBusy,
				"索引库正被占用（采集可能正在跑），稍后重试"))
		}
		return ResourceSearchReport{}, ptr(Failuref(CodeIndexFailed, "搜索失败："+err.Error()))
	}
	if rep.ElapsedMs == 0 {
		rep.ElapsedMs = time.Since(started).Milliseconds()
	}

	// 库变了：丢掉长驻只读连接，下次查询重建（否则界面可能读到搜索前的快照）。
	_ = s.Close()

	// 搜索完顺手把「与关键词相关」的清单线索里的链接取回来：
	// 用户诉求是「搜剧集应该直接把内容拿过来、并且允许翻页」，不该让他先去线索 tab
	// 手动点「取回链接」。只对 GUI 这条链路做（tgsearch 的 CLI 契约不动，下游不受影响）。
	rep = s.autoExpandHintLinks(rep, req.Query, started)
	return rep, nil
}

// searchTimeout 是一次在线搜索的总时限：两条腿 × 每页 100 条 × 最多 20 页，
// 真机实测「2 页 + 12 个频道」约 22 秒，给到 180s 留足慢网与翻页余量。
const searchTimeout = 180 * time.Second

// ── 线索展开（把文本清单里的消息链接取回成真实资源）────────────────────
//
// 背景（真机报障，2027-01-02）：「线索」tab 有几十条清单消息，每条正文里一串
// t.me 链接，可「剧集」只有一个——因为剧集只统计真实文件资源，而清单消息里的
// 链接从来没被取回来过。这里给线索卡加一个显式的「取回链接」动作：按链接逐条
// 取消息 → 走与搜索同源的落库路径 → 剧集随之变多。
//
// 红线：取不回来的链接逐条上报原因，不造资源、不报成功。

// HintLinkFailure 是一条链接取不回来的原因。
type HintLinkFailure struct {
	Link   string `json:"link"`
	Reason string `json:"reason"`
}

// HintExpandReport 是一次线索展开的结果。
type HintExpandReport struct {
	SourceID  string `json:"sourceId"`
	MessageID int    `json:"messageId"`
	// Links 参与处理的链接数（去重后）。
	Links int `json:"links"`
	// Fetched 成功取回的消息条数。
	Fetched int `json:"fetched"`
	// Channels 涉及多少个频道。
	Channels int `json:"channels"`
	// Resources 本批落库的资源行数；Inserted 其中新增的。
	Resources int `json:"resources"`
	Inserted  int `json:"inserted"`
	Hints     int `json:"hints"`
	// Failed 取不回来的链接与原因（界面要能逐条看，不能只说「部分失败」）。
	Failed []HintLinkFailure `json:"failed,omitempty"`
	// ElapsedMs 耗时。
	ElapsedMs int64 `json:"elapsedMs"`
}

// HintExpandFunc 是「按链接取回消息并落库」的实现，由 main 注入。
//
// 与 ResourceSearchFunc 同理：查询层不依赖连接层，写库由注入方负责。
type HintExpandFunc func(ctx context.Context, indexPath string, links []string) (HintExpandReport, error)

// SetHintExpander 注入线索展开实现（只能从 Go 侧注入，不做成导出方法）。
func (s *ResourcesService) SetHintExpander(fn HintExpandFunc) {
	s.mu.Lock()
	s.expander = fn
	s.mu.Unlock()
}

// ExpandHint 把一条线索里的链接逐条取回并落库，返回真实计数。
func (s *ResourcesService) ExpandHint(sourceID string, messageID int) (HintExpandReport, *ErrorPayload) {
	sourceID = strings.TrimSpace(sourceID)
	if sourceID == "" || messageID <= 0 {
		return HintExpandReport{}, ptr(Failuref(apperr.CodeInvalidArgument, "线索定位参数不完整"))
	}

	s.mu.Lock()
	fn := s.expander
	s.mu.Unlock()
	if fn == nil {
		return HintExpandReport{}, ptr(Failuref(CodeIndexFailed,
			"取回线索链接未接入（需要已登录的 Telegram 连接）"))
	}

	// 读链接清单：只读连接读一次就关，别让长驻快照挡住后面的写。
	readCtx, cancelRead := context.WithTimeout(context.Background(), defaultQueryTimeout)
	links, fail := s.hintLinks(readCtx, sourceID, messageID)
	cancelRead()
	if fail != nil {
		return HintExpandReport{}, fail
	}
	if len(links) == 0 {
		return HintExpandReport{}, ptr(Failuref(apperr.CodeInvalidArgument,
			"这条线索里没有链接（纯文本清单），没有可取的资源"))
	}

	ctx, cancel := context.WithTimeout(context.Background(), hintExpandTimeout)
	defer cancel()
	_ = s.Close()

	started := time.Now()
	rep, err := fn(ctx, s.IndexPath(), links)
	if err != nil {
		if isBusyErr(err) {
			return HintExpandReport{}, ptr(Failuref(CodeIndexBusy,
				"索引库正被占用（采集可能正在跑），稍后重试"))
		}
		return HintExpandReport{}, ptr(Failuref(CodeIndexFailed, "取回线索链接失败："+err.Error()))
	}
	rep.SourceID = sourceID
	rep.MessageID = messageID
	if rep.ElapsedMs == 0 {
		rep.ElapsedMs = time.Since(started).Milliseconds()
	}
	_ = s.Close()
	return rep, nil
}

// hintLinks 读出某条线索的链接清单。
func (s *ResourcesService) hintLinks(ctx context.Context, sourceID string, messageID int) ([]string, *ErrorPayload) {
	tx, fail := s.readTx(ctx)
	if fail != nil {
		return nil, fail
	}
	defer func() { _ = tx.Rollback() }()

	var raw string
	err := tx.QueryRowContext(ctx,
		`SELECT links_json FROM listing_hints WHERE source_id = ? AND message_id = ?`,
		sourceID, messageID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ptr(Failuref(apperr.CodeNotFound, "这条线索不在索引库里（可能已随库重建）"))
	}
	if err != nil {
		return nil, ptr(classifyQueryErr(err))
	}
	return decodeStringArray(raw), nil
}

// hintExpandTimeout 是一次线索展开的总时限：一条链接一次 RPC，
// 一条线索常见 10–20 条链接，给 120s 留足慢网余量。
const hintExpandTimeout = 120 * time.Second

// ── 搜索时自动展开清单链接 ─────────────────────────────────────────────
//
// 用户诉求（2027-01-02）：「搜索剧集应该直接把内容拿过来，并允许翻页」——上一版
// 要求用户先去「线索」tab 手动点「取回 N 条链接」，被明确判为不满足预期。
//
// 所以搜索成功后，本服务自己按关键词去 listing_hints 里捞相关清单线索（与线索 tab
// 同一套「原样 + 折叠标点」匹配），把里面的 t.me 链接交给注入的展开实现逐条取回，
// 走的是与手动「取回链接」完全同一条落库路径，因此搜出来的剧集与它们合成一份。
//
// 只做 GUI 这条链路：tgsearch 的 `-action search` 不经过 service，CLI 的 flag 与
// 对外 JSON 一字不动，下游（OMIYARA 追更管家）行为不受影响。
// 取不回来的链接与没展开的条数都如实报出来，不假装全都取到了。

const (
	// hintAutoExpandLinks 一次搜索自动展开的链接上限：一条清单常见 10–20 条链接，
	// 25 条能整条取完最近的一条清单。
	//
	// 定 25 而不是更大是按实测算的：真机副本上取一条链接 ≈2.4 秒（6 条 14.2s），
	// 25 条约 60 秒，正好落在下面的时间上限里，不会取到一半被掐断。
	// 剩下的条数如实报出来，用户可以点「继续翻页」或线索卡上的「取回 N 条链接」补齐。
	hintAutoExpandLinks = 25
	// hintAutoExpandRows 一次搜索最多看多少条线索行（按最近写入优先）。
	hintAutoExpandRows = 30
	// hintAutoExpandTimeout 自动展开的时间上限，超时就停并如实说明。
	hintAutoExpandTimeout = 90 * time.Second
)

// autoExpandHintLinks 把与关键词相关的清单线索里的链接取回并落库，返回补齐后的报告。
//
// 失败不推翻搜索本身：搜索已经成功落库，这里失败只写进报告的 expandError。
func (s *ResourcesService) autoExpandHintLinks(rep ResourceSearchReport, query string, started time.Time) ResourceSearchReport {
	if strings.TrimSpace(query) == "" {
		return rep
	}
	s.mu.Lock()
	fn := s.expander
	s.mu.Unlock()
	if fn == nil {
		// 没接入展开实现（比如未登录）：搜索照常返回，不报错、不假装展开过。
		return rep
	}

	readCtx, cancelRead := context.WithTimeout(context.Background(), defaultQueryTimeout)
	links, skipped, fail := s.hintLinksForQuery(readCtx, query, hintAutoExpandLinks)
	cancelRead()
	rep.ExpandSkipped = skipped
	if fail != nil {
		rep.ExpandError = fail.Code + " " + fail.Message
		return rep
	}
	if len(links) == 0 {
		return rep
	}

	// 再丢一次长驻只读连接：展开要写库。
	_ = s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), hintAutoExpandTimeout)
	defer cancel()

	ex, err := fn(ctx, s.IndexPath(), links)
	rep.ExpandedLinks = len(links)
	if err != nil {
		rep.ExpandError = err.Error()
		_ = s.Close()
		return rep
	}
	rep.ExpandedInserted = ex.Inserted
	rep.ExpandedFetched = ex.Fetched
	rep.ExpandFailed = ex.Failed
	rep.Inserted += ex.Inserted
	rep.Resources += ex.Resources
	rep.Hints += ex.Hints
	if rep.ElapsedMs == 0 || time.Since(started).Milliseconds() > rep.ElapsedMs {
		// 搜索本身耗时 + 展开耗时要一起算，界面上的秒数才是这一轮真实等待。
		rep.ElapsedMs = time.Since(started).Milliseconds()
	}
	_ = s.Close()
	return rep
}

// hintLinksForQuery 按关键词捞相关线索里的链接（去重、按上限截断）。
//
// 匹配方式与线索 tab 的 ListHints 一致：原样子串 + 折叠标点后子串，两条腿都留，
// 所以搜「橙琼明神女录」也能命中写着「橙•琼明神女录 EP3」的清单。
// 返回的 skipped 是超过 limit 没展开的链接数。
func (s *ResourcesService) hintLinksForQuery(ctx context.Context, q string, limit int) ([]string, int, *ErrorPayload) {
	tx, fail := s.readTx(ctx)
	if fail != nil {
		return nil, 0, fail
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx,
		`SELECT links_json FROM listing_hints h
		  WHERE h.text LIKE ? OR `+looseTitleExpr("h.text")+` LIKE ?
		  ORDER BY h.created_at DESC, h.source_id ASC, h.message_id DESC
		  LIMIT ?`,
		"%"+q+"%", "%"+looseOrSelf(q)+"%", hintAutoExpandRows)
	if err != nil {
		return nil, 0, ptr(classifyQueryErr(err))
	}
	defer rows.Close()

	seen := map[string]bool{}
	var links []string
	skipped := 0
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, 0, ptr(Failuref(CodeIndexFailed, "读取线索行失败："+err.Error()))
		}
		for _, l := range decodeStringArray(raw) {
			l = strings.TrimSpace(l)
			if l == "" || seen[l] {
				continue
			}
			seen[l] = true
			if len(links) >= limit {
				skipped++
				continue
			}
			links = append(links, l)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, ptr(classifyQueryErr(err))
	}
	return links, skipped, nil
}
