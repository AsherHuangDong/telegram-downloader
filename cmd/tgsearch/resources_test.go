package main

// resources_test.go 钉住 Phase C4 CLI 的四条硬约束：
//   - -db 显式给了就用它，且结果里的 dbPath 就是它（不碰 %APPDATA%）；
//   - sources 列的字段与 contract 一致（含 C1 追加的 retry/nextRetry/lastErrorKind）；
//   - confirm 缺 -ref 直接失败；
//   - prune 默认 dry-run 不删行，带 -confirm 才真删。
//
// 全部用 t.TempDir() 里的真 sqlite 库，不连网、不碰真实数据目录。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/pczx/telegram-downloader/internal/searchindex"
)

// newTestIndex 在临时目录里建一个库，返回其路径。
func newTestIndex(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "search_index.db")
	st, err := searchindex.Open(p)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return p
}

// readJSON 读 emitJSON 写出来的文件。
func readJSON(t *testing.T, path string) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读结果文件: %v", err)
	}
	return b
}

func TestC4SourcesActionListsContractFields(t *testing.T) {
	db := newTestIndex(t)
	ctx := context.Background()

	st, err := searchindex.Open(db)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, _, err := st.UpsertSource(ctx, searchindex.SourceChannel{
		Kind: searchindex.SourceSearch, Ref: "t.me/durov", Username: "durov",
		Title: "杜罗夫", Enabled: true, AccessStatus: searchindex.AccessReadable,
	}); err != nil {
		t.Fatalf("UpsertSource: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
UPDATE source_channels SET retry_count = 2, next_retry_at = '2026-12-31T12:00:00Z',
       last_error_kind = 'flood' WHERE ref = 't.me/durov'`); err != nil {
		t.Fatalf("模拟退避列: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	out := filepath.Join(t.TempDir(), "sources.json")
	code := runResources(resFlags{action: actSources, dbPath: db, out: out})
	if code != exitOK {
		t.Fatalf("sources 应退出 0，得到 %d", code)
	}

	var got []sourceOut
	if err := json.Unmarshal(readJSON(t, out), &got); err != nil {
		t.Fatalf("解析 sources: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("应 1 个源，得到 %d", len(got))
	}
	s := got[0]
	if s.ID == "" || s.Kind != string(searchindex.SourceSearch) || s.Ref != "t.me/durov" {
		t.Fatalf("源字段不对: %+v", s)
	}
	if s.Title != "杜罗夫" || s.AccessStatus != string(searchindex.AccessReadable) || !s.Enabled {
		t.Fatalf("源字段不对: %+v", s)
	}
	if s.RetryCount != 2 || s.NextRetryAt == "" || s.LastErrorKind != "flood" {
		t.Fatalf("退避列没带出来: %+v", s)
	}
}

func TestC4StatsReportsTablesAndUnknownText(t *testing.T) {
	db := newTestIndex(t)
	ctx := context.Background()

	st, err := searchindex.Open(db)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
INSERT INTO indexed_messages (source_id, chat_id, message_id, date, kind, document_id, size, mime,
    name, caption, grouped_id, duration, width, height, fwd_chat_id, fwd_name, fwd_msg_id,
    edit_date, deleted, parse_status, content_key, indexed_at)
VALUES ('src:1', 1000, 7, 1767000000, '', 0, 0, '', '', '', 0,0,0,0,0,'',0,0,0,'pending','','2026-12-31T00:00:00Z')`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	out := filepath.Join(t.TempDir(), "stats.json")
	code := runResources(resFlags{action: actStats, dbPath: db, out: out})
	if code != exitOK {
		t.Fatalf("stats 应退出 0，得到 %d", code)
	}

	var got statsOut
	if err := json.Unmarshal(readJSON(t, out), &got); err != nil {
		t.Fatalf("解析 stats: %v", err)
	}
	if got.SchemaVersion != 2 {
		t.Fatalf("schemaVersion 应为 2，得到 %d", got.SchemaVersion)
	}
	if got.DBPath != db {
		t.Fatalf("-db 应被原样使用，得到 %q", got.DBPath)
	}
	if got.Tables["indexedMessages"] != 1 || got.Tables["discoveredResources"] != 0 ||
		got.Tables["resourceSources"] != 0 || got.Tables["candidateChannels"] != 0 ||
		got.Tables["listingHints"] != 0 {
		t.Fatalf("五表行数不对: %+v", got.Tables)
	}
	if got.UnknownText.Total != 1 || got.UnknownText.Recent7d != 1 {
		t.Fatalf("unknown_text 统计不对: %+v", got.UnknownText)
	}
	// 临时目录里的 kv.db 不存在：不应崩，也不应报 locked。
	if got.SessionKV.Locked {
		t.Fatalf("kv.db 不存在时不该报 locked: %+v", got.SessionKV)
	}
}

func TestC4ConfirmRequiresRef(t *testing.T) {
	db := newTestIndex(t)
	if code := runResources(resFlags{action: actConfirm, dbPath: db}); code != exitFail {
		t.Fatalf("confirm 缺 -ref 应退出 1，得到 %d", code)
	}

	out := filepath.Join(t.TempDir(), "confirm.json")
	ctx := context.Background()
	st, err := searchindex.Open(db)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, _, err := st.AddCandidate(ctx, "durov", searchindex.CandRefKindUsername, "杜罗夫", "tester"); err != nil {
		t.Fatalf("AddCandidate: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if code := runResources(resFlags{action: actConfirm, ref: "durov", dbPath: db, out: out}); code != exitOK {
		t.Fatalf("confirm 应退出 0，得到 %d", code)
	}
	var got map[string]any
	if err := json.Unmarshal(readJSON(t, out), &got); err != nil {
		t.Fatalf("解析 confirm: %v", err)
	}
	if got["sourceId"] == "" || got["ref"] != "durov" || got["actor"] != "human" {
		t.Fatalf("confirm 结果不对: %+v", got)
	}
	if got["actorRef"] == "" {
		t.Fatalf("confirm 必须带 actorRef（OS 用户名）: %+v", got)
	}
}

func TestC4PruneDefaultsToDryRun(t *testing.T) {
	db := newTestIndex(t)
	ctx := context.Background()

	st, err := searchindex.Open(db)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, _, err := st.AddCandidate(ctx, "dead", searchindex.CandRefKindUsername, "", "tester"); err != nil {
		t.Fatalf("AddCandidate: %v", err)
	}
	if err := st.RejectCandidate(ctx, "dead", "没用了", "tester"); err != nil {
		t.Fatalf("RejectCandidate: %v", err)
	}

	dir := t.TempDir()
	dryOut := filepath.Join(dir, "prune-dry.json")
	if code := runResources(resFlags{action: actPrune, dbPath: db, out: dryOut}); code != exitOK {
		t.Fatalf("prune dry-run 应退出 0，得到 %d", code)
	}
	var dry searchindex.PruneReport
	if err := json.Unmarshal(readJSON(t, dryOut), &dry); err != nil {
		t.Fatalf("解析 dry-run: %v", err)
	}
	if dry.Applied || dry.Candidates != 1 || len(dry.Samples) != 1 {
		t.Fatalf("dry-run 结果不对: %+v", dry)
	}
	var n int
	if err := st.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM candidate_channels`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("dry-run 不该删行，剩 %d", n)
	}

	applyOut := filepath.Join(dir, "prune-apply.json")
	if code := runResources(resFlags{action: actPrune, dbPath: db, confirm: true, out: applyOut}); code != exitOK {
		t.Fatalf("prune -confirm 应退出 0，得到 %d", code)
	}
	var applied searchindex.PruneReport
	if err := json.Unmarshal(readJSON(t, applyOut), &applied); err != nil {
		t.Fatalf("解析 apply: %v", err)
	}
	if !applied.Applied || applied.Candidates != 1 {
		t.Fatalf("apply 结果不对: %+v", applied)
	}
	if err := st.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM candidate_channels`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("真删后应 0 行，剩 %d", n)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
