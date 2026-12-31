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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pczx/telegram-downloader/internal/appcfg"
	"github.com/pczx/telegram-downloader/internal/searchindex"
	"github.com/pczx/telegram-downloader/internal/store"
	"github.com/pczx/telegram-downloader/internal/telegram"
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

func TestC4ExitCodesMapPermissionTypes(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		code   int
		status string
		kind   string
	}{
		{"private", fmt.Errorf("%w: x", searchindex.ErrChannelPrivate), exitPeerPrivate,
			string(searchindex.AccessJoinRequired), "channel_private"},
		{"invalid", fmt.Errorf("%w: x", searchindex.ErrChannelInvalid), exitPeerInvalid,
			string(searchindex.AccessInvalid), "channel_invalid"},
		{"invite", fmt.Errorf("%w: %w: x", telegram.ErrPeerInvalid, telegram.ErrPeerJoinRequired), exitPeerPrivate,
			string(searchindex.AccessJoinRequired), "invite_link"},
		{"unresolvable", fmt.Errorf("%w: x", telegram.ErrPeerUnresolvable), exitPeerUnresolvable,
			string(searchindex.AccessInvalid), "unresolvable"},
		{"flood", &searchindex.ErrFloodWait{Seconds: 9}, exitFail, "", "flood"},
		{"plain", errors.New("boom"), exitFail, "", "network"},
	}
	for _, c := range cases {
		if got := exitCodeForErr(c.err); got != c.code {
			t.Errorf("%s: 退出码应为 %d，得到 %d", c.name, c.code, got)
		}
		var out crawlOut
		applyPeerFailure(&out, c.err)
		if out.AccessStatus != c.status || out.LastErrorKind != c.kind {
			t.Errorf("%s: accessStatus/lastErrorKind 应为 %q/%q，得到 %q/%q",
				c.name, c.status, c.kind, out.AccessStatus, out.LastErrorKind)
		}
		if out.Error == "" {
			t.Errorf("%s: 失败必须带 error 文本", c.name)
		}
	}
}

func TestC4CrawlTargetsOnlyEnabledWhenAll(t *testing.T) {
	db := newTestIndex(t)
	ctx := context.Background()
	st, err := searchindex.Open(db)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for _, tc := range []struct {
		ref     string
		enabled bool
	}{{"t.me/on1", true}, {"t.me/off1", false}, {"t.me/on2", true}} {
		if _, _, err := st.UpsertSource(ctx, searchindex.SourceChannel{
			Kind: searchindex.SourceSearch, Ref: tc.ref, Enabled: tc.enabled,
			AccessStatus: searchindex.AccessUnknown,
		}); err != nil {
			t.Fatalf("UpsertSource(%s): %v", tc.ref, err)
		}
	}

	ids, refs, err := crawlTargets(ctx, st, resFlags{all: true})
	if err != nil {
		t.Fatalf("crawlTargets(all): %v", err)
	}
	if len(ids) != 2 {
		t.Fatalf("-all 只该选启用的 2 个源，得到 %d", len(ids))
	}
	for _, id := range ids {
		if refs[id] == "" {
			t.Fatalf("源 %q 没带出 ref", id)
		}
	}

	one := ids[0]
	got, refs2, err := crawlTargets(ctx, st, resFlags{source: one})
	if err != nil {
		t.Fatalf("crawlTargets(source): %v", err)
	}
	if len(got) != 1 || got[0] != one || refs2[one] != refs[one] {
		t.Fatalf("-source 选源不对: %v / %v", got, refs2)
	}

	if _, _, err := crawlTargets(ctx, st, resFlags{source: "nope"}); err == nil {
		t.Fatalf("不存在的 -source 应报错")
	}
	if _, _, err := crawlTargets(ctx, st, resFlags{}); err == nil {
		t.Fatalf("既没 -source 也没 -all 应报错")
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestC4OpenKVWithRetryReportsLock(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "kv.db")
	held, err := store.OpenKV(p)
	if err != nil {
		t.Fatalf("先占住库: %v", err)
	}
	defer held.Close()

	if _, err := openKVWithRetry(p, 1); err == nil {
		t.Fatalf("被独占时不该打开成功")
	} else if !isLockTimeout(err) {
		t.Fatalf("应识别成锁超时，得到 %v", err)
	}
}

// TestC4CrawlReportsKvLocked 把 R8 的「GUI 正在跑」整条分支在进程内跑通：
// 会话库被占 → crawl 直接退出 2，并在结果 JSON 里写明 kv.db LOCKED，且**不去连 Telegram**。
func TestC4CrawlReportsKvLocked(t *testing.T) {
	indexDB := newTestIndex(t)
	sessionDir := t.TempDir()
	kvPath := filepath.Join(sessionDir, "kv.db")
	held, err := store.OpenKV(kvPath)
	if err != nil {
		t.Fatalf("先占住会话库: %v", err)
	}
	defer held.Close()

	ctx := context.Background()
	st, err := searchindex.Open(indexDB)
	if err != nil {
		t.Fatalf("Open index: %v", err)
	}
	if _, _, err := st.UpsertSource(ctx, searchindex.SourceChannel{
		Kind: searchindex.SourceSearch, Ref: "t.me/some_channel", Username: "some_channel", Enabled: true,
		AccessStatus: searchindex.AccessUnknown,
	}); err != nil {
		t.Fatalf("UpsertSource: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	out := filepath.Join(t.TempDir(), "crawl-locked.json")
	code := runResources(resFlags{
		action: actCrawl, source: "search:some_channel",
		dbPath: indexDB, sessionDir: sessionDir, out: out,
	})
	if code != exitKvLocked {
		t.Fatalf("会话库被占时应退出 %d，得到 %d", exitKvLocked, code)
	}
	var got map[string]any
	if err := json.Unmarshal(readJSON(t, out), &got); err != nil {
		t.Fatalf("解析结果: %v", err)
	}
	if got["error"] != "kv.db LOCKED（GUI 正在运行）" || got["status"] != "RESOURCE_LOCKED" {
		t.Fatalf("结果 JSON 应写明 LOCKED，得到 %+v", got)
	}
}

// prepareCrawlSource 在索引库里放一个可采集的源，返回它的 id。
func prepareCrawlSource(t *testing.T, db, username string) string {
	t.Helper()
	ctx := context.Background()
	st, err := searchindex.Open(db)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()
	id, _, err := st.UpsertSource(ctx, searchindex.SourceChannel{
		Kind: searchindex.SourceSearch, Ref: "t.me/" + username, Username: username,
		Enabled: true, AccessStatus: searchindex.AccessUnknown,
	})
	if err != nil {
		t.Fatalf("UpsertSource: %v", err)
	}
	return id
}

// TestC4CrawlSessionMissingDoesNotCreateFile 钉住 R4-1 第一关：
// -session-dir 指到不含 kv.db 的目录时，必须报 SESSION_MISSING + exit 1，
// 而且**一个文件都不许多出来**（bbolt 的 Open 会建文件，这正是要防的）。
func TestC4CrawlSessionMissingDoesNotCreateFile(t *testing.T) {
	indexDB := newTestIndex(t)
	prepareCrawlSource(t, indexDB, "some_channel")

	sessionDir := filepath.Join(t.TempDir(), "session") // 故意不创建
	kvPath := filepath.Join(sessionDir, "kv.db")

	out := filepath.Join(t.TempDir(), "crawl-missing.json")
	code := runResources(resFlags{
		action: actCrawl, source: "search:some_channel",
		dbPath: indexDB, sessionDir: sessionDir, out: out,
	})
	if code != exitFail {
		t.Fatalf("会话库不存在时应退出 %d，得到 %d", exitFail, code)
	}

	// 关键断言：路径必须仍然不存在。
	if _, err := os.Stat(kvPath); !os.IsNotExist(err) {
		t.Fatalf("SESSION_MISSING 分支不该创建 kv.db，但 %s 已经出现了（err=%v）", kvPath, err)
	}
	if _, err := os.Stat(sessionDir); !os.IsNotExist(err) {
		t.Fatalf("SESSION_MISSING 分支不该创建会话目录，但 %s 已经出现了（err=%v）", sessionDir, err)
	}

	var got map[string]any
	if err := json.Unmarshal(readJSON(t, out), &got); err != nil {
		t.Fatalf("解析结果: %v", err)
	}
	if got["status"] != "SESSION_MISSING" {
		t.Fatalf("status 应为 SESSION_MISSING，得到 %+v", got)
	}
	if msg, _ := got["error"].(string); !strings.Contains(msg, "会话库不存在") ||
		!strings.Contains(msg, filepath.Join("TelegramDownloader", "session")) {
		t.Fatalf("错误提示应说明 kv.db 与通常是 session 目录，得到 %q", msg)
	}
	if got["kvPath"] != kvPath {
		t.Fatalf("kvPath 应是绝对路径 %q，得到 %v", kvPath, got["kvPath"])
	}
}

// TestC4CrawlWithoutAuthKeyDoesNotCreateClient 钉住 R4-1 第二关：
// 库存在但里面没有 auth key 时，必须 AUTH_REQUIRED + exit 1，
// 且**一次都不许建 Telegram client**（不建连、不发 RPC）。
func TestC4CrawlWithoutAuthKeyDoesNotCreateClient(t *testing.T) {
	indexDB := newTestIndex(t)
	prepareCrawlSource(t, indexDB, "some_channel")

	sessionDir := t.TempDir()
	kvPath := filepath.Join(sessionDir, "kv.db")
	empty, err := store.OpenKV(kvPath)
	if err != nil {
		t.Fatalf("建空会话库: %v", err)
	}
	if err := empty.Close(); err != nil {
		t.Fatalf("关闭空会话库: %v", err)
	}

	calls := 0
	orig := newCrawlClient
	newCrawlClient = func(cfg appcfg.Config, kv *store.KV) *telegram.Client {
		calls++
		return orig(cfg, kv)
	}
	defer func() { newCrawlClient = orig }()

	out := filepath.Join(t.TempDir(), "crawl-noauth.json")
	code := runResources(resFlags{
		action: actCrawl, source: "search:some_channel",
		dbPath: indexDB, sessionDir: sessionDir, out: out,
	})
	if code != exitFail {
		t.Fatalf("无 auth key 时应退出 %d，得到 %d", exitFail, code)
	}
	if calls != 0 {
		t.Fatalf("无 auth key 时不该建 client，实际建了 %d 次（等于直接打网络）", calls)
	}

	var got map[string]any
	if err := json.Unmarshal(readJSON(t, out), &got); err != nil {
		t.Fatalf("解析结果: %v", err)
	}
	if got["status"] != "AUTH_REQUIRED" {
		t.Fatalf("status 应为 AUTH_REQUIRED，得到 %+v", got)
	}
	if msg, _ := got["error"].(string); !strings.Contains(msg, "请先用 GUI 登录") {
		t.Fatalf("错误提示应指向先登录，得到 %q", msg)
	}
	// 空库仍然是空库：没被写入 auth key，也没被塞进其它东西。
	if info, err := os.Stat(kvPath); err != nil || info.Size() == 0 {
		t.Fatalf("会话库不该被改写，stat=%v size=%v", err, info)
	}
}
