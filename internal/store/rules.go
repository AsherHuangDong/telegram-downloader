package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// 规则动作。
const (
	// RuleActionDownload 命中就把文件下载到指定目录。
	RuleActionDownload = "download"
	// RuleActionNotify 命中只记一条命中日志，不下载。
	RuleActionNotify = "notify"
)

// 规则命中状态。
const (
	RuleHitOK      = "ok"
	RuleHitFailed  = "failed"
	RuleHitSkipped = "skipped"
)

// Rule 是一条自动追新规则。
//
// 语义：盯着 rule.ChatID 这个会话，只处理比 LastSeenID 新的媒体消息；
// 关键词 / 类型 / 大小都满足时执行动作（下载 / 只记录）。
type Rule struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Enabled   bool   `json:"enabled"`
	ChatID    int64  `json:"chatId"`
	ChatName  string `json:"chatName"`
	Keyword   string `json:"keyword"`
	Kinds     string `json:"kinds"`
	MinSize   int64  `json:"minSize"`
	MaxSize   int64  `json:"maxSize"`
	Action    string `json:"action"`
	TargetDir string `json:"targetDir"`
	LastSeenID int   `json:"lastSeenId"`
	LastRun    int64 `json:"lastRun"`
	Hits       int64 `json:"hits"`
	CreatedAt  int64 `json:"createdAt"`
}

// RuleHit 是一条规则命中记录，同一条消息对同一条规则只记一次。
type RuleHit struct {
	ID        int64  `json:"id"`
	RuleID    int64  `json:"ruleId"`
	RuleName  string `json:"ruleName"`
	ChatID    int64  `json:"chatId"`
	ChatName  string `json:"chatName"`
	MessageID int    `json:"messageId"`
	FileName  string `json:"fileName"`
	Size      int64  `json:"size"`
	Action    string `json:"action"`
	Status    string `json:"status"`
	Detail    string `json:"detail"`
	CreatedAt int64  `json:"createdAt"`
}

// ListRules 按创建顺序返回全部规则。
func (h *History) ListRules(ctx context.Context) ([]Rule, error) {
	rows, err := h.db.QueryContext(ctx, `
SELECT id, name, enabled, chat_id, chat_name, keyword, kinds, min_size, max_size,
       action, target_dir, last_seen_id, last_run, hits, created_at
FROM rules ORDER BY id`)
	if err != nil {
		return nil, errors.New("查询规则失败: " + err.Error())
	}
	defer rows.Close()

	out := make([]Rule, 0, 8)
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err = rows.Err(); err != nil {
		return nil, errors.New("读取规则失败: " + err.Error())
	}
	return out, nil
}

// GetRule 读取一条规则，第二个返回值表示是否存在。
func (h *History) GetRule(ctx context.Context, id int64) (Rule, bool, error) {
	row := h.db.QueryRowContext(ctx, `
SELECT id, name, enabled, chat_id, chat_name, keyword, kinds, min_size, max_size,
       action, target_dir, last_seen_id, last_run, hits, created_at
FROM rules WHERE id = ?`, id)
	r, err := scanRule(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Rule{}, false, nil
	}
	if err != nil {
		return Rule{}, false, err
	}
	return r, true, nil
}

// SaveRule 新建或更新一条规则，返回规则 ID。
func (h *History) SaveRule(ctx context.Context, r Rule) (int64, error) {
	now := time.Now().Unix()
	if r.Action == "" {
		r.Action = RuleActionDownload
	}
	if r.ID == 0 {
		res, err := h.db.ExecContext(ctx, `
INSERT INTO rules (name, enabled, chat_id, chat_name, keyword, kinds, min_size, max_size,
                   action, target_dir, last_seen_id, last_run, hits, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
			r.Name, boolInt(r.Enabled), r.ChatID, r.ChatName, r.Keyword, r.Kinds,
			r.MinSize, r.MaxSize, r.Action, r.TargetDir, r.LastSeenID, r.LastRun, now)
		if err != nil {
			return 0, errors.New("新建规则失败: " + err.Error())
		}
		return res.LastInsertId()
	}
	_, err := h.db.ExecContext(ctx, `
UPDATE rules SET name = ?, enabled = ?, chat_id = ?, chat_name = ?, keyword = ?, kinds = ?,
                 min_size = ?, max_size = ?, action = ?, target_dir = ?
WHERE id = ?`,
		r.Name, boolInt(r.Enabled), r.ChatID, r.ChatName, r.Keyword, r.Kinds,
		r.MinSize, r.MaxSize, r.Action, r.TargetDir, r.ID)
	if err != nil {
		return 0, errors.New("更新规则失败: " + err.Error())
	}
	return r.ID, nil
}

// DeleteRule 删除一条规则及其命中记录。
func (h *History) DeleteRule(ctx context.Context, id int64) error {
	if _, err := h.db.ExecContext(ctx, `DELETE FROM rule_hits WHERE rule_id = ?`, id); err != nil {
		return errors.New("删除规则命中记录失败: " + err.Error())
	}
	if _, err := h.db.ExecContext(ctx, `DELETE FROM rules WHERE id = ?`, id); err != nil {
		return errors.New("删除规则失败: " + err.Error())
	}
	return nil
}

// TouchRule 记录一次运行：更新水位、运行时间、累计命中数。
func (h *History) TouchRule(ctx context.Context, id int64, lastSeenID int, lastRun int64, addHits int64) error {
	_, err := h.db.ExecContext(ctx, `
UPDATE rules
SET last_seen_id = CASE WHEN last_seen_id > ? THEN last_seen_id ELSE ? END,
    last_run = ?,
    hits = hits + ?
WHERE id = ?`, lastSeenID, lastSeenID, lastRun, addHits, id)
	if err != nil {
		return errors.New("更新规则运行状态失败: " + err.Error())
	}
	return nil
}

// AddRuleHit 记一条命中；重复命中（同一规则同一消息）静默忽略，
// 第二个返回值表示这次是否真的新增了一条。
func (h *History) AddRuleHit(ctx context.Context, hit RuleHit) (bool, error) {
	if hit.Status == "" {
		hit.Status = RuleHitOK
	}
	if hit.CreatedAt == 0 {
		hit.CreatedAt = time.Now().Unix()
	}
	res, err := h.db.ExecContext(ctx, `
INSERT OR IGNORE INTO rule_hits
    (rule_id, chat_id, chat_name, message_id, file_name, size, action, status, detail, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		hit.RuleID, hit.ChatID, hit.ChatName, hit.MessageID, hit.FileName, hit.Size,
		hit.Action, hit.Status, hit.Detail, hit.CreatedAt)
	if err != nil {
		return false, errors.New("写规则命中记录失败: " + err.Error())
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, nil
	}
	return n > 0, nil
}

// ListRuleHits 返回命中记录，ruleID 为 0 时返回全部规则的（按时间倒序）。
func (h *History) ListRuleHits(ctx context.Context, ruleID int64, limit int) ([]RuleHit, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `
SELECT h.id, h.rule_id, COALESCE(r.name, ''), h.chat_id, h.chat_name, h.message_id,
       h.file_name, h.size, h.action, h.status, h.detail, h.created_at
FROM rule_hits h LEFT JOIN rules r ON r.id = h.rule_id`
	args := make([]any, 0, 2)
	if ruleID > 0 {
		query += ` WHERE h.rule_id = ?`
		args = append(args, ruleID)
	}
	query += ` ORDER BY h.id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := h.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, errors.New("查询规则命中失败: " + err.Error())
	}
	defer rows.Close()

	out := make([]RuleHit, 0, limit)
	for rows.Next() {
		var hit RuleHit
		if err = rows.Scan(&hit.ID, &hit.RuleID, &hit.RuleName, &hit.ChatID, &hit.ChatName,
			&hit.MessageID, &hit.FileName, &hit.Size, &hit.Action, &hit.Status,
			&hit.Detail, &hit.CreatedAt); err != nil {
			return nil, errors.New("读取规则命中失败: " + err.Error())
		}
		out = append(out, hit)
	}
	if err = rows.Err(); err != nil {
		return nil, errors.New("读取规则命中失败: " + err.Error())
	}
	return out, nil
}

// rowScanner 是 sql.Row 与 sql.Rows 的公共部分。
type rowScanner interface {
	Scan(dest ...any) error
}

func scanRule(s rowScanner) (Rule, error) {
	var r Rule
	var enabled int
	if err := s.Scan(&r.ID, &r.Name, &enabled, &r.ChatID, &r.ChatName, &r.Keyword, &r.Kinds,
		&r.MinSize, &r.MaxSize, &r.Action, &r.TargetDir, &r.LastSeenID, &r.LastRun,
		&r.Hits, &r.CreatedAt); err != nil {
		return Rule{}, err
	}
	r.Enabled = enabled != 0
	return r, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// SplitRuleKeywords 把关键词串拆成词表：逗号 / 顿号 / 空格都当分隔符。
//
// 规则里允许混着写：「短剧,修仙 合集」，用户不用记一种分隔符。
func SplitRuleKeywords(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		switch r {
		case ',', '，', '、', ';', '；', ' ', '\t', '\n':
			return true
		}
		return false
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}
