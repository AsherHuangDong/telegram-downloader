package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-faster/errors"
	_ "modernc.org/sqlite"
)

// HistoryRecord 是一条下载历史。
type HistoryRecord struct {
	// ID 自增主键。
	ID int64 `json:"id"`
	// ChatID 所属聊天 ID。
	ChatID int64 `json:"chatId"`
	// ChatName 所属聊天名称（用于历史列表直接展示）。
	ChatName string `json:"chatName"`
	// MessageID 源消息 ID。
	MessageID int `json:"messageId"`
	// DocID Telegram 文档 ID（照片为 Photo ID）。
	//
	// 转发后不变，是「同一份文件只存一份」的键：下次在别的会话里下到同一个文件时，
	// 直接复用本地已有的那份，不再走网络。
	DocID int64 `json:"docId"`
	// FileName 原始文件名。
	FileName string `json:"fileName"`
	// SavedAs 实际落盘的文件名（可能被用户改过）。
	SavedAs string `json:"savedAs"`
	// Path 文件绝对路径。
	Path string `json:"path"`
	// Size 文件字节数。
	Size int64 `json:"size"`
	// Status 下载结果：completed / failed / canceled。
	Status string `json:"status"`
	// Error 失败原因（Status 为 failed 时有值）。
	Error string `json:"error"`
	// FileMissing 记录成功下载过，但本地文件已经不在了（被移动 / 删除 / 改名）。
	//
	// 这个标记让「已下载」徽标和秒传都不再认这条路径：文件都没了，
	// 硬链接过去只会得到一个断链。
	FileMissing bool `json:"fileMissing"`
	// CreatedAt 记录创建时间。
	CreatedAt time.Time `json:"createdAt"`
}

// 下载结果状态常量。
const (
	StatusCompleted = "completed"
	StatusFailed    = "failed"
	StatusCanceled  = "canceled"
)

// History 是下载历史仓储。
type History struct {
	db *sql.DB
}

// OpenHistory 打开历史数据库并执行迁移。
//
// 采用 modernc.org/sqlite（纯 Go，无需 CGO），与 Wails v3 自带方案一致，
// 保证 Windows 上交叉编译无阻碍。
func OpenHistory(path string) (*History, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, errors.Wrap(err, "open sqlite")
	}

	// SQLite 单写者模型，限制连接数避免写冲突（database/sql 默认池会并发开连接）。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err = db.Ping(); err != nil {
		_ = db.Close()
		return nil, errors.Wrap(err, "ping sqlite")
	}

	h := &History{db: db}
	if err = h.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return h, nil
}

// migrate 执行数据库迁移。
//
// 迁移策略：可回滚的增量迁移。每一步都是「建表 / 加列」这类幂等操作，
// 记录已执行的版本号到 schema_migrations 表，未来演进时按版本递进。
func (h *History) migrate(ctx context.Context) error {
	const createMigrations = `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER PRIMARY KEY,
    applied_at TEXT NOT NULL
)`
	if _, err := h.db.ExecContext(ctx, createMigrations); err != nil {
		return errors.Wrap(err, "create schema_migrations")
	}

	const createHistory = `
CREATE TABLE IF NOT EXISTS download_history (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    chat_id    INTEGER NOT NULL,
    chat_name  TEXT    NOT NULL DEFAULT '',
    message_id INTEGER NOT NULL,
    file_name  TEXT    NOT NULL,
    saved_as   TEXT    NOT NULL,
    path       TEXT    NOT NULL,
    size       INTEGER NOT NULL DEFAULT 0,
    status     TEXT    NOT NULL,
    error      TEXT    NOT NULL DEFAULT '',
    created_at TEXT    NOT NULL
)`
	if _, err := h.db.ExecContext(ctx, createHistory); err != nil {
		return errors.Wrap(err, "create download_history")
	}

	const createIndex = `
CREATE INDEX IF NOT EXISTS idx_history_created_at ON download_history (created_at DESC)`
	if _, err := h.db.ExecContext(ctx, createIndex); err != nil {
		return errors.Wrap(err, "create index")
	}

	// v2：未完成下载（断点续传）记录。tmp_path 唯一，
	// 同一个临时文件在下载过程中反复 upsert 而不是每次新增。
	const createPartial = `
CREATE TABLE IF NOT EXISTS download_partial (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    chat_id    INTEGER NOT NULL,
    chat_name  TEXT    NOT NULL DEFAULT '',
    message_id INTEGER NOT NULL,
    file_name  TEXT    NOT NULL DEFAULT '',
    save_name  TEXT    NOT NULL DEFAULT '',
    dir        TEXT    NOT NULL,
    tmp_path   TEXT    NOT NULL UNIQUE,
    size       INTEGER NOT NULL DEFAULT 0,
    bytes      INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT    NOT NULL
)`
	if _, err := h.db.ExecContext(ctx, createPartial); err != nil {
		return errors.Wrap(err, "create download_partial")
	}

	const createPartialIndex = `
CREATE INDEX IF NOT EXISTS idx_partial_updated_at ON download_partial (updated_at DESC)`
	if _, err := h.db.ExecContext(ctx, createPartialIndex); err != nil {
		return errors.Wrap(err, "create partial index")
	}

	// v3：断点记录带上所属任务 ID。重启后按任务还原任务卡，
	// 同一个会话里分别下载的文件不会再被合并成一张卡。
	if err := h.ensureColumn(ctx, "download_partial", "task_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return errors.Wrap(err, "add download_partial.task_id")
	}

	// v4：本地索引（片库）。把消息的定位与识别信息落库，
	// 浏览 / 搜索 / 筛选 / 去重都不再依赖实时 RPC。
	const createMsgIndex = `
CREATE TABLE IF NOT EXISTS msg_index (
    chat_id       INTEGER NOT NULL,
    message_id    INTEGER NOT NULL,
    date          INTEGER NOT NULL DEFAULT 0,
    kind          TEXT    NOT NULL DEFAULT '',
    document_id   INTEGER NOT NULL DEFAULT 0,
    size          INTEGER NOT NULL DEFAULT 0,
    mime          TEXT    NOT NULL DEFAULT '',
    name          TEXT    NOT NULL DEFAULT '',
    caption       TEXT    NOT NULL DEFAULT '',
    grouped_id    INTEGER NOT NULL DEFAULT 0,
    duration      INTEGER NOT NULL DEFAULT 0,
    width         INTEGER NOT NULL DEFAULT 0,
    height        INTEGER NOT NULL DEFAULT 0,
    fwd_chat_id   INTEGER NOT NULL DEFAULT 0,
    fwd_name      TEXT    NOT NULL DEFAULT '',
    fwd_msg_id    INTEGER NOT NULL DEFAULT 0,
    indexed_at    TEXT    NOT NULL,
    PRIMARY KEY (chat_id, message_id)
)`
	if _, err := h.db.ExecContext(ctx, createMsgIndex); err != nil {
		return errors.Wrap(err, "create msg_index")
	}

	const createChatIndex = `
CREATE TABLE IF NOT EXISTS chat_index (
    chat_id        INTEGER PRIMARY KEY,
    title          TEXT    NOT NULL DEFAULT '',
    kind           TEXT    NOT NULL DEFAULT '',
    messages       INTEGER NOT NULL DEFAULT 0,
    bytes          INTEGER NOT NULL DEFAULT 0,
    max_message_id INTEGER NOT NULL DEFAULT 0,
    min_message_id INTEGER NOT NULL DEFAULT 0,
    synced_at      TEXT    NOT NULL
)`
	if _, err := h.db.ExecContext(ctx, createChatIndex); err != nil {
		return errors.Wrap(err, "create chat_index")
	}

	// 索引：按会话倒序翻页、按类型筛、按大小筛、按文档 ID 找重复份。
	for name, ddl := range map[string]string{
		"idx_msg_index_chat_date": `CREATE INDEX IF NOT EXISTS idx_msg_index_chat_date ON msg_index (chat_id, date DESC)`,
		"idx_msg_index_kind":      `CREATE INDEX IF NOT EXISTS idx_msg_index_kind ON msg_index (chat_id, kind)`,
		"idx_msg_index_size":      `CREATE INDEX IF NOT EXISTS idx_msg_index_size ON msg_index (chat_id, size DESC)`,
		"idx_msg_index_doc":       `CREATE INDEX IF NOT EXISTS idx_msg_index_doc ON msg_index (document_id)`,
	} {
		if _, err := h.db.ExecContext(ctx, ddl); err != nil {
			return errors.Wrap(err, "create index "+name)
		}
	}

	// v5：下载历史带上内容标识（document_id）。
	// 同一个 Telegram 文件在任何会话、任何转发链里都保持同一个 document_id，
	// 所以它能把「本地已有的那份文件」和「马上要下的这份」对上——这是秒传的键。
	if err := h.ensureColumn(ctx, "download_history", "doc_id", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return errors.Wrap(err, "add download_history.doc_id")
	}

	// 老历史没有 doc_id。片库里已经有 (会话, 消息) → document_id 的映射，
	// 直接回填：先前的下载不用重下一遍，下一次遇到同一个文件就能命中。
	if _, err := h.db.ExecContext(ctx, `
UPDATE download_history
SET doc_id = (
    SELECT i.document_id FROM msg_index i
    WHERE i.chat_id = download_history.chat_id
      AND i.message_id = download_history.message_id
      AND i.document_id > 0
)
WHERE doc_id = 0
  AND EXISTS (
    SELECT 1 FROM msg_index i
    WHERE i.chat_id = download_history.chat_id
      AND i.message_id = download_history.message_id
      AND i.document_id > 0
)`); err != nil {
		return errors.Wrap(err, "backfill download_history.doc_id")
	}

	const createDocIndex = `
CREATE INDEX IF NOT EXISTS idx_history_doc ON download_history (doc_id, status, size)`
	if _, err := h.db.ExecContext(ctx, createDocIndex); err != nil {
		return errors.Wrap(err, "create history doc index")
	}

	// v6：规则触发引擎。规则表存条件与动作，命中表存「这条消息被哪条规则处理过」，
	// 后者同时充当幂等键：同一条消息不会被同一条规则重复处理。
	const createRules = `
CREATE TABLE IF NOT EXISTS rules (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    name         TEXT    NOT NULL DEFAULT '',
    enabled      INTEGER NOT NULL DEFAULT 1,
    chat_id      INTEGER NOT NULL DEFAULT 0,
    chat_name    TEXT    NOT NULL DEFAULT '',
    keyword      TEXT    NOT NULL DEFAULT '',
    kinds        TEXT    NOT NULL DEFAULT '',
    min_size     INTEGER NOT NULL DEFAULT 0,
    max_size     INTEGER NOT NULL DEFAULT 0,
    action       TEXT    NOT NULL DEFAULT 'download',
    target_dir   TEXT    NOT NULL DEFAULT '',
    last_seen_id INTEGER NOT NULL DEFAULT 0,
    last_run     INTEGER NOT NULL DEFAULT 0,
    hits         INTEGER NOT NULL DEFAULT 0,
    created_at   INTEGER NOT NULL DEFAULT 0
)`
	if _, err := h.db.ExecContext(ctx, createRules); err != nil {
		return errors.Wrap(err, "create rules")
	}

	const createRuleHits = `
CREATE TABLE IF NOT EXISTS rule_hits (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    rule_id    INTEGER NOT NULL,
    chat_id    INTEGER NOT NULL,
    chat_name  TEXT    NOT NULL DEFAULT '',
    message_id INTEGER NOT NULL,
    file_name  TEXT    NOT NULL DEFAULT '',
    size       INTEGER NOT NULL DEFAULT 0,
    action     TEXT    NOT NULL DEFAULT '',
    status     TEXT    NOT NULL DEFAULT 'ok',
    detail     TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT 0,
    UNIQUE (rule_id, chat_id, message_id)
)`
	if _, err := h.db.ExecContext(ctx, createRuleHits); err != nil {
		return errors.Wrap(err, "create rule_hits")
	}

	const createRuleHitIndex = `
CREATE INDEX IF NOT EXISTS idx_rule_hits_rule ON rule_hits (rule_id, id DESC)`
	if _, err := h.db.ExecContext(ctx, createRuleHitIndex); err != nil {
		return errors.Wrap(err, "create rule_hits index")
	}

	// v7：本地文件核对。历史里记着「下完了」，但用户可能把文件挪走 / 删了 / 改名了。
	// 用一列标记「这条路径上的文件已经不在了」，秒传和「已下载」徽标都不再认它。
	if err := h.ensureColumn(ctx, "download_history", "file_missing", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return errors.Wrap(err, "add download_history.file_missing")
	}

	// v8：治理巡检记录。每次体检（手动或定时）落一条，用来做「这次比上次多出什么」的比较，
	// 也顺便给治理页留一份巡检历史。
	const createGovRuns = `
CREATE TABLE IF NOT EXISTS governance_runs (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    at               INTEGER NOT NULL,
    manual           INTEGER NOT NULL DEFAULT 0,
    index_entries    INTEGER NOT NULL DEFAULT 0,
    downloaded_files INTEGER NOT NULL DEFAULT 0,
    downloaded_bytes INTEGER NOT NULL DEFAULT 0,
    missing_files    INTEGER NOT NULL DEFAULT 0,
    dup_groups       INTEGER NOT NULL DEFAULT 0,
    reclaimable_bytes INTEGER NOT NULL DEFAULT 0,
    orphans          INTEGER NOT NULL DEFAULT 0,
    orphan_bytes     INTEGER NOT NULL DEFAULT 0,
    scanned          INTEGER NOT NULL DEFAULT 0,
    dir              TEXT    NOT NULL DEFAULT ''
)`
	if _, err := h.db.ExecContext(ctx, createGovRuns); err != nil {
		return errors.Wrap(err, "create governance_runs")
	}
	const createGovRunsIndex = `
CREATE INDEX IF NOT EXISTS idx_governance_runs_at ON governance_runs (at DESC)`
	if _, err := h.db.ExecContext(ctx, createGovRunsIndex); err != nil {
		return errors.Wrap(err, "create governance_runs index")
	}

	// 记录迁移版本（幂等：主键冲突即视为已执行）。
	for _, version := range []int{1, 2, 3, 4, 5, 6, 7, 8} {
		if _, err := h.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
			version, time.Now().UTC().Format(time.RFC3339),
		); err != nil {
			return errors.Wrap(err, "record migration version")
		}
	}

	return nil
}

// ensureColumn 给已有表补一列（SQLite 的 ALTER TABLE ADD COLUMN 不能重复执行，
// 所以先查 PRAGMA table_info 判断）。用于老库平滑升级，不需要用户删数据目录。
func (h *History) ensureColumn(ctx context.Context, table, column, decl string) error {
	rows, err := h.db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var (
			cid       int
			name      string
			ctype     string
			notNull   int
			dfltValue any
			pk        int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dfltValue, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		if name == column {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if found {
		return nil
	}
	_, err = h.db.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+column+` `+decl)
	return err
}

// Append 写入一条下载历史。
func (h *History) Append(ctx context.Context, rec HistoryRecord) (int64, error) {
	if rec.Status == "" {
		rec.Status = StatusCompleted
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now()
	}

	res, err := h.db.ExecContext(ctx, `
INSERT INTO download_history
    (chat_id, chat_name, message_id, doc_id, file_name, saved_as, path, size, status, error, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ChatID, rec.ChatName, rec.MessageID, rec.DocID, rec.FileName, rec.SavedAs,
		rec.Path, rec.Size, rec.Status, rec.Error,
		rec.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return 0, errors.Wrap(err, "insert history")
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, errors.Wrap(err, "last insert id")
	}
	return id, nil
}

// HistoryQuery 是历史记录查询条件。
type HistoryQuery struct {
	// Limit 返回条数上限，<=0 时使用默认值。
	Limit int
	// Offset 跳过条数。
	Offset int
	// Status 按状态过滤，空表示不过滤。
	Status string
	// Keyword 关键词，对文件名 / 落盘名 / 会话名做模糊匹配，空表示不过滤。
	Keyword string
	// NoLimit 为 true 时不做单次查询条数上限裁剪，用于导出一类的全量读取。
	NoLimit bool
}

// where 把过滤条件拼成 WHERE 子句与参数。
//
// List 与 Count 必须用同一套条件，否则「加载更多」会在翻到末尾时提前停住。
func (q HistoryQuery) where() (string, []any) {
	conds := make([]string, 0, 2)
	args := make([]any, 0, 2)

	if q.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, q.Status)
	}
	if kw := strings.TrimSpace(q.Keyword); kw != "" {
		// LIKE 的通配符要转义，否则用户搜 "%" 会命中全部记录。
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(kw)
		pattern := "%" + escaped + "%"
		conds = append(conds,
			`(file_name LIKE ? ESCAPE '\' OR saved_as LIKE ? ESCAPE '\' OR chat_name LIKE ? ESCAPE '\')`)
		args = append(args, pattern, pattern, pattern)
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// List 按时间倒序返回历史记录。
func (h *History) List(ctx context.Context, q HistoryQuery) ([]HistoryRecord, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	if !q.NoLimit && limit > 1000 {
		limit = 1000
	}
	if q.Offset < 0 {
		q.Offset = 0
	}

	where, filterArgs := q.where()
	query := `
SELECT id, chat_id, chat_name, message_id, doc_id, file_name, saved_as, path, size, status, error, created_at, file_missing
FROM download_history` + where + ` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`
	args := append(filterArgs, limit, q.Offset)

	rows, err := h.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, errors.Wrap(err, "query history")
	}
	defer rows.Close()

	recs := make([]HistoryRecord, 0, limit)
	for rows.Next() {
		var (
			rec        HistoryRecord
			createdAt  string
			fileMissing int
		)
		if err = rows.Scan(&rec.ID, &rec.ChatID, &rec.ChatName, &rec.MessageID, &rec.DocID,
			&rec.FileName, &rec.SavedAs, &rec.Path, &rec.Size,
			&rec.Status, &rec.Error, &createdAt, &fileMissing); err != nil {
			return nil, errors.Wrap(err, "scan history")
		}
		rec.FileMissing = fileMissing != 0
		if rec.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
			return nil, errors.Wrap(err, "parse created_at")
		}
		recs = append(recs, rec)
	}
	if err = rows.Err(); err != nil {
		return nil, errors.Wrap(err, "iterate history")
	}
	return recs, nil
}

// PathsByDoc 返回「同一个文档 ID + 同一个大小」且已成功下载过的本地路径。
//
// 秒传的查找入口：document_id 在 Telegram 里是内容标识，转发多少次都不变，
// 所以命中的就是同一份字节。只返回记录，文件是否还在磁盘上由调用方核实。
func (h *History) PathsByDoc(ctx context.Context, docID int64, size int64, limit int) ([]string, error) {
	if docID <= 0 {
		return nil, nil
	}
	if limit <= 0 || limit > 32 {
		limit = 8
	}
	rows, err := h.db.QueryContext(ctx, `
SELECT path FROM download_history
WHERE doc_id = ? AND size = ? AND status = ? AND path <> '' AND file_missing = 0
ORDER BY created_at DESC, id DESC LIMIT ?`,
		docID, size, StatusCompleted, limit)
	if err != nil {
		return nil, errors.Wrap(err, "query history by doc")
	}
	defer rows.Close()

	out := make([]string, 0, limit)
	for rows.Next() {
		var p string
		if err = rows.Scan(&p); err != nil {
			return nil, errors.Wrap(err, "scan history path")
		}
		out = append(out, p)
	}
	if err = rows.Err(); err != nil {
		return nil, errors.Wrap(err, "iterate history path")
	}
	return out, nil
}

// VerifyResult 是一次本地文件核对的结果。
type VerifyResult struct {
	// Checked 这次真正去磁盘上看过的条数。
	Checked int64 `json:"checked"`
	// Missing 这次新发现「文件不在了」的条数。
	Missing int64 `json:"missing"`
	// Restored 之前标成丢失、这次又找到了的条数（用户把文件搬回来了）。
	Restored int64 `json:"restored"`
}

// VerifyLocalFiles 核对「历史里说下完了」的文件是否还在磁盘上。
//
// 只统计 completed 且路径非空的记录；发现不存在就把 file_missing 置 1，
// 秒传查询与片库「已下载」徽标都会跳过它。反过来，之前标丢失、现在又存在的
// （用户把文件搬回来了）会把标记清掉。
// limit 控制单次核对条数，避免几万条历史一次 stat 卡住界面。
func (h *History) VerifyLocalFiles(ctx context.Context, limit int) (VerifyResult, error) {
	if limit <= 0 || limit > 20000 {
		limit = 5000
	}
	var out VerifyResult

	type row struct {
		id   int64
		path string
	}
	load := func(missingFlag int, n int) ([]row, error) {
		rows, err := h.db.QueryContext(ctx, `
SELECT id, path FROM download_history
WHERE status = ? AND path <> '' AND file_missing = ?
ORDER BY created_at DESC, id DESC LIMIT ?`, StatusCompleted, missingFlag, n)
		if err != nil {
			return nil, errors.Wrap(err, "query history for verify")
		}
		defer rows.Close()
		list := make([]row, 0, 64)
		for rows.Next() {
			var r row
			if err = rows.Scan(&r.id, &r.path); err != nil {
				return nil, errors.Wrap(err, "scan verify row")
			}
			list = append(list, r)
		}
		return list, rows.Err()
	}

	mark := func(id int64, missing bool) error {
		flag := 0
		if missing {
			flag = 1
		}
		if _, err := h.db.ExecContext(ctx,
			`UPDATE download_history SET file_missing = ? WHERE id = ?`, flag, id); err != nil {
			return errors.Wrap(err, "update file_missing")
		}
		return nil
	}

	seen := make(map[int64]bool, 64)
	present, err := load(0, limit)
	if err != nil {
		return out, err
	}
	for _, r := range present {
		if !seen[r.id] {
			seen[r.id] = true
			out.Checked++
		}
		if _, statErr := os.Stat(r.path); statErr != nil && os.IsNotExist(statErr) {
			if err := mark(r.id, true); err != nil {
				return out, err
			}
			out.Missing++
		}
	}

	// 之前标丢失的再看一眼，文件被搬回来就恢复。
	gone, err := load(1, limit)
	if err != nil {
		return out, err
	}
	for _, r := range gone {
		if !seen[r.id] {
			seen[r.id] = true
			out.Checked++
		}
		if info, statErr := os.Stat(r.path); statErr == nil && !info.IsDir() {
			if err := mark(r.id, false); err != nil {
				return out, err
			}
			out.Restored++
		}
	}
	return out, nil
}

// Count 返回历史记录总数。
func (h *History) Count(ctx context.Context) (int64, error) {
	var n int64
	if err := h.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM download_history`).Scan(&n); err != nil {
		return 0, errors.Wrap(err, "count history")
	}
	return n, nil
}

// CountQuery 返回符合过滤条件的记录总数。
func (h *History) CountQuery(ctx context.Context, q HistoryQuery) (int64, error) {
	where, args := q.where()
	var n int64
	if err := h.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM download_history`+where, args...).Scan(&n); err != nil {
		return 0, errors.Wrap(err, "count history")
	}
	return n, nil
}

// Delete 按 ID 删除一条历史。
func (h *History) Delete(ctx context.Context, id int64) error {
	if _, err := h.db.ExecContext(ctx, `DELETE FROM download_history WHERE id = ?`, id); err != nil {
		return errors.Wrap(err, "delete history")
	}
	return nil
}

// Clear 清空全部历史。
func (h *History) Clear(ctx context.Context) error {
	if _, err := h.db.ExecContext(ctx, `DELETE FROM download_history`); err != nil {
		return errors.Wrap(err, "clear history")
	}
	return nil
}

// Close 关闭数据库。
func (h *History) Close() error {
	if h.db == nil {
		return nil
	}
	return h.db.Close()
}
