package searchindex

// 本文件是 v0.3.0 候选频道池的 CRUD（Phase C4）。
//
// C1 只在 schema.go 建了 candidate_channels 表，没有任何读写入口；采集要能「先登记候选、
// 探活后再转成正式来源」，这条链路必须在库层闭环，CLI 里绝不允许出现手写 INSERT/UPDATE
// （纪律：所有写库都走 Store）。
//
// 三个设计约束：
//  1. **不变式 4（单向晋升）**：只有 ConfirmCandidate 成功后才写 source_channels；
//     候选表本身不产资源、不产消息，也不参与采集。反过来，source_channels 里的行
//     不会因为候选被拒而被删。
//  2. **不写 access_hash**：候选上探到的 access_hash 只做诊断（schema 里 access_hash 列
//     标注过「只能诊断、不能当凭据」），ConfirmCandidate 刻意不把它带进 source_channels。
//     采集时永远靠 ref 现场 acquirePeer。
//  3. **拒绝借用既有枚举**：v2 已冻结，candidate_channels.access_status 的 CHECK 没有
//     'rejected'，所以「拒绝」落 AccessInvalid + probe_note 记原因；prune 清的就是这类行。
//
// 审计：confirm / reject / prune 都写 maintenance_log，actor=human（人工操作），
// actor_ref 由调用方传 OS 用户名。

import (
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 候选状态（candidate_channels.access_status 的 CHECK 值）。
const (
	CandStatusPending      = "pending"
	CandStatusResolved     = "resolved"
	CandStatusJoinRequired = "join_required"
	CandStatusUnresolvable = "unresolvable"
	CandStatusInvalid      = "invalid"
	CandStatusStaleHash    = "stale_hash"
)

// 候选 ref 种类（ref_kind 的 CHECK 值）。
const (
	CandRefKindUsername  = "username"
	CandRefKindPrivateID = "private_id"
	// CandRefKindInvite 只出现在「被拒」的输出里：邀请链接本期不收库，
	// 但要能明确告诉用户「你给的是邀请链接」而不是「用户名写错了」。
	CandRefKindInvite = "invite"
)

// Candidate 是候选频道池里的一行。
type Candidate struct {
	ID          string `json:"id"`
	Ref         string `json:"ref"`
	RefKind     string `json:"refKind"`
	Note        string `json:"note"`
	SubmittedBy string `json:"submittedBy"`
	ChatID      int64  `json:"chatId"`
	// AccessHash 是探活时拿到的诊断值，**不是凭据**，不出 JSON。
	AccessHash       int64  `json:"-"`
	AccessHashAt     string `json:"-"`
	AccessHashSource string `json:"-"`
	ChatKind         string `json:"chatKind"`
	AccessStatus     string `json:"accessStatus"`
	LastErrorKind    string `json:"lastErrorKind"`
	LastErrorAt      string `json:"lastErrorAt"`
	RetryCount       int    `json:"retryCount"`
	NextRetryAt      string `json:"nextRetryAt"`
	ProbeNote        string `json:"probeNote"`
	CreatedAt        string `json:"createdAt"`
	ProbedAt         string `json:"probedAt"`
	ConfirmedAt      string `json:"confirmedAt"`
}

// CandidateID 由 ref 派生稳定 id（同一 ref 重复登记不会产生第二行）。
func CandidateID(ref string) string {
	norm := strings.ToLower(strings.TrimSpace(ref))
	sum := sha1.Sum([]byte(norm))
	return "cand:" + hex.EncodeToString(sum[:8])
}

// InviteRefHint 是「邀请链接本期不支持」的统一提示（CLI 与 store 共用一份，避免两处漂移）。
const InviteRefHint = "邀请链接本期不支持：请先在 GUI 里加入该频道，再用 username 或带消息号的私有链接登记"

// IsInviteRef 识别邀请链接形态：t.me/+hash、t.me/joinchat/hash（对协议、www、大小写、尾斜杠都不敏感）。
//
// 刻意不在 searchindex 里 import internal/telegram：依赖方向是 telegram → searchindex，不能反。
func IsInviteRef(ref string) bool {
	s := strings.ToLower(strings.TrimSpace(ref))
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "www.")
	s = strings.TrimSuffix(s, "/")
	for _, prefix := range []string{
		"t.me/joinchat/", "t.me/+",
		"telegram.me/joinchat/", "telegram.me/+",
		"telegram.dog/joinchat/", "telegram.dog/+",
	} {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// AddCandidate 登记一个候选频道。
//
// 邀请链接（t.me/+hash、t.me/joinchat/hash）一律拒：本期没有自动加入流程，
// 收进来只会在采集时变成 join_required，等于把「链接形态不支持」伪装成「权限问题」。
// 返回 created=false 表示这个 ref 之前就在池里（本次只更新 note / ref_kind，不动探活结论），
// 这样 CLI 重复 add 是幂等的，不会把「已经探明 join_required」冲回 pending。
func (s *Store) AddCandidate(ctx context.Context, ref, refKind, note, submittedBy string) (Candidate, bool, error) {
	var out Candidate
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return out, false, fmt.Errorf("%w: 候选需要 ref", ErrInvalid)
	}
	if refKind != "" && refKind != CandRefKindUsername && refKind != CandRefKindPrivateID {
		return out, false, fmt.Errorf("%w: refKind=%q", ErrInvalid, refKind)
	}
	if IsInviteRef(ref) {
		// 邀请链接本期不支持（r3 决策 2）：这里挡死，保证不会落 candidate_channels。
		return out, false, fmt.Errorf("%w: %s", ErrInvalid, InviteRefHint)
	}
	if submittedBy == "" {
		submittedBy = "user"
	}
	id := CandidateID(ref)
	now := nowUTC()

	existed := true
	switch err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM candidate_channels WHERE ref = ?`, ref).Scan(new(int)); {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		existed = false
	default:
		return out, false, fmt.Errorf("searchindex: probe candidate: %w", err)
	}

	if _, err := s.db.ExecContext(ctx, `
INSERT INTO candidate_channels (id, ref, ref_kind, note, submitted_by, created_at)
VALUES (?,?,?,?,?,?)
ON CONFLICT(ref) DO UPDATE SET
    ref_kind = CASE WHEN excluded.ref_kind <> '' THEN excluded.ref_kind ELSE candidate_channels.ref_kind END,
    note = CASE WHEN excluded.note <> '' THEN excluded.note ELSE candidate_channels.note END`,
		id, ref, refKind, strings.TrimSpace(note), submittedBy, now,
	); err != nil {
		return out, false, fmt.Errorf("searchindex: add candidate: %w", err)
	}
	got, err := s.candidateByRef(ctx, ref)
	if err != nil {
		return out, false, err
	}
	return got, !existed, nil
}

// ListCandidates 列出候选池；status 为空表示全部。
func (s *Store) ListCandidates(ctx context.Context, status string, limit int) ([]Candidate, error) {
	if limit <= 0 {
		limit = 200
	}
	q := `SELECT id, ref, ref_kind, note, submitted_by, chat_id, access_hash, access_hash_at,
	             access_hash_source, chat_kind, access_status, last_error_kind, last_error_at,
	             retry_count, next_retry_at, probe_note, created_at, probed_at, confirmed_at
	        FROM candidate_channels`
	args := []any{}
	if st := strings.TrimSpace(status); st != "" {
		q += ` WHERE access_status = ?`
		args = append(args, st)
	}
	q += ` ORDER BY created_at DESC, ref ASC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("searchindex: list candidates: %w", err)
	}
	defer rows.Close()

	out := make([]Candidate, 0, 8)
	for rows.Next() {
		c, err := scanCandidate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("searchindex: list candidates: %w", err)
	}
	return out, nil
}

// ConfirmCandidate 把候选晋升成正式来源（不变式 4 的唯一入口）。
//
// 顺序刻意是「先写源、再收尾候选状态」：
//   - UpsertSource 是幂等的（同一 chat_id / 同一 (kind, ref) 就地更新，id 不变），
//     所以中途失败可以原样重跑，不会产生第二个源；
//   - 候选的 confirmed_at 与审计行放在同一个事务里，要么都有、要么都没有。
//
// 不写 access_hash：候选上的值是诊断用的，采集每次都会重新 acquirePeer。
func (s *Store) ConfirmCandidate(ctx context.Context, ref, actorRef string) (string, bool, error) {
	cand, err := s.candidateByRef(ctx, ref)
	if err != nil {
		return "", false, err
	}
	if cand.AccessStatus == CandStatusInvalid {
		return "", false, fmt.Errorf("%w: 候选 %q 已被判为 invalid（拒绝或频道不存在），不能晋升", ErrInvalid, ref)
	}
	if IsInviteRef(cand.Ref) {
		// 邀请链接不晋升；即便池里已有这样的行（老数据），confirm 也必须拒。
		return "", false, fmt.Errorf("%w: %s", ErrInvalid, InviteRefHint)
	}

	src := SourceChannel{
		Kind:         SourceSearch,
		Ref:          cand.Ref,
		ChatID:       cand.ChatID,
		Username:     usernameOfRef(cand),
		Title:        "", // R4-4：note 是备注不是频道标题，标题等真 probe 拿到再写
		ChatKind:     cand.ChatKind,
		Enabled:      true,
		AccessStatus: accessStatusOfCandidate(cand.AccessStatus),
	}
	if cand.ChatID != 0 && cand.ChatKind == "channel" && cand.AccessStatus == CandStatusResolved {
		// 已加入的频道走历史扫描；未确认加入的一律按 search_channel，采集时会自己探出来。
		if strings.HasPrefix(cand.ProbeNote, "joined") {
			src.Kind = SourceJoined
		}
	}
	srcID, created, err := s.UpsertSource(ctx, src)
	if err != nil {
		return "", false, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, fmt.Errorf("searchindex: begin confirm: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := nowUTC()
	if note := strings.TrimSpace(cand.Note); note != "" {
		// R4-4：备注进 source_channels.note，不占 title。
		if _, err := tx.ExecContext(ctx,
			`UPDATE source_channels SET note = ? WHERE id = ?`, note, srcID); err != nil {
			return "", false, fmt.Errorf("searchindex: write source note: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE candidate_channels
   SET access_status = ?, confirmed_at = ?, probed_at = CASE WHEN probed_at = '' THEN ? ELSE probed_at END
 WHERE ref = ?`, CandStatusResolved, now, now, cand.Ref); err != nil {
		return "", false, fmt.Errorf("searchindex: mark candidate confirmed: %w", err)
	}
	detail, _ := json.Marshal(map[string]any{
		"candidate": cand.ID,
		"sourceId":  srcID,
		"created":   created,
	})
	if err := appendAudit(ctx, tx, "candidate_confirm", cand.Ref, string(detail), "human", actorRef, "", now); err != nil {
		return "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", false, fmt.Errorf("searchindex: commit confirm: %w", err)
	}
	return srcID, created, nil
}

// RejectCandidate 把候选标记为不再使用（access_status=invalid，原因进 probe_note）。
func (s *Store) RejectCandidate(ctx context.Context, ref, reason, actorRef string) error {
	cand, err := s.candidateByRef(ctx, ref)
	if err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "人工拒绝"
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("searchindex: begin reject: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := nowUTC()
	if _, err := tx.ExecContext(ctx, `
UPDATE candidate_channels
   SET access_status = ?, probe_note = ?, probed_at = CASE WHEN probed_at = '' THEN ? ELSE probed_at END
 WHERE ref = ?`, CandStatusInvalid, "rejected: "+reason, now, cand.Ref); err != nil {
		return fmt.Errorf("searchindex: reject candidate: %w", err)
	}
	detail, _ := json.Marshal(map[string]any{"candidate": cand.ID, "reason": reason})
	if err := appendAudit(ctx, tx, "candidate_reject", cand.Ref, string(detail), "human", actorRef, "", now); err != nil {
		return err
	}
	return tx.Commit()
}

// PruneReport 是一次清理的结论。
type PruneReport struct {
	// Candidates 命中（将被 / 已被）清理的行数。
	Candidates int `json:"candidates"`
	// Samples 最多 20 条样本（ref / note / created_at）。
	Samples []Candidate `json:"samples"`
	// Applied 是否真的删了（false = dry-run）。
	Applied bool `json:"applied"`
}

// PruneCandidates 清理候选池里被拒 / 判死的行。
//
// 范围刻意画死：只动 candidate_channels 里 access_status='invalid' 且从未晋升（confirmed_at=”）的行。
// source_channels / indexed_messages / discovered_resources / resource_sources 一行都不碰。
func (s *Store) PruneCandidates(ctx context.Context, actorRef string, apply bool) (PruneReport, error) {
	rep := PruneReport{Applied: apply, Samples: []Candidate{}}

	rows, err := s.db.QueryContext(ctx, `
SELECT id, ref, ref_kind, note, submitted_by, chat_id, access_hash, access_hash_at,
       access_hash_source, chat_kind, access_status, last_error_kind, last_error_at,
       retry_count, next_retry_at, probe_note, created_at, probed_at, confirmed_at
  FROM candidate_channels
 WHERE access_status = ? AND confirmed_at = ''
 ORDER BY created_at ASC, ref ASC`, CandStatusInvalid)
	if err != nil {
		return rep, fmt.Errorf("searchindex: select prune candidates: %w", err)
	}
	for rows.Next() {
		c, err := scanCandidate(rows)
		if err != nil {
			rows.Close()
			return rep, err
		}
		rep.Candidates++
		if len(rep.Samples) < 20 {
			rep.Samples = append(rep.Samples, c)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, fmt.Errorf("searchindex: select prune candidates: %w", err)
	}
	if !apply || rep.Candidates == 0 {
		return rep, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return rep, fmt.Errorf("searchindex: begin prune: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		`DELETE FROM candidate_channels WHERE access_status = ? AND confirmed_at = ''`, CandStatusInvalid)
	if err != nil {
		return rep, fmt.Errorf("searchindex: prune candidates: %w", err)
	}
	deleted, _ := res.RowsAffected()
	now := nowUTC()
	detail, _ := json.Marshal(map[string]any{"candidates": deleted})
	if err := appendAudit(ctx, tx, "prune", "candidate_channels", string(detail), "human", actorRef, "", now); err != nil {
		return rep, err
	}
	if err := tx.Commit(); err != nil {
		return rep, fmt.Errorf("searchindex: commit prune: %w", err)
	}
	rep.Candidates = int(deleted)
	rep.Applied = true
	return rep, nil
}

// CountUnknownText 统计「疑似清单但证据不足」的消息量：total 与最近 days 天的增量。
//
// unknown_text 在 v2 里没有独立枚举（见 crawler.go parseStatusOf 的说明），只能按
//
//	parse_status='pending' 且没有 listing_hints 行
//
// 重建，和 R3-3 的 JOIN 判据完全一致。
func (s *Store) CountUnknownText(ctx context.Context, days int) (total int, recent int, err error) {
	const from = `
  FROM indexed_messages m
  LEFT JOIN listing_hints h
         ON h.source_id = m.source_id AND h.message_id = m.message_id
 WHERE h.message_id IS NULL AND m.parse_status = 'pending'`

	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*)`+from).Scan(&total); err != nil {
		return 0, 0, fmt.Errorf("searchindex: count unknown text: %w", err)
	}
	if days <= 0 {
		days = 7
	}
	since := time.Now().UTC().AddDate(0, 0, -days).Format(time.RFC3339)
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*)`+from+` AND m.indexed_at >= ?`, since).Scan(&recent); err != nil {
		return 0, 0, fmt.Errorf("searchindex: count unknown text recent: %w", err)
	}
	return total, recent, nil
}

// candidateByRef 按 ref 读一行候选。
func (s *Store) candidateByRef(ctx context.Context, ref string) (Candidate, error) {
	ref = strings.TrimSpace(ref)
	row := s.db.QueryRowContext(ctx, `
SELECT id, ref, ref_kind, note, submitted_by, chat_id, access_hash, access_hash_at,
       access_hash_source, chat_kind, access_status, last_error_kind, last_error_at,
       retry_count, next_retry_at, probe_note, created_at, probed_at, confirmed_at
  FROM candidate_channels WHERE ref = ?`, ref)
	c, err := scanCandidate(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Candidate{}, fmt.Errorf("%w: 候选 %q 不存在", ErrInvalid, ref)
		}
		return Candidate{}, err
	}
	return c, nil
}

// rowScanner 抽 *sql.Row / *sql.Rows 的共同面。
type rowScanner interface {
	Scan(dest ...any) error
}

// scanCandidate 按固定列序扫一行。
func scanCandidate(r rowScanner) (Candidate, error) {
	var c Candidate
	if err := r.Scan(&c.ID, &c.Ref, &c.RefKind, &c.Note, &c.SubmittedBy, &c.ChatID,
		&c.AccessHash, &c.AccessHashAt, &c.AccessHashSource, &c.ChatKind, &c.AccessStatus,
		&c.LastErrorKind, &c.LastErrorAt, &c.RetryCount, &c.NextRetryAt, &c.ProbeNote,
		&c.CreatedAt, &c.ProbedAt, &c.ConfirmedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Candidate{}, err
		}
		return Candidate{}, fmt.Errorf("searchindex: scan candidate: %w", err)
	}
	return c, nil
}

// accessStatusOfCandidate 把候选状态映射成源的 access_status（两套枚举不是一回事）。
func accessStatusOfCandidate(st string) AccessStatus {
	switch st {
	case CandStatusResolved:
		return AccessReadable
	case CandStatusJoinRequired:
		return AccessJoinRequired
	case CandStatusInvalid:
		return AccessInvalid
	default:
		// pending / unresolvable / stale_hash 都还没有可读结论。
		return AccessUnknown
	}
}

// usernameOfRef 从 ref 里取用户名（t.me/name、@name → name；其它返回空）。
func usernameOfRef(c Candidate) string {
	ref := strings.TrimSpace(c.Ref)
	ref = strings.TrimPrefix(strings.TrimPrefix(ref, "https://"), "http://")
	ref = strings.TrimPrefix(ref, "t.me/")
	ref = strings.TrimPrefix(ref, "telegram.me/")
	ref = strings.TrimPrefix(ref, "@")
	if ref == "" || strings.ContainsAny(ref, "/?#+") {
		return ""
	}
	if c.RefKind != "" && c.RefKind != CandRefKindUsername {
		return ""
	}
	return ref
}

// execer 是 *sql.DB 与 *sql.Tx 的共同面（审计行两种上下文都要写）。
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// appendAudit 写一行 maintenance_log。
//
// 与 crawler.appendMaintenance 同一张表同一套语义：人工操作 actor=human 且必带 actor_ref，
// 采集自动操作 actor=system 且带 task_id。这里刻意不复用 crawler 的方法——那是采集内核的
// 私有方法，库层 CRUD 不该反向依赖采集器。
func appendAudit(ctx context.Context, ex execer, op, target, detail, actor, actorRef, taskID, at string) error {
	if detail == "" {
		detail = "{}"
	}
	if actor != "human" && actor != "system" {
		return fmt.Errorf("%w: audit actor=%q", ErrInvalid, actor)
	}
	if at == "" {
		at = nowUTC()
	}
	if _, err := ex.ExecContext(ctx, `
INSERT INTO maintenance_log (op, target, detail_json, actor, actor_ref, task_id, at)
VALUES (?,?,?,?,?,?,?)`, op, target, detail, actor, actorRef, taskID, at); err != nil {
		return fmt.Errorf("searchindex: append maintenance: %w", err)
	}
	return nil
}
