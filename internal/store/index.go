package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/go-faster/errors"
)

// MsgEntry 是本地索引里的一条媒体消息。
//
// 索引只存「定位与识别」需要的元数据，不存二进制，也不依赖 Telegram 在线：
// 关掉客户端重开、断网，照样能按关键词 / 类型 / 大小筛。
type MsgEntry struct {
	// ChatID 所属会话 ID。
	ChatID int64 `json:"chatId"`
	// MessageID 源消息 ID。
	MessageID int `json:"messageId"`
	// Date 消息时间戳（秒）。
	Date int64 `json:"date"`
	// Kind 媒体种类：photo / video / audio / file。
	Kind string `json:"kind"`
	// DocumentID Telegram 文档 ID（照片为 Photo ID）。转发后不变，是文件级去重的键。
	DocumentID int64 `json:"documentId"`
	// Size 字节数。
	Size int64 `json:"size"`
	// Mime MIME 类型。
	Mime string `json:"mime"`
	// Name 展示 / 落盘用的文件名（与下载时同名）。
	Name string `json:"name"`
	// Caption 消息文案。
	Caption string `json:"caption"`
	// GroupedID 相册分组 ID，0 表示不是相册。
	GroupedID int64 `json:"groupedId"`
	// Duration 音视频时长（秒）。
	Duration int `json:"duration"`
	// Width / Height 像素尺寸。
	Width  int `json:"width"`
	Height int `json:"height"`
	// ForwardChatID / ForwardName / ForwardMsgID 转发来源（原贴）。
	ForwardChatID int64  `json:"forwardChatId"`
	ForwardName   string `json:"forwardName"`
	ForwardMsgID  int    `json:"forwardMsgId"`
	// IndexedAt 本条索引写入时间。
	IndexedAt time.Time `json:"indexedAt"`
	// ChatTitle 会话显示名（查询时从 chat_index 关联出来，不落 msg_index）。
	ChatTitle string `json:"chatTitle"`
	// DupCount 同一个 document_id 在索引里出现的次数（含本条）。
	// 0 或 1 表示只此一份；>1 表示同一份文件在多处出现（转发 / 多会话搬运）。
	DupCount int `json:"dupCount"`
	// Downloaded 本地是否已经有这份文件（下载历史里有过同一 document_id 的成功记录）。
	Downloaded bool `json:"downloaded"`
	// SavedPath 本地那份文件的路径（未下载时为空）。
	SavedPath string `json:"savedPath"`
}

// IndexChat 是一个已索引会话的汇总。
type IndexChat struct {
	// ChatID 会话 ID。
	ChatID int64 `json:"chatId"`
	// Title 会话显示名。
	Title string `json:"title"`
	// Kind 会话类型：channel / group / user / bot。
	Kind string `json:"kind"`
	// Messages 已索引消息条数。
	Messages int64 `json:"messages"`
	// Bytes 已索引媒体总字节数。
	Bytes int64 `json:"bytes"`
	// MaxMessageID / MinMessageID 已索引的消息 ID 区间，同步游标就是这两个值。
	MaxMessageID int `json:"maxMessageId"`
	MinMessageID int `json:"minMessageId"`
	// SyncedAt 最近一次同步时间。
	SyncedAt time.Time `json:"syncedAt"`
}

// MsgQuery 是本地索引的查询条件。
type MsgQuery struct {
	// ChatID 限定会话；0 表示跨全部已索引会话。
	ChatID int64 `json:"chatId"`
	// Keyword 在文件名与文案里模糊匹配。
	Keyword string `json:"keyword"`
	// Kinds 限定种类；空表示全部。
	Kinds []string `json:"kinds"`
	// MinSize / MaxSize 字节数区间（0 表示不限）。
	MinSize int64 `json:"minSize"`
	MaxSize int64 `json:"maxSize"`
	// Since / Until 时间区间（Unix 秒，0 表示不限）。
	Since int64 `json:"since"`
	Until int64 `json:"until"`
	// Order 排序：new（默认）/ old / big / small。
	Order string `json:"order"`
	// OnlyDup 只看「同一份文件出现多次」的条目。
	OnlyDup bool `json:"onlyDup"`
	// Limit / Offset 分页。
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

// Index 是本地索引仓储（与下载历史同一个 SQLite 库）。
type Index struct {
	db *sql.DB
}

// Index 返回索引仓储，复用历史库的连接与迁移。
func (h *History) Index() *Index {
	return &Index{db: h.db}
}

// upsertMsgSQL 写一条索引。
//
// 用 ON CONFLICT 做 upsert：同一个 (chat_id, message_id) 重复同步只更新元数据，
// 不会新增行——增量同步可以反复跑，行数只会随新消息增长。
const upsertMsgSQL = `
INSERT INTO msg_index
    (chat_id, message_id, date, kind, document_id, size, mime, name, caption,
     grouped_id, duration, width, height, fwd_chat_id, fwd_name, fwd_msg_id, indexed_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(chat_id, message_id) DO UPDATE SET
    date          = excluded.date,
    kind          = excluded.kind,
    document_id   = excluded.document_id,
    size          = excluded.size,
    mime          = excluded.mime,
    name          = excluded.name,
    caption       = excluded.caption,
    grouped_id    = excluded.grouped_id,
    duration      = excluded.duration,
    width         = excluded.width,
    height        = excluded.height,
    fwd_chat_id   = excluded.fwd_chat_id,
    fwd_name      = excluded.fwd_name,
    fwd_msg_id    = excluded.fwd_msg_id,
    indexed_at    = excluded.indexed_at`

// Upsert 批量写入索引，并把会话汇总刷新到 chat_index。
//
// 返回本次写入条数、其中新增条数（重复同步时为 0）。
func (ix *Index) Upsert(ctx context.Context, chatID int64, title string, chatKind string, entries []MsgEntry) (written int, added int, err error) {
	if chatID == 0 {
		return 0, 0, errors.New("chat id 不能为空")
	}
	if len(entries) == 0 {
		return 0, 0, nil
	}

	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, errors.Wrap(err, "begin index tx")
	}
	defer func() { _ = tx.Rollback() }()

	var before int64
	if err = tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM msg_index WHERE chat_id = ?`, chatID).Scan(&before); err != nil {
		return 0, 0, errors.Wrap(err, "count index rows")
	}

	stmt, err := tx.PrepareContext(ctx, upsertMsgSQL)
	if err != nil {
		return 0, 0, errors.Wrap(err, "prepare upsert")
	}
	defer stmt.Close()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, e := range entries {
		if e.MessageID <= 0 {
			continue
		}
		indexedAt := now
		if !e.IndexedAt.IsZero() {
			indexedAt = e.IndexedAt.UTC().Format(time.RFC3339Nano)
		}
		if _, err = stmt.ExecContext(ctx,
			chatID, e.MessageID, e.Date, e.Kind, e.DocumentID, e.Size, e.Mime,
			e.Name, e.Caption, e.GroupedID, e.Duration, e.Width, e.Height,
			e.ForwardChatID, e.ForwardName, e.ForwardMsgID, indexedAt,
		); err != nil {
			return written, 0, errors.Wrap(err, "upsert msg index")
		}
		written++
	}

	var after int64
	if err = tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM msg_index WHERE chat_id = ?`, chatID).Scan(&after); err != nil {
		return written, 0, errors.Wrap(err, "count index rows")
	}

	// 会话汇总从明细重算：增量同步、删会话、补历史都走同一条路径，
	// 不会出现「计数和明细对不上」。
	const upsertChat = `
INSERT INTO chat_index (chat_id, title, kind, messages, bytes, max_message_id, min_message_id, synced_at)
SELECT ?, ?, ?, COUNT(*), COALESCE(SUM(size), 0),
       COALESCE(MAX(message_id), 0), COALESCE(MIN(message_id), 0), ?
FROM msg_index WHERE chat_id = ?
ON CONFLICT(chat_id) DO UPDATE SET
    title          = excluded.title,
    kind           = excluded.kind,
    messages       = excluded.messages,
    bytes          = excluded.bytes,
    max_message_id = excluded.max_message_id,
    min_message_id = excluded.min_message_id,
    synced_at      = excluded.synced_at`
	if _, err = tx.ExecContext(ctx, upsertChat, chatID, title, chatKind, now, chatID); err != nil {
		return written, 0, errors.Wrap(err, "upsert chat index")
	}

	if err = tx.Commit(); err != nil {
		return written, 0, errors.Wrap(err, "commit index tx")
	}
	return written, int(after - before), nil
}

// TouchChat 只刷新会话汇总时间（本次没扫到新东西时也要记一笔同步）。
func (ix *Index) TouchChat(ctx context.Context, chatID int64, title string, chatKind string) error {
	if chatID == 0 {
		return errors.New("chat id 不能为空")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	const upsertChat = `
INSERT INTO chat_index (chat_id, title, kind, messages, bytes, max_message_id, min_message_id, synced_at)
VALUES (?, ?, ?, 0, 0, 0, 0, ?)
ON CONFLICT(chat_id) DO UPDATE SET
    title     = excluded.title,
    kind      = excluded.kind,
    synced_at = excluded.synced_at`
	if _, err := ix.db.ExecContext(ctx, upsertChat, chatID, title, chatKind, now); err != nil {
		return errors.Wrap(err, "touch chat index")
	}
	return nil
}

// ChatStat 返回单个会话的索引汇总；不存在时 ok 为 false。
func (ix *Index) ChatStat(ctx context.Context, chatID int64) (IndexChat, bool, error) {
	const q = `
SELECT chat_id, title, kind, messages, bytes, max_message_id, min_message_id, synced_at
FROM chat_index WHERE chat_id = ?`
	var (
		c        IndexChat
		syncedAt string
	)
	err := ix.db.QueryRowContext(ctx, q, chatID).Scan(&c.ChatID, &c.Title, &c.Kind,
		&c.Messages, &c.Bytes, &c.MaxMessageID, &c.MinMessageID, &syncedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return IndexChat{}, false, nil
	}
	if err != nil {
		return IndexChat{}, false, errors.Wrap(err, "query chat index")
	}
	c.SyncedAt = parseTimeOrZero(syncedAt)
	return c, true, nil
}

// Chats 返回全部已索引会话，最近同步的在前。
func (ix *Index) Chats(ctx context.Context) ([]IndexChat, error) {
	const q = `
SELECT chat_id, title, kind, messages, bytes, max_message_id, min_message_id, synced_at
FROM chat_index ORDER BY synced_at DESC, chat_id ASC`
	rows, err := ix.db.QueryContext(ctx, q)
	if err != nil {
		return nil, errors.Wrap(err, "query chat index")
	}
	defer rows.Close()

	out := make([]IndexChat, 0, 16)
	for rows.Next() {
		var (
			c        IndexChat
			syncedAt string
		)
		if err = rows.Scan(&c.ChatID, &c.Title, &c.Kind, &c.Messages, &c.Bytes,
			&c.MaxMessageID, &c.MinMessageID, &syncedAt); err != nil {
			return nil, errors.Wrap(err, "scan chat index")
		}
		c.SyncedAt = parseTimeOrZero(syncedAt)
		out = append(out, c)
	}
	if err = rows.Err(); err != nil {
		return nil, errors.Wrap(err, "iterate chat index")
	}
	return out, nil
}

// where 拼查询条件，Search 与 Count 共用。
func (q MsgQuery) where() (string, []any) {
	conds := make([]string, 0, 6)
	args := make([]any, 0, 8)

	if q.ChatID != 0 {
		conds = append(conds, "m.chat_id = ?")
		args = append(args, q.ChatID)
	}
	if len(q.Kinds) > 0 {
		placeholders := make([]string, 0, len(q.Kinds))
		for _, k := range q.Kinds {
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			placeholders = append(placeholders, "?")
			args = append(args, k)
		}
		if len(placeholders) > 0 {
			conds = append(conds, "m.kind IN ("+strings.Join(placeholders, ",")+")")
		}
	}
	if q.MinSize > 0 {
		conds = append(conds, "m.size >= ?")
		args = append(args, q.MinSize)
	}
	if q.MaxSize > 0 {
		conds = append(conds, "m.size <= ?")
		args = append(args, q.MaxSize)
	}
	if q.Since > 0 {
		conds = append(conds, "m.date >= ?")
		args = append(args, q.Since)
	}
	if q.Until > 0 {
		conds = append(conds, "m.date <= ?")
		args = append(args, q.Until)
	}
	if kw := strings.TrimSpace(q.Keyword); kw != "" {
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(kw)
		pattern := "%" + escaped + "%"
		conds = append(conds, `(m.name LIKE ? ESCAPE '\' OR m.caption LIKE ? ESCAPE '\')`)
		args = append(args, pattern, pattern)
	}
	if q.OnlyDup {
		// 同一份文件（document_id 相同）在索引里出现不止一次才算重复。
		conds = append(conds, `(m.document_id > 0 AND (SELECT COUNT(*) FROM msg_index d
            WHERE d.document_id = m.document_id) > 1)`)
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// orderBy 把排序名翻成 SQL。
func (q MsgQuery) orderBy() string {
	switch strings.ToLower(strings.TrimSpace(q.Order)) {
	case "old":
		return " ORDER BY m.date ASC, m.message_id ASC"
	case "big":
		return " ORDER BY m.size DESC, m.date DESC"
	case "small":
		return " ORDER BY m.size ASC, m.date DESC"
	default:
		return " ORDER BY m.date DESC, m.message_id DESC"
	}
}

// Search 按条件查询索引。
func (ix *Index) Search(ctx context.Context, q MsgQuery) ([]MsgEntry, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	if q.Offset < 0 {
		q.Offset = 0
	}

	where, args := q.where()
	query := `
SELECT m.chat_id, m.message_id, m.date, m.kind, m.document_id, m.size, m.mime,
       m.name, m.caption, m.grouped_id, m.duration, m.width, m.height,
       m.fwd_chat_id, m.fwd_name, m.fwd_msg_id, m.indexed_at,
       COALESCE(c.title, ''),
       CASE WHEN m.document_id > 0 THEN
            (SELECT COUNT(*) FROM msg_index d WHERE d.document_id = m.document_id)
       ELSE 0 END,
       COALESCE((SELECT h.path FROM download_history h
                 WHERE h.doc_id = m.document_id AND h.status = 'completed' AND h.path <> ''
                   AND h.file_missing = 0
                 ORDER BY h.created_at DESC, h.id DESC LIMIT 1), '')
FROM msg_index m
LEFT JOIN chat_index c ON c.chat_id = m.chat_id` + where + q.orderBy() + ` LIMIT ? OFFSET ?`
	args = append(args, limit, q.Offset)

	rows, err := ix.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, errors.Wrap(err, "query msg index")
	}
	defer rows.Close()

	out := make([]MsgEntry, 0, limit)
	for rows.Next() {
		var (
			e         MsgEntry
			indexedAt string
		)
		if err = rows.Scan(&e.ChatID, &e.MessageID, &e.Date, &e.Kind, &e.DocumentID,
			&e.Size, &e.Mime, &e.Name, &e.Caption, &e.GroupedID, &e.Duration,
			&e.Width, &e.Height, &e.ForwardChatID, &e.ForwardName, &e.ForwardMsgID,
			&indexedAt, &e.ChatTitle, &e.DupCount, &e.SavedPath); err != nil {
			return nil, errors.Wrap(err, "scan msg index")
		}
		e.IndexedAt = parseTimeOrZero(indexedAt)
		e.Downloaded = e.SavedPath != ""
		out = append(out, e)
	}
	if err = rows.Err(); err != nil {
		return nil, errors.Wrap(err, "iterate msg index")
	}
	return out, nil
}

// CountQuery 返回符合条件的总条数。
func (ix *Index) CountQuery(ctx context.Context, q MsgQuery) (int64, error) {
	where, args := q.where()
	var n int64
	if err := ix.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM msg_index m`+where, args...).Scan(&n); err != nil {
		return 0, errors.Wrap(err, "count msg index")
	}
	return n, nil
}

// KindCounts 返回某个会话（chatID 为 0 时全部）各类型的条数，用于界面上的筛选项。
func (ix *Index) KindCounts(ctx context.Context, chatID int64) (map[string]int64, error) {
	query := `SELECT kind, COUNT(*) FROM msg_index`
	args := []any{}
	if chatID != 0 {
		query += ` WHERE chat_id = ?`
		args = append(args, chatID)
	}
	query += ` GROUP BY kind`

	rows, err := ix.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, errors.Wrap(err, "count kinds")
	}
	defer rows.Close()

	out := map[string]int64{}
	for rows.Next() {
		var (
			kind string
			n    int64
		)
		if err = rows.Scan(&kind, &n); err != nil {
			return nil, errors.Wrap(err, "scan kind count")
		}
		out[kind] = n
	}
	if err = rows.Err(); err != nil {
		return nil, errors.Wrap(err, "iterate kind count")
	}
	return out, nil
}

// ClearChat 删掉一个会话的索引（含汇总行）。
func (ix *Index) ClearChat(ctx context.Context, chatID int64) error {
	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.Wrap(err, "begin clear tx")
	}
	defer func() { _ = tx.Rollback() }()

	if _, err = tx.ExecContext(ctx, `DELETE FROM msg_index WHERE chat_id = ?`, chatID); err != nil {
		return errors.Wrap(err, "delete msg index")
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM chat_index WHERE chat_id = ?`, chatID); err != nil {
		return errors.Wrap(err, "delete chat index")
	}
	if err = tx.Commit(); err != nil {
		return errors.Wrap(err, "commit clear tx")
	}
	return nil
}

// parseTimeOrZero 解析库里的时间串，坏数据按零值处理，不让一条脏行把整页查询拖垮。
func parseTimeOrZero(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}
