package searchindex

// candidate_test.go 钉住 Phase C4 候选池 CRUD 的四条行为：
//   - add 幂等且不冲掉已有探活结论；
//   - confirm 才写 source_channels（不变式 4），且绝不把候选上的 access_hash 带过去；
//   - invalid 候选不得晋升；
//   - reject → prune 的 dry-run / 真删两段，且审计 actor 正确；
//   - unknown_text 计数与 R3-3 的 JOIN 判据一致。

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

func TestC4CandidateAddIsIdempotentAndKeepsProbeState(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()

	first, created, err := s.AddCandidate(ctx, "t.me/durov", CandRefKindUsername, "杜罗夫", "tester")
	if err != nil {
		t.Fatalf("AddCandidate: %v", err)
	}
	if !created {
		t.Fatalf("首次登记应 created=true")
	}
	if first.ID != CandidateID("t.me/durov") {
		t.Fatalf("候选 id 应由 ref 派生，得到 %q", first.ID)
	}

	// 模拟探活结论：已判 join_required。
	if _, err := s.DB().ExecContext(ctx,
		`UPDATE candidate_channels SET access_status = ?, probe_note = 'probe' WHERE ref = ?`,
		CandStatusJoinRequired, "t.me/durov"); err != nil {
		t.Fatalf("模拟探活: %v", err)
	}

	second, created, err := s.AddCandidate(ctx, "t.me/durov", CandRefKindUsername, "再登记一次", "tester")
	if err != nil {
		t.Fatalf("重复 AddCandidate: %v", err)
	}
	if created {
		t.Fatalf("同一 ref 重复登记不应 created=true")
	}
	if second.AccessStatus != CandStatusJoinRequired {
		t.Fatalf("重复登记把探活结论冲掉了：%q", second.AccessStatus)
	}
	if second.Note != "再登记一次" {
		t.Fatalf("note 应被更新，得到 %q", second.Note)
	}

	var n int
	if err := s.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM candidate_channels WHERE ref = 't.me/durov'`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("同一 ref 只应 1 行，实际 %d", n)
	}
}

func TestC4ConfirmPromotesToSourceWithoutAccessHash(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()

	if _, _, err := s.AddCandidate(ctx, "durov", CandRefKindUsername, "杜罗夫频道", "tester"); err != nil {
		t.Fatalf("AddCandidate: %v", err)
	}
	// 候选上放一个诊断用的 access_hash：它绝不能进 source_channels。
	if _, err := s.DB().ExecContext(ctx, `
UPDATE candidate_channels
   SET chat_id = 4242, access_hash = 987654321, access_hash_source = 'resolve_api',
       access_status = ?, chat_kind = 'channel'
 WHERE ref = 'durov'`, CandStatusResolved); err != nil {
		t.Fatalf("模拟候选探活: %v", err)
	}

	srcID, created, err := s.ConfirmCandidate(ctx, "durov", "tester")
	if err != nil {
		t.Fatalf("ConfirmCandidate: %v", err)
	}
	if !created {
		t.Fatalf("首次 confirm 应新建源")
	}
	if srcID == "" {
		t.Fatalf("confirm 应返回 sourceId")
	}

	// 源行：access_hash 必须仍为 0。
	var hash int64
	var status, username string
	var enabled int
	if err := s.DB().QueryRowContext(ctx, `
SELECT access_hash, access_status, username, enabled FROM source_channels WHERE id = ?`, srcID).
		Scan(&hash, &status, &username, &enabled); err != nil {
		t.Fatalf("读源: %v", err)
	}
	if hash != 0 {
		t.Fatalf("候选的 access_hash 被带进了源（%d）——违反「只能用 ref 现场解析」", hash)
	}
	if status != string(AccessReadable) {
		t.Fatalf("resolved 候选应映射成 readable，得到 %q", status)
	}
	if username != "durov" {
		t.Fatalf("username 应从 ref 推出，得到 %q", username)
	}
	if enabled != 1 {
		t.Fatalf("confirm 后源应 enabled=1")
	}

	// R4-4：note 是备注，不能变成频道标题；它进 note 列，title 留给真 probe 填。
	var title, noteCol string
	if err := s.DB().QueryRowContext(ctx,
		`SELECT title, note FROM source_channels WHERE id = ?`, srcID).
		Scan(&title, &noteCol); err != nil {
		t.Fatalf("读 title/note: %v", err)
	}
	if title != "" {
		t.Fatalf("title 应为空（等真 probe 再写），得到 %q", title)
	}
	if noteCol != "杜罗夫频道" {
		t.Fatalf("备注应写进 note 列，得到 %q", noteCol)
	}

	// 候选状态收尾 + 审计。
	var candStatus, confirmedAt string
	if err := s.DB().QueryRowContext(ctx,
		`SELECT access_status, confirmed_at FROM candidate_channels WHERE ref = 'durov'`).
		Scan(&candStatus, &confirmedAt); err != nil {
		t.Fatalf("读候选: %v", err)
	}
	if candStatus != CandStatusResolved || confirmedAt == "" {
		t.Fatalf("候选应 resolved 且带 confirmed_at，得到 %q / %q", candStatus, confirmedAt)
	}
	assertAudit(t, s, "candidate_confirm", "durov", "human", "tester")

	// 再 confirm 一次：幂等，不产生第二个源。
	again, createdAgain, err := s.ConfirmCandidate(ctx, "durov", "tester")
	if err != nil {
		t.Fatalf("重复 ConfirmCandidate: %v", err)
	}
	if again != srcID || createdAgain {
		t.Fatalf("重复 confirm 应复用同一个源，得到 %q created=%v", again, createdAgain)
	}
	var srcCount int
	if err := s.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM source_channels`).Scan(&srcCount); err != nil {
		t.Fatalf("count sources: %v", err)
	}
	if srcCount != 1 {
		t.Fatalf("重复 confirm 造出了第 %d 个源", srcCount)
	}
}

func TestC4ConfirmRejectsInvalidCandidate(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()

	if _, _, err := s.AddCandidate(ctx, "t.me/deadchannel", CandRefKindUsername, "", "tester"); err != nil {
		t.Fatalf("AddCandidate: %v", err)
	}
	if err := s.RejectCandidate(ctx, "t.me/deadchannel", "频道已解散", "tester"); err != nil {
		t.Fatalf("RejectCandidate: %v", err)
	}
	assertAudit(t, s, "candidate_reject", "t.me/deadchannel", "human", "tester")

	if _, _, err := s.ConfirmCandidate(ctx, "t.me/deadchannel", "tester"); err == nil {
		t.Fatalf("invalid 候选不该能晋升成源")
	} else if !errors.Is(err, ErrInvalid) {
		t.Fatalf("应返回 ErrInvalid，得到 %v", err)
	}

	var n int
	if err := s.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM source_channels`).Scan(&n); err != nil {
		t.Fatalf("count sources: %v", err)
	}
	if n != 0 {
		t.Fatalf("被拒候选写进了 %d 个源", n)
	}

	if _, _, err := s.ConfirmCandidate(ctx, "t.me/never-registered", "tester"); err == nil {
		t.Fatalf("不存在的候选应报错")
	} else if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("应返回「候选不存在」的 ErrInvalid，得到 %v", err)
	}
}

func TestC4RejectThenPruneDryRunThenApply(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()

	for _, ref := range []string{"a", "b"} {
		if _, _, err := s.AddCandidate(ctx, ref, CandRefKindUsername, "", "tester"); err != nil {
			t.Fatalf("AddCandidate(%s): %v", ref, err)
		}
		if err := s.RejectCandidate(ctx, ref, "无用", "tester"); err != nil {
			t.Fatalf("RejectCandidate(%s): %v", ref, err)
		}
	}
	// 一个仍有效的候选（不能被动）。
	if _, _, err := s.AddCandidate(ctx, "keep", CandRefKindUsername, "", "tester"); err != nil {
		t.Fatalf("AddCandidate(keep): %v", err)
	}

	dry, err := s.PruneCandidates(ctx, "tester", false)
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if dry.Applied || dry.Candidates != 2 || len(dry.Samples) != 2 {
		t.Fatalf("dry-run 应报 2 行且不真删，得到 %+v", dry)
	}
	var still int
	if err := s.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM candidate_channels`).Scan(&still); err != nil {
		t.Fatalf("count: %v", err)
	}
	if still != 3 {
		t.Fatalf("dry-run 不该删任何行，剩 %d", still)
	}

	applied, err := s.PruneCandidates(ctx, "tester", true)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !applied.Applied || applied.Candidates != 2 {
		t.Fatalf("真删应报 2 行，得到 %+v", applied)
	}
	if err := s.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM candidate_channels`).Scan(&still); err != nil {
		t.Fatalf("count: %v", err)
	}
	if still != 1 {
		t.Fatalf("应只剩有效候选 1 行，实际 %d", still)
	}
	assertAudit(t, s, "prune", "candidate_channels", "human", "tester")
}

func TestC4CountUnknownTextMatchesJoin(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()

	seed := []struct {
		id     int
		status ParseStatus
		hint   bool
	}{
		{1, ParsePending, false}, // unknown_text
		{2, ParsePending, false}, // unknown_text
		{3, ParseSkip, false},    // text_note
		{4, ParseSkip, true},     // text_listing
		{5, ParseOK, false},      // 资源
	}
	for _, row := range seed {
		if _, err := s.DB().ExecContext(ctx, `
INSERT INTO indexed_messages (source_id, chat_id, message_id, date, kind, document_id, size, mime,
    name, caption, grouped_id, duration, width, height, fwd_chat_id, fwd_name, fwd_msg_id,
    edit_date, deleted, parse_status, content_key, indexed_at)
VALUES ('src:1', 1000, ?, 1767000000, '', 0, 0, '', '', '', 0,0,0,0,0,'',0,0,0,?,'',?)`,
			row.id, string(row.status), "2026-12-31T00:00:00Z"); err != nil {
			t.Fatalf("seed message %d: %v", row.id, err)
		}
		if row.hint {
			if _, err := s.DB().ExecContext(ctx, `
INSERT INTO listing_hints (source_id, message_id, text, links_json, names_json, created_at)
VALUES ('src:1', ?, 'x.mp4', '[]', '[]', '2026-12-31T00:00:00Z')`, row.id); err != nil {
				t.Fatalf("seed hint: %v", err)
			}
		}
	}

	total, recent, err := s.CountUnknownText(ctx, 7)
	if err != nil {
		t.Fatalf("CountUnknownText: %v", err)
	}
	if total != 2 {
		t.Fatalf("unknown_text 应为 2（pending 且无 hint），得到 %d", total)
	}
	if recent != 2 {
		t.Fatalf("近 7 日增量应为 2（样本全在窗口内），得到 %d", recent)
	}

	// 老于窗口的不进增量。
	if _, err := s.DB().ExecContext(ctx, `
UPDATE indexed_messages SET indexed_at = '2020-01-01T00:00:00Z' WHERE message_id = 1`); err != nil {
		t.Fatalf("改时间: %v", err)
	}
	total, recent, err = s.CountUnknownText(ctx, 7)
	if err != nil {
		t.Fatalf("CountUnknownText(2): %v", err)
	}
	if total != 2 || recent != 1 {
		t.Fatalf("应有的 total=2 / recent=1，得到 %d / %d", total, recent)
	}
}

// assertAudit 断言某条审计行存在且 actor / actor_ref 正确。
func assertAudit(t *testing.T, s *Store, op, target, actor, actorRef string) {
	t.Helper()
	var n int
	if err := s.DB().QueryRowContext(context.Background(), `
SELECT COUNT(*) FROM maintenance_log WHERE op = ? AND target = ? AND actor = ? AND actor_ref = ?`,
		op, target, actor, actorRef).Scan(&n); err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("查审计: %v", err)
	}
	if n == 0 {
		t.Fatalf("缺少审计行 op=%s target=%s actor=%s actorRef=%s", op, target, actor, actorRef)
	}
}

// TestC5CandidateRejectsInviteRef R5-2 的 store 层防线：邀请链接既不能进候选池，也不能被晋升成源。
//
// CLI 在 add/confirm 之前就拒了，这里测的是「就算有人从别的入口调 store 也照样拒」。
func TestC5CandidateRejectsInviteRef(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()

	for _, ref := range []string{"t.me/+AbCdEf12345", "https://t.me/joinchat/AbCdEf12345"} {
		if _, _, err := s.AddCandidate(ctx, ref, CandRefKindUsername, "", "tester"); !errors.Is(err, ErrInvalid) {
			t.Errorf("AddCandidate(%q) 应返回 ErrInvalid，实际 %v", ref, err)
		}
	}
	if n := count(t, s, `SELECT COUNT(*) FROM candidate_channels`); n != 0 {
		t.Errorf("candidate_channels 应有 0 行，实际 %d", n)
	}

	// 老数据：绕过 AddCandidate 直接塞一行邀请链接候选，confirm 仍必须拒。
	if _, err := s.DB().ExecContext(ctx, `
INSERT INTO candidate_channels (id, ref, ref_kind, note, submitted_by, created_at)
VALUES ('candlegacy', 't.me/+AbCdEf12345', 'username', '', 'legacy', '2026-12-31T00:00:00Z')`); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}
	if _, _, err := s.ConfirmCandidate(ctx, "t.me/+AbCdEf12345", "tester"); !errors.Is(err, ErrInvalid) {
		t.Errorf("ConfirmCandidate 应返回 ErrInvalid，实际 %v", err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM source_channels`); n != 0 {
		t.Errorf("source_channels 应有 0 行，实际 %d", n)
	}
}

// TestC5IsInviteRef 邀请链接识别边界。
func TestC5IsInviteRef(t *testing.T) {
	yes := []string{"t.me/+x1", "https://t.me/+x1", "https://t.me/joinchat/x1",
		"HTTPS://T.ME/+X1", "www.t.me/+x1", "t.me/joinchat/x1/"}
	for _, ref := range yes {
		if !IsInviteRef(ref) {
			t.Errorf("%q 应识别为邀请链接", ref)
		}
	}
	no := []string{"t.me/durov", "@durov", "t.me/c/123/1", "https://t.me/s/chan", ""}
	for _, ref := range no {
		if IsInviteRef(ref) {
			t.Errorf("%q 不该被识别为邀请链接", ref)
		}
	}
}
