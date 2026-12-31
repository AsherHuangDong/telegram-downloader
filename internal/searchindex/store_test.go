package searchindex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// openTemp 在临时目录里初始化一个库。
func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "search_index.db")
	s, err := Open(p)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, p
}

func msg(source string, id int, docID int64, name string) IndexedMessage {
	return IndexedMessage{
		SourceID:   source,
		ChatID:     1000,
		MessageID:  id,
		Date:       1767000000 + int64(id),
		Kind:       "video",
		DocumentID: docID,
		Size:       1024 * 1024,
		Mime:       "video/mp4",
		Name:       name,
		Caption:    "第1集",
	}
}

func res(docID int64, title, quality string, size int64) Resource {
	return Resource{
		ContentKey: ContentKeyDoc(docID),
		Title:      title,
		NormTitle:  NormalizeTitle(title),
		Season:     1,
		Episode:    1,
		Quality:    quality,
		Kind:       "video",
		Size:       size,
		Mime:       "video/mp4",
		DocumentID: docID,
	}
}

func evidence(source string, msgID int, docID int64) ResourceSource {
	return ResourceSource{SourceID: source, ChatID: 1000, MessageID: msgID, DocumentID: docID, Size: 1024 * 1024}
}

// 1) 库可重复初始化：同一路径第二次 Open 不报错，数据与版本保留。
func TestOpenTwiceKeepsData(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := filepath.Join(dir, "search_index.db")

	s1, err := Open(p)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if _, _, err := s1.UpsertSource(ctx, SourceChannel{Kind: SourceJoined, Ref: "joined:1000", ChatID: 1000, Title: "A"}); err != nil {
		t.Fatalf("upsert source: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	s2, err := Open(p)
	if err != nil {
		t.Fatalf("second open (re-init) must be idempotent: %v", err)
	}
	defer s2.Close()

	st, err := s2.Stats(ctx)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if st.SchemaVersion != schemaVersion {
		t.Fatalf("schema version = %d, want %d", st.SchemaVersion, schemaVersion)
	}
	if st.Sources != 1 {
		t.Fatalf("sources after re-open = %d, want 1", st.Sources)
	}
	if err := s2.Verify(ctx); err != nil {
		t.Fatalf("integrity after re-open: %v", err)
	}
}

// 2) 同频道同消息重复写不产生重复行。
func TestMessagesUpsertIsIdempotent(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	batch := []IndexedMessage{msg("s1", 11, 501, "a.mp4"), msg("s1", 12, 502, "b.mp4"), msg("s1", 13, 0, "c.txt")}
	st1, err := s.UpsertMessages(ctx, batch)
	if err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	if st1.Inserted != 3 || st1.Updated != 0 {
		t.Fatalf("first stats = %+v, want 3 inserted", st1)
	}

	batch[0].Caption = "改过的文案"
	st2, err := s.UpsertMessages(ctx, batch)
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if st2.Inserted != 0 || st2.Updated != 3 {
		t.Fatalf("second stats = %+v, want 0 inserted / 3 updated", st2)
	}

	n, err := s.CountMessages(ctx, "")
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 3 {
		t.Fatalf("rows = %d, want 3 (no duplicates)", n)
	}
}

// 3) 一条消息可关联多个资源（相册/一条消息多个文件）。
func TestOneMessageManyResources(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	_, err := s.UpsertResource(ctx, res(601, "作品甲", "1080p", 1024), []ResourceSource{evidence("s1", 900, 601)})
	if err != nil {
		t.Fatalf("res1: %v", err)
	}
	_, err = s.UpsertResource(ctx, res(602, "作品乙", "1080p", 1024), []ResourceSource{evidence("s1", 900, 602)})
	if err != nil {
		t.Fatalf("res2: %v", err)
	}

	nRes, _ := s.CountResources(ctx)
	nSrc, _ := s.CountResourceSources(ctx)
	if nRes != 2 {
		t.Fatalf("resources = %d, want 2", nRes)
	}
	if nSrc != 2 {
		t.Fatalf("resource_sources = %d, want 2 (same message, two resources)", nSrc)
	}
}

// 4) 同一资源可关联多个来源：同 DocumentID 跨频道合并为一条，来源计数=2。
func TestOneResourceManySources(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	r1, err := s.UpsertResource(ctx, res(701, "同一部片", "1080p", 2048), []ResourceSource{evidence("s1", 1, 701)})
	if err != nil {
		t.Fatalf("upsert s1: %v", err)
	}
	if !r1.Created || r1.Merged {
		t.Fatalf("first write should be created: %+v", r1)
	}

	r2, err := s.UpsertResource(ctx, res(701, "同一部片", "1080p", 2048), []ResourceSource{evidence("s2", 2, 701)})
	if err != nil {
		t.Fatalf("upsert s2: %v", err)
	}
	if r2.ResourceID != r1.ResourceID {
		t.Fatalf("doc: same DocumentID must merge: %s vs %s", r1.ResourceID, r2.ResourceID)
	}
	if !r2.Merged || r2.Created {
		t.Fatalf("second write should merge: %+v", r2)
	}
	if r2.Sources != 2 {
		t.Fatalf("sources = %d, want 2", r2.Sources)
	}

	// 重放同一证据：仍 2 行，不新增。
	if _, err := s.UpsertResource(ctx, res(701, "同一部片", "1080p", 2048), []ResourceSource{evidence("s2", 2, 701)}); err != nil {
		t.Fatalf("replay: %v", err)
	}
	nSrc, _ := s.CountResourceSources(ctx)
	if nSrc != 2 {
		t.Fatalf("resource_sources after replay = %d, want 2", nSrc)
	}

	r, err := s.GetResource(ctx, r1.ResourceID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if r.SourceCount != 2 {
		t.Fatalf("source_count = %d, want 2", r.SourceCount)
	}
}

// 5) 不同视频不因标题/大小/MIME 相同被强制合并；只标「疑似重复」。
func TestSuspectNeverMerged(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	// 两个不同 DocumentID，标题/大小/MIME 完全相同。
	a, err := s.UpsertResource(ctx, res(801, "同名剧 第1集", "1080p", 4096), []ResourceSource{evidence("s1", 10, 801)})
	if err != nil {
		t.Fatalf("a: %v", err)
	}
	b, err := s.UpsertResource(ctx, res(802, "同名剧 第1集", "1080p", 4096), []ResourceSource{evidence("s1", 11, 802)})
	if err != nil {
		t.Fatalf("b: %v", err)
	}

	if a.ResourceID == b.ResourceID {
		t.Fatalf("different DocumentID must NOT merge, got same id %s", a.ResourceID)
	}
	n, _ := s.CountResources(ctx)
	if n != 2 {
		t.Fatalf("resources = %d, want 2", n)
	}

	ra, _ := s.GetResource(ctx, a.ResourceID)
	rb, _ := s.GetResource(ctx, b.ResourceID)
	if ra.SuspectKey == "" || ra.SuspectKey != rb.SuspectKey {
		t.Fatalf("suspect keys should match: %q vs %q", ra.SuspectKey, rb.SuspectKey)
	}
	if ra.ContentKey == rb.ContentKey {
		t.Fatalf("content keys must differ: %q", ra.ContentKey)
	}
	if !b.Suspect {
		t.Fatalf("second write should flag Suspect=true")
	}
}

// 6) 不同清晰度版本可并存（同 episode_key 不合并）。
func TestQualityVariantsCoexist(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	r1080 := res(901, "某剧", "1080p", 100)
	r2160 := res(902, "某剧", "2160p", 400)
	if _, err := s.UpsertResource(ctx, r1080, []ResourceSource{evidence("s1", 21, 901)}); err != nil {
		t.Fatalf("1080p: %v", err)
	}
	if _, err := s.UpsertResource(ctx, r2160, []ResourceSource{evidence("s1", 22, 902)}); err != nil {
		t.Fatalf("2160p: %v", err)
	}

	n, _ := s.CountResources(ctx)
	if n != 2 {
		t.Fatalf("resources = %d, want 2 (quality variants coexist)", n)
	}
	a, _ := s.GetResource(ctx, r1080.ID)
	b, _ := s.GetResource(ctx, r2160.ID)
	_ = a
	_ = b

	list, err := s.Feed(ctx, 10, 0)
	if err != nil {
		t.Fatalf("feed: %v", err)
	}
	keys := map[string]int{}
	for _, it := range list {
		keys[it.EpisodeKey]++
	}
	if len(keys) != 1 {
		t.Fatalf("episode_key groups = %d, want 1 shared key", len(keys))
	}
	for k, v := range keys {
		if k == "" {
			t.Fatalf("episode_key should not be empty")
		}
		if v != 2 {
			t.Fatalf("episode_key %q has %d rows, want 2 (both variants kept)", k, v)
		}
	}
}

// 7) 事务失败可回滚：批里第 3 条非法 → 整批 0 行。
func TestTransactionRollback(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	batch := []IndexedMessage{
		msg("s1", 31, 1001, "a.mp4"),
		msg("s1", 32, 1002, "b.mp4"),
		msg("s1", 0, 1003, "broken.mp4"), // messageID<=0 触发校验失败
	}
	_, err := s.UpsertMessages(ctx, batch)
	if err == nil {
		t.Fatalf("expected validation error")
	}
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("error should wrap ErrInvalid, got %v", err)
	}

	n, _ := s.CountMessages(ctx, "")
	if n != 0 {
		t.Fatalf("rows after rollback = %d, want 0", n)
	}
}

// 8) 异常退出后库可重新打开（子进程写一半 os.Exit，父进程再开）。
func TestReopenAfterAbruptExit(t *testing.T) {
	if os.Getenv("SI_HELPER") == "1" {
		helperWriteThenExit()
		return
	}
	ctx := context.Background()
	dir := t.TempDir()
	p := filepath.Join(dir, "search_index.db")

	cmd := exec.Command(os.Args[0], "-test.run=TestReopenAfterAbruptExit")
	cmd.Env = append(os.Environ(), "SI_HELPER=1", "SI_DB="+p)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper failed: %v\n%s", err, out)
	}

	// 父进程重新打开：库应可读、完整性 ok、数据在。
	s, err := Open(p)
	if err != nil {
		t.Fatalf("open after abrupt exit: %v", err)
	}
	defer s.Close()
	if err := s.Verify(ctx); err != nil {
		t.Fatalf("integrity after abrupt exit: %v", err)
	}
	n, err := s.CountMessages(ctx, "")
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 5 {
		t.Fatalf("rows after abrupt exit = %d, want 5", n)
	}
}

func helperWriteThenExit() {
	p := os.Getenv("SI_DB")
	s, err := Open(p)
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper open:", err)
		os.Exit(3)
	}
	batch := make([]IndexedMessage, 0, 5)
	for i := 1; i <= 5; i++ {
		batch = append(batch, msg("s-helper", i, int64(2000+i), "x.mp4"))
	}
	if _, err := s.UpsertMessages(context.Background(), batch); err != nil {
		fmt.Fprintln(os.Stderr, "helper write:", err)
		os.Exit(4)
	}
	// 故意不 Close：模拟进程被强杀（WAL 未 checkpoint）。
	os.Exit(0)
}

// 9) A/B 两种来源可独立启停。
func TestSourcesToggleIndependently(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	idA, _, err := s.UpsertSource(ctx, SourceChannel{
		Kind: SourceJoined, Ref: "t.me/joinedA", ChatID: 9101, Title: "已加入A", Enabled: true,
	})
	if err != nil {
		t.Fatalf("source A: %v", err)
	}
	idB, _, err := s.UpsertSource(ctx, SourceChannel{
		Kind: SourceSearch, Ref: "t.me/searchB", Username: "searchb", Title: "搜索型B", Enabled: true,
	})
	if err != nil {
		t.Fatalf("source B: %v", err)
	}
	if idA == idB {
		t.Fatalf("different kinds must have different ids")
	}

	all, err := s.ListSources(ctx, false)
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("sources = %d, want 2", len(all))
	}

	if err := s.SetSourceEnabled(ctx, idA, false); err != nil {
		t.Fatalf("disable A: %v", err)
	}
	enabled, err := s.ListSources(ctx, true)
	if err != nil {
		t.Fatalf("list enabled: %v", err)
	}
	if len(enabled) != 1 || enabled[0].ID != idB {
		t.Fatalf("enabled sources = %+v, want only B", enabled)
	}

	if err := s.SetSourceEnabled(ctx, idA, true); err != nil {
		t.Fatalf("re-enable A: %v", err)
	}
	enabled, _ = s.ListSources(ctx, true)
	if len(enabled) != 2 {
		t.Fatalf("enabled after re-enable = %d, want 2", len(enabled))
	}
}

// 10) 备份恢复成功：备份文件可独立打开且计数一致；恢复出的新库同样一致。
func TestBackupAndRestore(t *testing.T) {
	ctx := context.Background()
	s, p := openTemp(t)

	if _, _, err := s.UpsertSource(ctx, SourceChannel{Kind: SourceJoined, Ref: "t.me/x", ChatID: 9201, Title: "X"}); err != nil {
		t.Fatalf("source: %v", err)
	}
	if _, err := s.UpsertMessages(ctx, []IndexedMessage{msg("s1", 1, 3001, "a.mp4"), msg("s1", 2, 3002, "b.mp4")}); err != nil {
		t.Fatalf("messages: %v", err)
	}
	if _, err := s.UpsertResource(ctx, res(3001, "备份剧", "1080p", 10), []ResourceSource{evidence("s1", 1, 3001)}); err != nil {
		t.Fatalf("resource: %v", err)
	}
	want, _ := s.Stats(ctx)

	backup := filepath.Join(filepath.Dir(p), "backup", "search_index-backup.db")
	if err := s.Backup(ctx, backup); err != nil {
		t.Fatalf("backup: %v", err)
	}
	if err := VerifyFile(ctx, backup); err != nil {
		t.Fatalf("verify backup: %v", err)
	}

	// 备份文件本身可当库打开，计数一致。
	bs, err := Open(backup)
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	got, err := bs.Stats(ctx)
	if err != nil {
		t.Fatalf("stats backup: %v", err)
	}
	_ = bs.Close()
	if got.Messages != want.Messages || got.Resources != want.Resources || got.Sources != want.Sources {
		t.Fatalf("backup stats = %+v, want %+v", got, want)
	}

	// 恢复到另一个路径（模拟换库/回滚）。
	dst := filepath.Join(filepath.Dir(p), "restored", "search_index.db")
	if err := Restore(ctx, backup, dst); err != nil {
		t.Fatalf("restore: %v", err)
	}
	rs, err := Open(dst)
	if err != nil {
		t.Fatalf("open restored: %v", err)
	}
	defer rs.Close()
	if err := rs.Verify(ctx); err != nil {
		t.Fatalf("verify restored: %v", err)
	}
	got2, _ := rs.Stats(ctx)
	if got2.Messages != want.Messages || got2.Resources != want.Resources {
		t.Fatalf("restored stats = %+v, want %+v", got2, want)
	}
}

// 11) 来源失效只打标记，不删行（不变式 I3），并重算来源数。
func TestSourceEvidenceNeverDeleted(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	r, err := s.UpsertResource(ctx, res(4001, "会被删帖的剧", "1080p", 10), []ResourceSource{evidence("s1", 51, 4001)})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if _, err := s.UpsertResource(ctx, res(4001, "会被删帖的剧", "1080p", 10), []ResourceSource{evidence("s2", 52, 4001)}); err != nil {
		t.Fatalf("upsert s2: %v", err)
	}

	before, _ := s.CountResourceSources(ctx)
	if before != 2 {
		t.Fatalf("before = %d, want 2", before)
	}
	if err := s.MarkSourceAlive(ctx, r.ResourceID, "s1", 51, false); err != nil {
		t.Fatalf("mark dead: %v", err)
	}

	after, _ := s.CountResourceSources(ctx)
	if after != before {
		t.Fatalf("rows after mark = %d, want %d (never delete)", after, before)
	}
	list, err := s.ResourceSources(ctx, r.ResourceID)
	if err != nil {
		t.Fatalf("sources: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("sources = %d, want 2", len(list))
	}
	var dead int
	for _, x := range list {
		if !x.Alive {
			dead++
		}
	}
	if dead != 1 {
		t.Fatalf("dead = %d, want 1", dead)
	}
	got, _ := s.GetResource(ctx, r.ResourceID)
	if got.SourceCount != 1 {
		t.Fatalf("source_count after marking dead = %d, want 1", got.SourceCount)
	}
}

// 12) 状态列分离：修改下载状态不会改写资源状态。
func TestStatusColumnsIndependent(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	r, err := s.UpsertResource(ctx, res(5001, "状态剧", "1080p", 10), []ResourceSource{evidence("s1", 61, 5001)})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := s.SetResourceStatus(ctx, r.ResourceID, ResAccessible, ""); err != nil {
		t.Fatalf("set resource: %v", err)
	}
	if err := s.SetResourceStatus(ctx, r.ResourceID, "", DlQueued); err != nil {
		t.Fatalf("set download: %v", err)
	}
	got, _ := s.GetResource(ctx, r.ResourceID)
	if got.ResourceStatus != ResAccessible {
		t.Fatalf("resource_status = %q, want accessible", got.ResourceStatus)
	}
	if got.DownloadStatus != DlQueued {
		t.Fatalf("download_status = %q, want queued", got.DownloadStatus)
	}
}

// 13) 采集进度可断点续存。
func TestCrawlStateRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	if _, ok, err := s.LoadCrawlState(ctx, "joined:1"); err != nil || ok {
		t.Fatalf("empty state: ok=%v err=%v", ok, err)
	}
	in := CrawlState{SourceID: "joined:1", Phase: "scanning", NextOffset: 500, Scanned: 100, Parsed: 80, Resources: 12}
	if err := s.SaveCrawlState(ctx, in); err != nil {
		t.Fatalf("save: %v", err)
	}
	out, ok, err := s.LoadCrawlState(ctx, "joined:1")
	if err != nil || !ok {
		t.Fatalf("load: ok=%v err=%v", ok, err)
	}
	if out.NextOffset != 500 || out.Scanned != 100 || out.Phase != "scanning" {
		t.Fatalf("round trip = %+v", out)
	}
}

// 15) 在真实数据目录里做一次「初始化 → 写 → 备份 → 恢复」的现场验证。
// 只在显式给了 SI_INIT_DIR 时运行（默认 skip），避免污染别人的数据目录。
func TestInitAtDataDir(t *testing.T) {
	dir := os.Getenv("SI_INIT_DIR")
	if dir == "" {
		t.Skip("set SI_INIT_DIR to run field initialisation")
	}
	ctx := context.Background()
	p := filepath.Join(dir, "search_index.db")

	s, err := Open(p)
	if err != nil {
		t.Fatalf("init %s: %v", p, err)
	}
	defer s.Close()
	t.Logf("初始化完成 path=%s version=%d", p, mustVersion(t, ctx, s))

	if _, _, err := s.UpsertSource(ctx, SourceChannel{
		Kind: SourceSearch, Ref: "t.me/durov", Username: "durov", ChatID: 1006503122,
		Title: "Pavel Durov", ChatKind: "broadcast", AccessStatus: AccessReadable, Enabled: true,
	}); err != nil {
		t.Fatalf("source: %v", err)
	}
	if _, err := s.UpsertMessages(ctx, []IndexedMessage{
		msg("search:durov", 585, 0, ""),
		msg("search:durov", 584, 0, ""),
	}); err != nil {
		t.Fatalf("messages: %v", err)
	}
	r, err := s.UpsertResource(ctx, res(0, "现场验证资源", "1080p", 12345), []ResourceSource{
		{SourceID: "search:durov", ChatID: 1006503122, MessageID: 585, Size: 12345},
	})
	if err != nil {
		t.Fatalf("resource: %v", err)
	}
	t.Logf("写入完成 resource=%s created=%v", r.ResourceID, r.Created)

	backup := filepath.Join(dir, "backup", "search_index-"+timeStamp()+".db")
	if err := s.Backup(ctx, backup); err != nil {
		t.Fatalf("backup: %v", err)
	}
	if err := VerifyFile(ctx, backup); err != nil {
		t.Fatalf("verify backup: %v", err)
	}
	st, _ := s.Stats(ctx)
	t.Logf("备份完成 backup=%s stats=%+v", backup, st)

	// 恢复到一个并列目录，证明备份可独立重建库。
	dst := filepath.Join(dir, "restore-check", "search_index.db")
	if err := Restore(ctx, backup, dst); err != nil {
		t.Fatalf("restore: %v", err)
	}
	rs, err := Open(dst)
	if err != nil {
		t.Fatalf("open restored: %v", err)
	}
	defer rs.Close()
	if err := rs.Verify(ctx); err != nil {
		t.Fatalf("verify restored: %v", err)
	}
	got, _ := rs.Stats(ctx)
	t.Logf("恢复完成 path=%s stats=%+v", dst, got)
	if got.Messages != st.Messages || got.Resources != st.Resources {
		t.Fatalf("restored stats = %+v, want %+v", got, st)
	}
}

func mustVersion(t *testing.T, ctx context.Context, s *Store) int {
	t.Helper()
	v, err := SchemaVersion(ctx, s.DB())
	if err != nil {
		t.Fatalf("schema version: %v", err)
	}
	return v
}

func timeStamp() string {
	return time.Now().Format("20060102-150405")
}
func TestKeyFunctions(t *testing.T) {
	if ContentKeyDoc(0) != "" {
		t.Fatalf("doc 0 must be empty content key")
	}
	if ContentKeyDoc(42) != "doc:42" {
		t.Fatalf("doc key = %q", ContentKeyDoc(42))
	}
	if SuspectKey("A B", 0, "video/mp4") != "" {
		t.Fatalf("size 0 must yield empty suspect key")
	}
	if SuspectKey("A B", 10, "video/mp4") != SuspectKey("ab", 10, "VIDEO/MP4") {
		t.Fatalf("suspect key should ignore case/spaces")
	}
	if SuspectKey("A", 10, "video/mp4") == SuspectKey("B", 10, "video/mp4") {
		t.Fatalf("different titles must differ")
	}
	if EpisodeKey("", 1, 1) != "" {
		t.Fatalf("empty title must yield empty episode key")
	}
	if EpisodeKey("某剧", 1, 1) != "某剧#S1E1" {
		t.Fatalf("episode key = %q", EpisodeKey("某剧", 1, 1))
	}
}
