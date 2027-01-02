package service

// 资源发现查询服务（D2）的测试。
//
// 全部用 t.TempDir() 建临时 v4 库：不依赖网络、不碰 %APPDATA%、不连 Telegram。
// 库由 searchindex.Open 真实迁移出来（不是手写 DDL 的假库），写入走
// store.UpsertResource 这条真实路径，所以 series 行是归一化 + 归类算出来的，
// 不是测试自己编的。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/searchindex"
)

// 测试用的固定时间（用来做 keyset 排序的确定值）。
var (
	testNow   = "2026-12-31T10:00:00Z"
	testMid   = "2026-12-31T11:00:00Z"
	testLater = "2026-12-31T12:00:00Z"
)

type fixture struct {
	dir    string
	path   string
	series map[string]int64 // norm_title -> series id
	resIDs map[string]string
}

// newFixture 建一个 v4 库，插 3 部剧 6 条资源 + 1 张图片 + 1 条线索。
func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "search_index.db")

	st, err := searchindex.Open(path)
	if err != nil {
		t.Fatalf("建 v4 临时库失败: %v", err)
	}
	ctx := context.Background()
	if _, _, err := st.UpsertSource(ctx, searchindex.SourceChannel{
		ID:           "src1",
		Kind:         searchindex.SourceJoined,
		Ref:          "t.me/duanjuA",
		ChatID:       -1001,
		Username:     "duanjuA",
		Title:        "短剧频道A",
		ChatKind:     "channel",
		AccessStatus: searchindex.AccessReadable,
	}); err != nil {
		t.Fatalf("写来源失败: %v", err)
	}

	seeds := []struct {
		title  string
		name   string
		season int
		ep     int
		doc    int64
		msg    int
		kind   string
		mime   string
		status searchindex.DownloadStatus
	}{
		// 中文名 + 末尾数字 → 真实集号（filename）
		{"疯狂的办公室", "疯狂的办公室8.mp4", 0, 8, 8001, 101, "video", "video/mp4", searchindex.DlDownloaded},
		{"疯狂的办公室", "疯狂的办公室9.mp4", 0, 9, 8002, 102, "video", "video/mp4", searchindex.DlDownloading},
		// 拉丁名不带中文：按 D1 规则不切末尾数字，所以文件名不能带数字，
		// 否则会各自成一部剧（crazyoffice1 / crazyoffice2）。这里用同名两条，
		// 集号走 sequence_guess —— 顺带覆盖「推测号」这条路径。
		{"Crazy Office", "Crazy Office.mp4", 0, 0, 8003, 201, "video", "video/mp4", searchindex.DlNone},
		{"Crazy Office", "Crazy Office.mp4", 0, 0, 8004, 202, "video", "video/mp4", searchindex.DlQueued},
		{"韵母攻略第二季", "韵母攻略第二季3.mp4", 2, 3, 8005, 301, "video", "video/mp4", searchindex.DlNone},
		{"韵母攻略第二季", "韵母攻略第二季4.mp4", 2, 4, 8006, 302, "video", "video/mp4", searchindex.DlNone},
		{"办公室写真", "办公室写真.jpg", 0, 0, 9001, 401, "photo", "image/jpeg", searchindex.DlNone},
	}

	f := &fixture{dir: dir, path: path, series: map[string]int64{}, resIDs: map[string]string{}}
	for _, s := range seeds {
		name := s.name
		res, err := st.UpsertResource(ctx, searchindex.Resource{
			ContentKey:     searchindex.ContentKeyDoc(s.doc),
			DocumentID:     s.doc,
			Title:          s.title,
			NormTitle:      searchindex.NormalizeTitle(s.title),
			Season:         s.season,
			Episode:        s.ep,
			Kind:           s.kind,
			Size:           1000,
			Mime:           s.mime,
			DownloadStatus: s.status,
		}, []searchindex.ResourceSource{{
			SourceID:   "src1",
			ChatID:     -1001,
			MessageID:  s.msg,
			DocumentID: s.doc,
			Size:       1000,
			Name:       name,
			SeenAt:     testNow,
		}})
		if err != nil {
			t.Fatalf("写资源 %s 失败: %v", name, err)
		}
		f.resIDs[name] = res.ResourceID
	}

	if err := st.SaveCrawlState(ctx, searchindex.CrawlState{
		SourceID: "src1", Phase: "idle", Scanned: 7, Parsed: 7, Resources: 7,
		StartedAt: testNow, UpdatedAt: testNow,
	}); err != nil {
		t.Fatalf("写采集状态失败: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("关闭临时库失败: %v", err)
	}

	// series 的 id 与 last_seen_at 在资源写入时是「现在」，为了让排序可断言，
	// 这里回填确定的时间（只改时间列，不改剧集归属）。
	f.exec(t, `UPDATE series SET first_seen_at = ?, last_seen_at = ? WHERE norm_title = ?`,
		testNow, testLater, "疯狂的办公室")
	f.exec(t, `UPDATE series SET first_seen_at = ?, last_seen_at = ? WHERE norm_title = ?`,
		testNow, testMid, "crazyoffice")
	f.exec(t, `UPDATE series SET first_seen_at = ?, last_seen_at = ? WHERE norm_title = ?`,
		testNow, testNow, "韵母攻略第二季")

	for _, norm := range []string{"疯狂的办公室", "crazyoffice", "韵母攻略第二季"} {
		var id int64
		f.queryOne(t, &id, `SELECT id FROM series WHERE norm_title = ?`, norm)
		f.series[norm] = id
	}
	return f
}

// exec 用一条独立的可写连接执行 SQL（只给测试改造数据用）。
func (f *fixture) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(f.path))
	if err != nil {
		t.Fatalf("开写连接失败: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("执行 SQL 失败 (%s): %v", q, err)
	}
}

func (f *fixture) queryOne(t *testing.T, dest any, q string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(f.path)+"?mode=ro")
	if err != nil {
		t.Fatalf("开只读连接失败: %v", err)
	}
	defer db.Close()
	if err := db.QueryRow(q, args...).Scan(dest); err != nil {
		t.Fatalf("查询失败 (%s): %v", q, err)
	}
}

// store 打开同一份临时库的**可写** Store（只给测试造数用，服务本身永远只读）。
//
// 为什么不在 newFixture 里留一个 Store：fixture 建完就 Close，避免测试用例之间
// 共享写连接导致「用例 A 的脏数据被用例 B 看见」。需要造数时单独开、用完关。
func (f *fixture) store(t *testing.T) *searchindex.Store {
	t.Helper()
	st, err := searchindex.Open(f.path)
	if err != nil {
		t.Fatalf("打开可写库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// service 返回指向该临时库的服务实例（busy_timeout 调小，测试不必等 5 秒）。
func (f *fixture) service(t *testing.T) *ResourcesService {
	t.Helper()
	svc := NewResourcesService(f.dir)
	svc.busyTimeoutMS = 300
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

// TestResourcesSchemaVersionConstantMatchesLibrary 守住 indexSchemaVersion 与
// searchindex 真实版本号不漂移：库升级而服务没跟，这里必挂。
func TestResourcesSchemaVersionConstantMatchesLibrary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "search_index.db")
	st, err := searchindex.Open(path)
	if err != nil {
		t.Fatalf("建库失败: %v", err)
	}
	defer st.Close()
	ver, err := searchindex.SchemaVersion(context.Background(), st.DB())
	if err != nil {
		t.Fatalf("读版本失败: %v", err)
	}
	if ver != indexSchemaVersion {
		t.Fatalf("indexSchemaVersion=%d 与库版本 %d 不一致", indexSchemaVersion, ver)
	}
}

// TestResourcesListSeriesKeysetPaging 验证 keyset 分页翻两页不漏不重。
func TestResourcesListSeriesKeysetPaging(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t)

	first, fail := svc.ListSeries(SeriesFilter{Limit: 2})
	if fail != nil {
		t.Fatalf("第一页失败: %+v", fail)
	}
	if len(first.Items) != 2 {
		t.Fatalf("第一页应有 2 条，实际 %d", len(first.Items))
	}
	if first.NextCursor == "" {
		t.Fatal("第一页应给出 nextCursor")
	}
	if first.TotalHint != 3 {
		t.Fatalf("totalHint 应为 3，实际 %d", first.TotalHint)
	}
	if first.Items[0].NormTitle != "疯狂的办公室" || first.Items[1].NormTitle != "crazyoffice" {
		t.Fatalf("recent 排序不对: %s, %s", first.Items[0].NormTitle, first.Items[1].NormTitle)
	}

	second, fail := svc.ListSeries(SeriesFilter{Limit: 2, Cursor: first.NextCursor})
	if fail != nil {
		t.Fatalf("第二页失败: %+v", fail)
	}
	if len(second.Items) != 1 {
		t.Fatalf("第二页应有 1 条，实际 %d", len(second.Items))
	}
	if second.NextCursor != "" {
		t.Fatalf("第二页不该再给游标，实际 %q", second.NextCursor)
	}
	if second.Items[0].NormTitle != "韵母攻略第二季" {
		t.Fatalf("第二页内容不对: %s", second.Items[0].NormTitle)
	}

	seen := map[int64]int{}
	for _, it := range append(first.Items, second.Items...) {
		seen[it.ID]++
	}
	if len(seen) != 3 {
		t.Fatalf("两页合计应有 3 部不同的剧，实际 %d", len(seen))
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("剧 %d 在两页里重复出现 %d 次", id, n)
		}
	}
}

// TestResourcesListSeriesQueryInSQL 验证 q 在 SQL 里过滤（中文与大小写）。
func TestResourcesListSeriesQueryInSQL(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t)

	cases := []struct {
		q    string
		want int
		note string
	}{
		{"疯狂", 1, "中文子串"},
		{"crazy", 1, "小写查大写标题"},
		{"CRAZY", 1, "大写查大写标题"},
		{"CrAzY", 1, "混合大小写"},
		{"no-such-thing", 0, "查不到"},
	}
	for _, c := range cases {
		page, fail := svc.ListSeries(SeriesFilter{Q: c.q, Limit: 10})
		if fail != nil {
			t.Fatalf("q=%q 失败: %+v", c.q, fail)
		}
		if len(page.Items) != c.want {
			t.Fatalf("q=%q（%s）应命中 %d 条，实际 %d", c.q, c.note, c.want, len(page.Items))
		}
		if int(page.TotalHint) != c.want {
			// totalHint 若走的是内存过滤，这里会和 items 一起错；两边同时对上才算 SQL 过滤生效。
			t.Fatalf("q=%q 的 totalHint 应为 %d，实际 %d", c.q, c.want, page.TotalHint)
		}
	}

	// 过滤必须在 SQL 里：把 limit 设成 1 但 q 命中 1 条以外的库也翻不出第二条。
	if page, fail := svc.ListSeries(SeriesFilter{Q: "疯狂", Limit: 1}); fail != nil || len(page.Items) != 1 {
		t.Fatalf("Limit=1 时 q 过滤结果不对: fail=%+v items=%d", fail, len(page.Items))
	}
}

// TestResourcesGetSeriesOrderAndGuessed 验证按 (release_batch_id, episode_number) 排序，
// guessed 原样返回，且推测号在不同批次会重号、排序不能串。
func TestResourcesGetSeriesOrderAndGuessed(t *testing.T) {
	f := newFixture(t)
	// 给「疯狂的办公室」造第二条批次：一条无集号资源（推测号）落在 gb:B 段。
	if _, err := sql.Open("sqlite", "file:"+filepath.ToSlash(f.path)); err != nil {
		t.Fatalf("开连接失败: %v", err)
	}
	f.exec(t, `INSERT INTO discovered_resources
        (id, content_key, title, norm_title, season, episode, kind, size, mime, document_id,
         parse_status, resource_status, download_status, first_seen_at, last_seen_at)
        VALUES ('r-extra', 'doc:8999', '疯狂的办公室', '疯狂的办公室', 0, 0, 'video', 1000,
                'video/mp4', 8999, 'parsed', 'discovered', 'none', ?, ?)`, testNow, testNow)
	f.exec(t, `INSERT INTO resource_sources (resource_id, source_id, chat_id, message_id,
                document_id, size, name, seen_at, alive)
        VALUES ('r-extra', 'src1', -1001, 150, 8999, 1000, '疯狂的办公室 花絮.mp4', ?, 1)`, testNow)

	seriesID := f.series["疯狂的办公室"]
	f.exec(t, `INSERT INTO series_resources
        (series_id, resource_id, episode_number, episode_source, guessed, confidence, release_batch_id)
        VALUES (?, 'r-extra', 1, 'sequence_guess', 1, 0.3, 'gb:B')`, seriesID)
	f.exec(t, `UPDATE series_resources SET release_batch_id = 'gb:A'
                WHERE series_id = ? AND episode_number IN (8,9)`, seriesID)
	f.exec(t, `UPDATE series SET resource_count = 3, episode_count = 2 WHERE id = ?`, seriesID)

	svc := f.service(t)
	detail, fail := svc.GetSeries(seriesID)
	if fail != nil {
		t.Fatalf("取详情失败: %+v", fail)
	}
	if len(detail.Episodes) != 3 {
		t.Fatalf("应有 3 条集资源，实际 %d", len(detail.Episodes))
	}
	got := make([]string, 0, 3)
	for _, ep := range detail.Episodes {
		got = append(got, ep.ReleaseBatchID+"/"+itoa(ep.Episode)+"/"+boolText(ep.Guessed))
	}
	want := []string{"gb:A/8/false", "gb:A/9/false", "gb:B/1/true"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("排序不对：第 %d 条 = %s，期望 %s（全部：%v）", i, got[i], want[i], got)
		}
	}
	if detail.Series.GuessedCount != 1 {
		t.Fatalf("guessedCount 应为 1，实际 %d", detail.Series.GuessedCount)
	}
	if detail.Episodes[2].EpisodeSource != "sequence_guess" {
		t.Fatalf("推测行的 episodeSource 应原样返回，实际 %q", detail.Episodes[2].EpisodeSource)
	}
	// documentId 要带出来：前端「下载本集」要靠它做内容寻址（docId=0 会退化成按消息拉取）。
	if detail.Episodes[2].DocumentID != 8999 {
		t.Fatalf("推测行的 documentId 应为 8999，实际 %d", detail.Episodes[2].DocumentID)
	}
	for _, ep := range detail.Episodes[:2] {
		if ep.DocumentID == 0 {
			t.Fatalf("确定的集也应带 documentId，%s 拿到了 0", ep.Name)
		}
	}

	// 图片绝不出现在剧集详情里：把图片硬挂进 series 也必须被过滤掉。
	photoID := f.resIDs["办公室写真.jpg"]
	f.exec(t, `INSERT INTO series_resources (series_id, resource_id, episode_number,
                episode_source, guessed, confidence, release_batch_id)
        VALUES (?, ?, 0, '', 0, 0, '')`, seriesID, photoID)
	detail, fail = svc.GetSeries(seriesID)
	if fail != nil {
		t.Fatalf("取详情失败: %+v", fail)
	}
	for _, ep := range detail.Episodes {
		if ep.Kind == "photo" {
			t.Fatalf("剧集详情里出现了图片：%s", ep.Name)
		}
	}
}

// TestResourcesSeriesRowShowsSizeEpisodesAndSources 是 P1-1/P1-2 的验收点：
// 列表行不点进去就要能看到「多大 / 缺哪几集 / 从哪个频道来的」。
//
// 三步刻意按「真库演化的顺序」写：
//  1. 初始只有第 8、9 集（连号）→ 不缺集，但要报出大小与来源；
//  2. 追加真实第 12 集 → 缺 10、11（缺口来自 series_resources，只读算出来，不写库）；
//  3. 同一部剧再挂一个来源频道 → 来源数变 2，名字都带出来（列表只预览前 3 个）。
func TestResourcesSeriesRowShowsSizeEpisodesAndSources(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t)
	defer svc.Close()

	page, fail := svc.ListSeries(SeriesFilter{Q: "疯狂的办公室", Limit: 10})
	if fail != nil {
		t.Fatalf("列剧集失败: %+v", fail)
	}
	if len(page.Items) != 1 {
		t.Fatalf("应有 1 部剧，实际 %d", len(page.Items))
	}
	item := page.Items[0]
	if item.TotalSize != 2000 {
		t.Errorf("totalSize = %d, 期望 2000（两条 1000B 资源）", item.TotalSize)
	}
	if item.MissingCount != 0 || item.MissingSummary != "集号连号，不缺集" {
		t.Errorf("缺集口径 = %d/%q, 期望 0/「集号连号，不缺集」", item.MissingCount, item.MissingSummary)
	}
	if item.SourceCount != 1 || len(item.SourceChannels) != 1 {
		t.Fatalf("来源数 = %d/%d, 期望 1/1", item.SourceCount, len(item.SourceChannels))
	}
	if item.SourceChannels[0].Label != "短剧频道A" || item.SourceChannels[0].ChatID != -1001 {
		t.Errorf("来源标签 = %q/%d, 期望 短剧频道A/-1001",
			item.SourceChannels[0].Label, item.SourceChannels[0].ChatID)
	}

	// ② 追加真实第 12 集（只读展示要把缺口算出来；这条 INSERT 属于测试造数，不是服务写的）。
	seriesID := f.series["疯狂的办公室"]
	f.exec(t, `INSERT INTO discovered_resources
        (id, content_key, title, norm_title, season, episode, kind, size, mime, document_id,
         parse_status, resource_status, download_status, first_seen_at, last_seen_at)
        VALUES ('r-ep12', 'doc:8012', '疯狂的办公室', '疯狂的办公室', 0, 12, 'video', 1500,
                'video/mp4', 8012, 'parsed', 'discovered', 'none', ?, ?)`, testNow, testNow)
	f.exec(t, `INSERT INTO resource_sources (resource_id, source_id, chat_id, message_id,
                document_id, size, name, seen_at, alive)
        VALUES ('r-ep12', 'src1', -1001, 112, 8012, 1500, '疯狂的办公室12.mp4', ?, 1)`, testNow)
	f.exec(t, `INSERT INTO series_resources
        (series_id, resource_id, episode_number, episode_source, guessed, confidence, release_batch_id)
        VALUES (?, 'r-ep12', 12, 'filename', 0, 0.9, 'gb:A')`, seriesID)

	page, fail = svc.ListSeries(SeriesFilter{Q: "疯狂的办公室", Limit: 10})
	if fail != nil {
		t.Fatalf("列剧集失败: %+v", fail)
	}
	item = page.Items[0]
	if item.MissingCount != 2 || item.MissingSummary != "缺 2 集：10、11" {
		t.Errorf("追加第 12 集后缺集 = %d/%q, 期望 2/「缺 2 集：10、11」", item.MissingCount, item.MissingSummary)
	}
	if item.TotalSize != 3500 {
		t.Errorf("totalSize = %d, 期望 3500", item.TotalSize)
	}

	// ③ 同一部剧再加一个来源频道（标题留空，label 应按 username 兜底）。
	if _, _, err := f.store(t).UpsertSource(context.Background(), searchindex.SourceChannel{
		ID:           "src2",
		Kind:         searchindex.SourceSearch,
		Ref:          "t.me/duanjuB",
		ChatID:       -1002,
		Username:     "duanjuB",
		ChatKind:     "channel",
		AccessStatus: searchindex.AccessReadable,
	}); err != nil {
		t.Fatalf("写第二个来源失败: %v", err)
	}
	f.exec(t, `UPDATE resource_sources SET source_id = 'src2' WHERE resource_id = 'r-ep12'`)

	page, fail = svc.ListSeries(SeriesFilter{Q: "疯狂的办公室", Limit: 10})
	if fail != nil {
		t.Fatalf("列剧集失败: %+v", fail)
	}
	item = page.Items[0]
	if item.SourceCount != 2 {
		t.Errorf("sourceCount = %d, 期望 2", item.SourceCount)
	}
	labels := make([]string, 0, len(item.SourceChannels))
	for _, s := range item.SourceChannels {
		labels = append(labels, s.Label)
	}
	if len(labels) != 2 || labels[0] != "短剧频道A" || labels[1] != "duanjuB" {
		t.Errorf("来源标签 = %v, 期望 [短剧频道A duanjuB]（空标题按 username 兜底）", labels)
	}

	// 详情与列表必须同一口径：Missing 明细 + 同一句话。
	detail, fail := svc.GetSeries(seriesID)
	if fail != nil {
		t.Fatalf("取详情失败: %+v", fail)
	}
	if len(detail.Missing) != 2 || detail.Missing[0] != 10 || detail.Missing[1] != 11 {
		t.Errorf("detail.missing = %v, 期望 [10 11]", detail.Missing)
	}
	if detail.MissingSummary != item.MissingSummary {
		t.Errorf("详情与列表口径不一致：%q vs %q", detail.MissingSummary, item.MissingSummary)
	}
	if detail.Series.TotalSize != item.TotalSize {
		t.Errorf("详情 totalSize = %d, 列表 %d（同一口径应相等）",
			detail.Series.TotalSize, item.TotalSize)
	}
}

// TestResourcesSeriesSingleEpisodeNoMissingJudge 只有 1 个真实集号时不做缺集判断。
//
// 「韵母攻略第二季」只有第 3、4 集（2 个真实集号，连号）不算缺口；
// 而「只有第 8 集」这种（真实集号 < 2）必须留空串，界面据此不显示缺口，绝不报「缺 7 集」。
func TestResourcesSeriesSingleEpisodeNoMissingJudge(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t)
	defer svc.Close()

	// 删掉 9 集，让「疯狂的办公室」只剩第 8 集这一个真实集号。
	f.exec(t, `DELETE FROM series_resources
                WHERE series_id = ? AND episode_number = 9`, f.series["疯狂的办公室"])

	page, fail := svc.ListSeries(SeriesFilter{Q: "疯狂的办公室", Limit: 10})
	if fail != nil {
		t.Fatalf("列剧集失败: %+v", fail)
	}
	if len(page.Items) != 1 {
		t.Fatalf("应有 1 部剧，实际 %d", len(page.Items))
	}
	if page.Items[0].MissingCount != 0 || page.Items[0].MissingSummary != "" {
		t.Errorf("单个真实集号不该判缺集，实际 %d/%q",
			page.Items[0].MissingCount, page.Items[0].MissingSummary)
	}
}

// TestResourcesLocalStateAndInLibrary 验证四态映射，且 InLibrary 与已下载分开。
func TestResourcesLocalStateAndInLibrary(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t)
	detail, fail := svc.GetSeries(f.series["疯狂的办公室"])
	if fail != nil {
		t.Fatalf("取详情失败: %+v", fail)
	}
	states := map[int]string{}
	for _, ep := range detail.Episodes {
		states[ep.Episode] = ep.LocalState
		if ep.InLibrary {
			t.Fatalf("第 %d 集 InLibrary 应为 false（片库关联未建立）", ep.Episode)
		}
	}
	if states[8] != "downloaded" || states[9] != "downloading" {
		t.Fatalf("localState 映射不对: %v", states)
	}
}

// TestResourcesIndexMissingCreatesNoFile 验证库不存在时返回 INDEX_MISSING，
// 且目录仍然为空（绝不创建任何文件）。
func TestResourcesIndexMissingCreatesNoFile(t *testing.T) {
	dir := t.TempDir()
	svc := NewResourcesService(dir)
	defer svc.Close()

	_, fail := svc.ListSeries(SeriesFilter{})
	if fail == nil || fail.Code != string(CodeIndexMissing) {
		t.Fatalf("应返回 INDEX_MISSING，实际 %+v", fail)
	}
	if _, fail = svc.IndexStatus(); fail == nil || fail.Code != string(CodeIndexMissing) {
		t.Fatalf("IndexStatus 也应返回 INDEX_MISSING，实际 %+v", fail)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读目录失败: %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("只读打开不应创建文件，实际多出: %v", names)
	}
}

// TestResourcesIndexBusy 验证库被写锁独占时返回 INDEX_BUSY，而不是空列表。
//
// 注意：需求里举的例子是「第二个连接 BEGIN IMMEDIATE」。实测（本机 modernc/sqlite）
// WAL 模式下 IMMEDIATE 只挡写、不挡读，读会正常返回旧快照——那样写出来的测试是假的。
// 所以要真正复现「读被挡住」，必须把库切到 rollback journal（journal_mode=DELETE，
// 采集库默认不是这个模式，但用户在别的工具里打开同一文件时会遇到）并拿 BEGIN EXCLUSIVE。
func TestResourcesIndexBusy(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t)

	// 切到 rollback journal：EXCLUSIVE 锁才会真的挡住读者。
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(f.path))
	if err != nil {
		t.Fatalf("开写连接失败: %v", err)
	}
	defer db.Close()
	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode=DELETE`).Scan(&mode); err != nil {
		t.Fatalf("切 journal_mode 失败: %v", err)
	}
	if strings.ToLower(mode) != "delete" {
		t.Fatalf("journal_mode 未切换成功: %s", mode)
	}

	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatalf("取连接失败: %v", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), `BEGIN EXCLUSIVE`); err != nil {
		t.Fatalf("加独占锁失败: %v", err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), `ROLLBACK`) }()

	_, fail := svc.ListSeries(SeriesFilter{})
	if fail == nil || fail.Code != string(CodeIndexBusy) {
		t.Fatalf("应返回 INDEX_BUSY，实际 %+v", fail)
	}
}

// TestResourcesIndexNeedsMigration 验证 v3 库返回 INDEX_NEEDS_MIGRATION，
// 且服务不会顺手把它迁移掉。
func TestResourcesIndexNeedsMigration(t *testing.T) {
	f := newFixture(t)

	// 把 v4 库降回 v3：删 v4 的表与版本行（等价于「用户还没跑 D1 迁移」的库）。
	f.exec(t, `DROP TABLE series_resources`)
	f.exec(t, `DROP TABLE series`)
	f.exec(t, `DELETE FROM schema_migrations WHERE version = 4`)

	svc := f.service(t)
	_, fail := svc.ListSeries(SeriesFilter{})
	if fail == nil || fail.Code != string(CodeIndexNeedsMigration) {
		t.Fatalf("应返回 INDEX_NEEDS_MIGRATION，实际 %+v", fail)
	}
	if !strings.Contains(fail.Message, "3") || !strings.Contains(fail.Message, "4") {
		t.Fatalf("错误文案应说明版本 3 → 4，实际 %q", fail.Message)
	}

	// 没有被自动迁移：版本仍是 3，series 表仍然不存在。
	var ver int
	f.queryOne(t, &ver, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`)
	if ver != 3 {
		t.Fatalf("服务不应自动迁移，实际版本 %d", ver)
	}
	var n int
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(f.path)+"?mode=ro")
	if err != nil {
		t.Fatalf("开只读连接失败: %v", err)
	}
	defer db.Close()
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='series'`).Scan(&n); err != nil {
		t.Fatalf("查表失败: %v", err)
	}
	if n != 0 {
		t.Fatal("服务不应重建 series 表")
	}
}

// TestResourcesMigrateUpgradesV3KeepingRows 验证显式迁移：v3 库 → Migrate → v4，
// 且原有行数一条不少（回填只增不减），并留下 pre-v4 备份。
func TestResourcesMigrateUpgradesV3KeepingRows(t *testing.T) {
	f := newFixture(t)
	// 把 v4 库降回 v3（等价于「用户刚用旧版采完、还没跑 D1 迁移」的库）。
	f.exec(t, `DROP TABLE series_resources`)
	f.exec(t, `DROP TABLE series`)
	f.exec(t, `DELETE FROM schema_migrations WHERE version = 4`)

	var before, sources, channels, hints int
	f.queryOne(t, &before, `SELECT COUNT(*) FROM discovered_resources`)
	f.queryOne(t, &sources, `SELECT COUNT(*) FROM resource_sources`)
	f.queryOne(t, &channels, `SELECT COUNT(*) FROM source_channels`)
	f.queryOne(t, &hints, `SELECT COUNT(*) FROM listing_hints`)
	if before != 7 || sources != 7 {
		t.Fatalf("前置数据不对：resources=%d sources=%d", before, sources)
	}

	svc := f.service(t)
	st, fail := svc.Migrate()
	if fail != nil {
		t.Fatalf("迁移应成功，实际 %+v", fail)
	}
	if st.SchemaVersion != indexSchemaVersion || !st.OK {
		t.Fatalf("迁移后应为 v%d/ok，实际 v%d ok=%v", indexSchemaVersion, st.SchemaVersion, st.OK)
	}
	if st.Migration == nil {
		t.Fatal("迁移成功应带回 migration 信息")
	}
	if st.Migration.FromVersion != 3 || st.Migration.ToVersion != indexSchemaVersion {
		t.Fatalf("迁移版本应为 3 → %d，实际 %d → %d",
			indexSchemaVersion, st.Migration.FromVersion, st.Migration.ToVersion)
	}
	if st.Migration.AlreadyCurrent {
		t.Fatal("这是真升级，不该标成 alreadyCurrent")
	}
	if !strings.Contains(filepath.Base(st.Migration.BackupPath), "search_index.pre-v4.") {
		t.Fatalf("备份文件名应带 pre-v4 前缀，实际 %q", st.Migration.BackupPath)
	}
	// 备份必须能独立打开（这是唯一回退点，不能是个坏文件）。
	if err := searchindex.VerifyFile(context.Background(), st.Migration.BackupPath); err != nil {
		t.Fatalf("迁移前备份不可用：%v", err)
	}
	if !strings.Contains(st.Migration.Backfill, "series") {
		t.Fatalf("回填摘要应说明回填了什么，实际 %q", st.Migration.Backfill)
	}

	// 行数不变：资源、来源、频道、线索都原样；series 是回填出来的 3 部剧 6 条归属。
	if st.Resources != int64(before) || st.Series != 3 || st.SeriesRes != 6 {
		t.Fatalf("迁移后计数不对：resources=%d series=%d seriesResources=%d（迁移前 resources=%d）",
			st.Resources, st.Series, st.SeriesRes, before)
	}
	if st.Hints != int64(hints) {
		t.Fatalf("hints 应保持 %d，实际 %d", hints, st.Hints)
	}
	var after, sourcesAfter, channelsAfter int
	f.queryOne(t, &after, `SELECT COUNT(*) FROM discovered_resources`)
	f.queryOne(t, &sourcesAfter, `SELECT COUNT(*) FROM resource_sources`)
	f.queryOne(t, &channelsAfter, `SELECT COUNT(*) FROM source_channels`)
	if after != before || sourcesAfter != sources || channelsAfter != channels {
		t.Fatalf("迁移改动了原有行数：resources %d→%d sources %d→%d channels %d→%d",
			before, after, sources, sourcesAfter, channels, channelsAfter)
	}

	// 迁移后同一份状态可被正常查询（说明缓存的只读连接确实重建到了 v4）。
	page, fail := svc.ListSeries(SeriesFilter{})
	if fail != nil {
		t.Fatalf("迁移后列表应可查，实际 %+v", fail)
	}
	if len(page.Items) != 3 {
		t.Fatalf("迁移后应有 3 部剧，实际 %d", len(page.Items))
	}

	// 再迁一次：本来就是 v4，应报 alreadyCurrent 且不再是「升级」。
	again, fail := svc.Migrate()
	if fail != nil {
		t.Fatalf("v4 库再迁应成功（幂等），实际 %+v", fail)
	}
	if again.Migration == nil || !again.Migration.AlreadyCurrent {
		t.Fatalf("v4 库再迁应标 alreadyCurrent，实际 %+v", again.Migration)
	}
	if again.Migration.BackupPath != "" {
		t.Fatalf("alreadyCurrent 不该产生备份，实际 %q", again.Migration.BackupPath)
	}
}

// TestResourcesMigrateBusyKeepsV3 验证写锁被占时不做任何改动。
//
// 实测（modernc/sqlite）：WAL 下 BEGIN IMMEDIATE / EXCLUSIVE 都挡不住读，只有
// rollback journal（journal_mode=DELETE）+ BEGIN EXCLUSIVE 才真的把库锁死，
// 所以这里先把副本切回 DELETE 再持锁——和 TestResourcesIndexBusy 同一套做法。
func TestResourcesMigrateBusyKeepsV3(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `DROP TABLE series_resources`)
	f.exec(t, `DROP TABLE series`)
	f.exec(t, `DELETE FROM schema_migrations WHERE version = 4`)

	if err := os.Remove(f.path + "-wal"); err != nil && !os.IsNotExist(err) {
		t.Fatalf("删 -wal 失败: %v", err)
	}
	if err := os.Remove(f.path + "-shm"); err != nil && !os.IsNotExist(err) {
		t.Fatalf("删 -shm 失败: %v", err)
	}
	f.exec(t, `PRAGMA journal_mode=DELETE`)

	holder, err := sql.Open("sqlite", "file:"+filepath.ToSlash(f.path)+"?_pragma=busy_timeout(300)")
	if err != nil {
		t.Fatalf("开占锁连接失败: %v", err)
	}
	holder.SetMaxOpenConns(1)
	defer holder.Close()
	if _, err := holder.Exec(`BEGIN EXCLUSIVE`); err != nil {
		t.Fatalf("拿写锁失败: %v", err)
	}
	locked := true
	defer func() {
		if locked {
			_, _ = holder.Exec(`ROLLBACK`)
		}
	}()

	svc := f.service(t)
	st, fail := svc.Migrate()
	if fail == nil || fail.Code != string(CodeIndexBusy) {
		t.Fatalf("锁被占时应返回 INDEX_BUSY，实际 %+v", fail)
	}
	if st.ErrorCode != string(CodeIndexBusy) {
		t.Fatalf("返回状态里的 errorCode 也应是 INDEX_BUSY，实际 %q", st.ErrorCode)
	}

	// 放锁后确认库版本没变、v4 的表也没偷偷建出来。
	_, _ = holder.Exec(`ROLLBACK`)
	locked = false
	var ver int
	f.queryOne(t, &ver, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`)
	if ver != 3 {
		t.Fatalf("迁移失败后版本应仍是 3，实际 %d", ver)
	}
	ro, err := sql.Open("sqlite", "file:"+filepath.ToSlash(f.path)+"?mode=ro&_pragma=journal_mode(DELETE)")
	if err != nil {
		t.Fatalf("开只读连接失败: %v", err)
	}
	defer ro.Close()
	var n int
	if err := ro.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='series'`).Scan(&n); err != nil {
		t.Fatalf("查表失败: %v", err)
	}
	if n != 0 {
		t.Fatal("迁移失败后不该留下 series 表")
	}
}

// TestResourcesIndexStatus 验证状态条数字与 collecting 判定。
func TestResourcesIndexStatus(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t)

	st, fail := svc.IndexStatus()
	if fail != nil {
		t.Fatalf("取状态失败: %+v", fail)
	}
	if !st.OK || st.ErrorCode != "" {
		t.Fatalf("状态应正常: %+v", st)
	}
	if st.SchemaVersion != indexSchemaVersion {
		t.Fatalf("schemaVersion 应为 %d，实际 %d", indexSchemaVersion, st.SchemaVersion)
	}
	if st.Resources != 7 || st.Series != 3 || st.SeriesRes != 6 {
		t.Fatalf("计数不对: resources=%d series=%d seriesResources=%d", st.Resources, st.Series, st.SeriesRes)
	}
	if st.PhotoInSeries != 0 {
		t.Fatalf("photoInSeries 应为 0，实际 %d", st.PhotoInSeries)
	}
	if st.Hints != 0 || st.Messages != 0 {
		t.Fatalf("messages/hints 应为 0，实际 %d/%d", st.Messages, st.Hints)
	}
	if st.CrawlPhase != "idle" {
		t.Fatalf("crawlPhase 应为 idle，实际 %q", st.CrawlPhase)
	}
	if st.PhaseLabel != "已采集完成" {
		t.Fatalf("phaseLabel 应为「已采集完成」，实际 %q", st.PhaseLabel)
	}
	// 来源数取启用中的 source_channels，不取 crawlStates 的长度：
	// 关键词搜索出来的频道也是来源，但没有 crawl_state 行。
	if st.Sources <= 0 {
		t.Fatalf("sources 应为启用中的来源总数，实际 %d", st.Sources)
	}
	if st.Sources != int64(len(st.CrawlStates)) {
		// 这个 fixture 里每个源都有 crawl_state，所以两者此刻相等；
		// 不相等说明口径被改坏了（例如又回去数 crawl_state）。
		t.Logf("fixture 里 sources=%d crawlStates=%d", st.Sources, len(st.CrawlStates))
	}
	// R-D2：库刚写完（mtime 就在刚才）但 phase=idle，不是「正在采集」。
	if st.Collecting {
		t.Fatal("phase=idle 时不应判定为 collecting（mtime 不参与该判定）")
	}
	if st.LastCommitAt == "" {
		t.Fatal("lastCommitAt 不应为空")
	}
	if len(st.CrawlStates) != 1 || st.CrawlStates[0].Phase != "idle" {
		t.Fatalf("crawlStates 应原样带出 1 个 idle，实际 %+v", st.CrawlStates)
	}

	// 采集中的源：phase=running → collecting，即使文件 mtime 是很久以前。
	old := time.Now().Add(-time.Hour)
	for _, p := range []string{f.path, f.path + "-wal"} {
		if _, err := os.Stat(p); err == nil {
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatalf("改 mtime 失败: %v", err)
			}
		}
	}
	st, fail = svc.IndexStatus()
	if fail != nil {
		t.Fatalf("取状态失败: %+v", fail)
	}
	if st.Collecting {
		t.Fatal("phase=idle 且 mtime 超过 120 秒时不应判定为 collecting")
	}

	f.exec(t, `UPDATE crawl_state SET phase = 'running' WHERE source_id = 'src1'`)
	st, fail = svc.IndexStatus()
	if fail != nil {
		t.Fatalf("取状态失败: %+v", fail)
	}
	if !st.Collecting || st.CrawlPhase != "running" || st.PhaseLabel != "正在采集" {
		t.Fatalf("phase=running 时应判定 collecting/running/正在采集，实际 collecting=%v phase=%q label=%q",
			st.Collecting, st.CrawlPhase, st.PhaseLabel)
	}
}

// TestResourcesCollectingOnlyWhenRunning 是 R-D2 的回归门禁。
//
// 真库（d1probe 副本）上一轮是撞 20 页上限停下的，phase=partial、库刚写完；
// 若 collecting 还看 mtime，界面就会一直挂着「正在采集」。这里刻意把库写得
// 非常新（刚建），只让 phase 决定结论。
func TestResourcesCollectingOnlyWhenRunning(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t)

	cases := []struct {
		phase     string
		collect   bool
		phaseOf   string
		wantLabel string
	}{
		{"partial", false, "partial", "上次撞页数上限，可继续"},
		{"done", false, "done", "已采集完成"},
		{"idle", false, "idle", "已采集完成"},
		{"msg_limit", false, "msg_limit", "上次撞条数上限，可继续"},
		{"permission", false, "permission", "权限不足"},
		{"error", false, "error", "采集出错"},
		{"running", true, "running", "正在采集"},
	}
	for _, c := range cases {
		f.exec(t, `UPDATE crawl_state SET phase = '`+c.phase+`' WHERE source_id = 'src1'`)
		st, fail := svc.IndexStatus()
		if fail != nil {
			t.Fatalf("phase=%s 取状态失败: %+v", c.phase, fail)
		}
		if st.Collecting != c.collect {
			t.Fatalf("phase=%s collecting=%v，期望 %v（mtime 不应参与判定）", c.phase, st.Collecting, c.collect)
		}
		if st.CrawlPhase != c.phaseOf {
			t.Fatalf("phase=%s crawlPhase=%q，期望 %q", c.phase, st.CrawlPhase, c.phaseOf)
		}
		if st.PhaseLabel != c.wantLabel {
			t.Fatalf("phase=%s phaseLabel=%q，期望 %q", c.phase, st.PhaseLabel, c.wantLabel)
		}
		if len(st.CrawlStates) != 1 || st.CrawlStates[0].Phase != c.phase {
			t.Fatalf("phase=%s crawlStates 应原样带出该 phase，实际 %+v", c.phase, st.CrawlStates)
		}
	}

	// 多源混跑：一个 running 就整体算「正在采集」，且逐源 phase 不被折叠掉。
	f.exec(t, `INSERT INTO crawl_state (source_id, phase, next_offset, scanned, parsed, resources, started_at, updated_at, note)
        VALUES ('src2', 'partial', 3898226, 10, 9, 5, ?, ?, '撞 20 页上限')`, testNow, testNow)
	f.exec(t, `UPDATE crawl_state SET phase = 'partial' WHERE source_id = 'src1'`)
	st, fail := svc.IndexStatus()
	if fail != nil {
		t.Fatalf("取状态失败: %+v", fail)
	}
	if st.Collecting {
		t.Fatal("两个源都不是 running 时不应判定 collecting")
	}
	if st.CrawlPhase != "partial" || st.PhaseLabel != "上次撞页数上限，可继续" {
		t.Fatalf("聚合应为 partial/可继续，实际 %q/%q", st.CrawlPhase, st.PhaseLabel)
	}
	if len(st.CrawlStates) != 2 {
		t.Fatalf("crawlStates 应带出 2 个源，实际 %+v", st.CrawlStates)
	}
	if st.CrawlStates[1].NextOffset != 3898226 || st.CrawlStates[1].Note != "撞 20 页上限" {
		t.Fatalf("crawlStates 应保留 nextOffset/note，实际 %+v", st.CrawlStates[1])
	}

	f.exec(t, `UPDATE crawl_state SET phase = 'running' WHERE source_id = 'src2'`)
	st, fail = svc.IndexStatus()
	if fail != nil {
		t.Fatalf("取状态失败: %+v", fail)
	}
	if !st.Collecting || st.CrawlPhase != "running" {
		t.Fatalf("有一个源 running 就应 collecting，实际 collecting=%v phase=%q", st.Collecting, st.CrawlPhase)
	}
}

// TestResourcesListPhotosAndHints 验证图片 tab 与线索 tab 的数据形状与翻页。
func TestResourcesListPhotosAndHints(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `INSERT INTO listing_hints (source_id, message_id, text, links_json, names_json, created_at)
        VALUES ('src1', 900, '本周清单：新剧三部', '["https://t.me/duanjuA/101"]', '["疯狂的办公室"]', ?)`,
		testLater)
	f.exec(t, `INSERT INTO listing_hints (source_id, message_id, text, links_json, names_json, created_at)
        VALUES ('src1', 901, '清单：旧剧', '[]', '[]', ?)`, testNow)

	svc := f.service(t)
	photos, fail := svc.ListPhotos(PhotoFilter{Limit: 10})
	if fail != nil {
		t.Fatalf("取图片失败: %+v", fail)
	}
	if len(photos.Items) != 1 || photos.Items[0].Name != "办公室写真" {
		t.Fatalf("图片列表不对: %+v", photos.Items)
	}
	if photos.TotalHint != 1 {
		t.Fatalf("图片 totalHint 应为 1，实际 %d", photos.TotalHint)
	}

	hints, fail := svc.ListHints(HintFilter{Limit: 1})
	if fail != nil {
		t.Fatalf("取线索失败: %+v", fail)
	}
	if len(hints.Items) != 1 || hints.NextCursor == "" {
		t.Fatalf("第一页线索不对: %+v", hints)
	}
	if hints.Items[0].SourceTitle != "短剧频道A" {
		t.Fatalf("线索应带来源频道名，实际 %q", hints.Items[0].SourceTitle)
	}
	if hints.Items[0].SourceLabel != "短剧频道A" {
		t.Fatalf("SourceLabel 应优先用频道名，实际 %q", hints.Items[0].SourceLabel)
	}
	if len(hints.Items[0].Links) != 1 {
		t.Fatalf("线索 links 应解析成数组，实际 %v", hints.Items[0].Links)
	}

	page2, fail := svc.ListHints(HintFilter{Limit: 1, Cursor: hints.NextCursor})
	if fail != nil {
		t.Fatalf("线索第二页失败: %+v", fail)
	}
	if len(page2.Items) != 1 || page2.Items[0].MessageID != 901 {
		t.Fatalf("线索第二页不对: %+v", page2.Items)
	}
	if page2.NextCursor != "" {
		t.Fatalf("线索末尾不该再给游标，实际 %q", page2.NextCursor)
	}

	filtered, fail := svc.ListHints(HintFilter{Q: "新剧", Limit: 10})
	if fail != nil {
		t.Fatalf("线索过滤失败: %+v", fail)
	}
	if len(filtered.Items) != 1 || filtered.TotalHint != 1 {
		t.Fatalf("线索 q 过滤不对: items=%d total=%d", len(filtered.Items), filtered.TotalHint)
	}
}

// TestResourcesCursorSortMismatch 验证切换排序却复用旧游标会被明确拒绝。
func TestResourcesCursorSortMismatch(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t)
	page, fail := svc.ListSeries(SeriesFilter{Limit: 1})
	if fail != nil {
		t.Fatalf("第一页失败: %+v", fail)
	}
	if _, fail = svc.ListSeries(SeriesFilter{Limit: 1, Sort: "count", Cursor: page.NextCursor}); fail == nil ||
		fail.Code != "invalid_argument" {
		t.Fatalf("换排序复用旧游标应被拒，实际 %+v", fail)
	}
}

func boolText(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// TestHintSourceLabelFallback 验证来源名兜底顺序 title → username → sourceId。
//
// 真库（d1probe 副本）里 source_channels.title 与 username 全是空串，
// 只认 title 会让线索页整列空白，所以这条兜底是被真实数据逼出来的。
func TestHintSourceLabelFallback(t *testing.T) {
	cases := []struct{ title, handle, id, want string }{
		{"短剧频道A", "duanjuA", "src1", "短剧频道A"},
		{"", "duanjuA", "src1", "duanjuA"},
		{"", "", "search:durov", "search:durov"},
	}
	for _, c := range cases {
		if got := hintSourceLabel(c.title, c.handle, c.id); got != c.want {
			t.Fatalf("hintSourceLabel(%q,%q,%q)=%q，期望 %q", c.title, c.handle, c.id, got, c.want)
		}
	}
}

// ---- 频道预热与 chat_id 兜底（2026-12-31 真机体验抓到的两个真缺陷） ----
//
// 缺陷 1（P0）：采集来的频道从来没在会话列表里打开过，peers 缓存没有 access_hash。
// 真采集库里 resource_sources.chat_id 有 2320 行为 0，于是点「下载本集」立刻
// 建任务并失败：「会话 ID 不能为空」。
//
// 缺陷 2：即便 chat_id 有值，没有 access_hash，resolvePeer 只能拿 AccessHash 0
// 去问服务端，被拒成「无法定位会话 -100…（not_found）」。
//
// 修法：查询层用 source_channels.chat_id 兜底；点播放/下载前用
// source_channels.access_hash 预热 peers 缓存。下面四条测试钉住这两条修法。

// fakeImporter 记录预热调用，按需返回错误（不连 Telegram）。
type fakeImporter struct {
	calls    [][2]int64
	err      error
	warm     map[int64]bool
	warmErr  error
	warmArgs []int64
}

func (f *fakeImporter) ImportChannelPeer(_ context.Context, channelID, accessHash int64) error {
	f.calls = append(f.calls, [2]int64{channelID, accessHash})
	return f.err
}

func (f *fakeImporter) WarmChannels(_ context.Context, chatIDs []int64,
	_ map[int64]string) (map[int64]bool, error) {
	f.warmArgs = chatIDs
	return f.warm, f.warmErr
}

// errFakePeer 是测试用的预热失败错误。
var errFakePeer = errors.New("假失败：频道已失效")

// TestSeriesChatIDFallsBackToSourceChannel：resource_sources.chat_id 全为 0 时，
// GetSeries / ListPhotos 必须回落到 source_channels.chat_id，而不是把 0 交给前端。
func TestSeriesChatIDFallsBackToSourceChannel(t *testing.T) {
	f := newFixture(t)
	// 复现真库形态：资源侧的 chat_id 是 0，只有来源侧有真值。
	f.exec(t, `UPDATE resource_sources SET chat_id = 0`)

	svc := f.service(t)
	detail, fail := svc.GetSeries(f.series["疯狂的办公室"])
	if fail != nil {
		t.Fatalf("GetSeries 失败: %+v", fail)
	}
	if len(detail.Episodes) == 0 {
		t.Fatal("没有取到剧集")
	}
	for _, ep := range detail.Episodes {
		if ep.ChatID != -1001 {
			t.Fatalf("第 %d 集的 chatId=%d，期望从 source_channels 兜底成 -1001",
				ep.Episode, ep.ChatID)
		}
	}

	photos, pfail := svc.ListPhotos(PhotoFilter{})
	if pfail != nil {
		t.Fatalf("ListPhotos 失败: %+v", pfail)
	}
	if len(photos.Items) == 0 {
		t.Fatal("没有取到图片")
	}
	for _, it := range photos.Items {
		if it.ChatID != -1001 {
			t.Fatalf("图片 %s 的 chatId=%d，期望 -1001", it.Name, it.ChatID)
		}
	}
}

// TestPreparePeersUsesAccessHashFromIndex：库里有 access_hash 时必须原样交给
// importer，并且同一个频道只调用一次（多个资源指向同一频道）。
func TestPreparePeersUsesAccessHashFromIndex(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `UPDATE source_channels SET access_hash = -5555 WHERE id = 'src1'`)

	imp := &fakeImporter{}
	svc := NewResourcesService(f.dir, imp)
	svc.busyTimeoutMS = 300
	t.Cleanup(func() { _ = svc.Close() })

	got, fail := svc.PreparePeers([]int64{-1001, -1001, 0})
	if fail != nil {
		t.Fatalf("PreparePeers 失败: %+v", fail)
	}
	if got.Ready != 1 || got.Missing != 0 || got.Failed != 0 {
		t.Fatalf("结果 %+v，期望 ready=1 missing=0 failed=0", got)
	}
	if len(imp.calls) != 1 {
		t.Fatalf("importer 被调用 %d 次，期望 1 次（同一频道去重）", len(imp.calls))
	}
	if len(got.ReadyIds) != 1 || got.ReadyIds[0] != -1001 {
		t.Fatalf("ReadyIds=%v，期望 [-1001]（前端靠它记「已就绪」）", got.ReadyIds)
	}
	if imp.calls[0] != [2]int64{-1001, -5555} {
		t.Fatalf("importer 收到 %v，期望 [-1001 -5555]", imp.calls[0])
	}
}

// TestPreparePeersWarmsWhenHashMissing：真采集库里 access_hash 实测全是 0，
// 这时要转去 WarmChannels（当前账号对话列表 / 公开用户名），不能直接判失败；
// warm 拿到的频道要算 ready 并带上 ReadyIds。
func TestPreparePeersWarmsWhenHashMissing(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `UPDATE source_channels SET access_hash = 0 WHERE id = 'src1'`)

	imp := &fakeImporter{warm: map[int64]bool{-1001: true}}
	svc := NewResourcesService(f.dir, imp)
	svc.busyTimeoutMS = 300
	t.Cleanup(func() { _ = svc.Close() })

	got, fail := svc.PreparePeers([]int64{-1001})
	if fail != nil {
		t.Fatalf("PreparePeers 失败: %+v", fail)
	}
	if got.Ready != 1 || got.Failed != 0 {
		t.Fatalf("结果 %+v，期望 ready=1 failed=0", got)
	}
	if len(imp.warmArgs) != 1 || imp.warmArgs[0] != -1001 {
		t.Fatalf("WarmChannels 收到 %v，期望 [-1001]", imp.warmArgs)
	}
	if len(imp.calls) != 0 {
		t.Fatalf("没有 hash 时不该走 ImportChannelPeer，实际 %d 次", len(imp.calls))
	}
	if len(got.ReadyIds) != 1 || got.ReadyIds[0] != -1001 {
		t.Fatalf("ReadyIds=%v，期望 [-1001]", got.ReadyIds)
	}
}

// TestPreparePeersReportsUngettableChannel：两条路都拿不到时要如实说「尚未加入」，
// 不能假装成功（否则前端直接去播放，然后弹 not_found）。
func TestPreparePeersReportsUngettableChannel(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `UPDATE source_channels SET access_hash = 0 WHERE id = 'src1'`)

	imp := &fakeImporter{warm: map[int64]bool{}}
	svc := NewResourcesService(f.dir, imp)
	svc.busyTimeoutMS = 300
	t.Cleanup(func() { _ = svc.Close() })

	got, fail := svc.PreparePeers([]int64{-1001})
	if fail != nil {
		t.Fatalf("PreparePeers 不该整体失败: %+v", fail)
	}
	if got.Failed != 1 || got.Ready != 0 {
		t.Fatalf("结果 %+v，期望 failed=1 ready=0", got)
	}
	if len(got.Notes) == 0 || !strings.Contains(got.Notes[0], "尚未加入") {
		t.Fatalf("说明里要写清「尚未加入」: %v", got.Notes)
	}
}

// TestPreparePeersFallsBackToWarmOnImportError：库里带了 hash 但注入失败（多为
// 频道已失效、hash 过期）时，要转 WarmChannels 再试一次，不能直接判死。
func TestPreparePeersFallsBackToWarmOnImportError(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `UPDATE source_channels SET access_hash = -5555 WHERE id = 'src1'`)

	imp := &fakeImporter{err: errFakePeer, warm: map[int64]bool{-1001: true}}
	svc := NewResourcesService(f.dir, imp)
	svc.busyTimeoutMS = 300
	t.Cleanup(func() { _ = svc.Close() })

	got, fail := svc.PreparePeers([]int64{-1001})
	if fail != nil {
		t.Fatalf("PreparePeers 不该整体失败: %+v", fail)
	}
	if got.Ready != 1 || got.Failed != 0 {
		t.Fatalf("结果 %+v，期望 ready=1 failed=0（Import 失败后由 Warm 兜住）", got)
	}
	if len(imp.warmArgs) != 1 || imp.warmArgs[0] != -1001 {
		t.Fatalf("Import 失败后没转 WarmChannels：%v", imp.warmArgs)
	}
}

// TestConcurrentStatusAndListShareConnectionPool 守住连接池不能被设成单连接。
//
// 真机复现（2026-12-31）：状态条开始读库内 seen_at 之后，页面加载时
// 「状态条 + 剧集列表」两个请求并发，单连接池把它们排成串行队列，列表取连接
// 超时，界面直接报「开启只读事务失败：context deadline exceeded」。
// 这里就在并发下压一遍：只要连接池够用，两边都必须拿到结果。
func TestConcurrentStatusAndListShareConnectionPool(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t)

	// 精确门禁：单连接就是病根，先把这个参数钉住，别让后人再改回 1。
	db, fail := svc.conn()
	if fail != nil {
		t.Fatalf("打开只读连接失败: %+v", fail)
	}
	if got := db.Stats().MaxOpenConnections; got < 2 {
		t.Fatalf("只读连接池只有 %d 个连接：状态条与列表并发时会互相等连接", got)
	}

	const workers = 8
	errs := make(chan string, workers*2)
	for i := 0; i < workers; i++ {
		go func() {
			if _, fail := svc.IndexStatus(); fail != nil {
				errs <- "IndexStatus: " + fail.Message
				return
			}
			errs <- ""
		}()
		go func() {
			if _, fail := svc.ListSeries(SeriesFilter{Limit: 20}); fail != nil {
				errs <- "ListSeries: " + fail.Message
				return
			}
			errs <- ""
		}()
	}
	for i := 0; i < workers*2; i++ {
		if msg := <-errs; msg != "" {
			t.Fatalf("并发查询失败（连接池被串行化）: %s", msg)
		}
	}
}
// ── 在线搜索（Phase E）──────────────────────────────────────────────────────

// TestResourcesSearchValidatesRequest 验证参数在进网络之前就被拦下来。
func TestResourcesSearchValidatesRequest(t *testing.T) {
	f := newFixture(t)
	svc := NewResourcesServiceWithSearch(f.dir, nil, func(ctx context.Context, indexPath string, req ResourceSearchRequest) (ResourceSearchReport, error) {
		t.Fatal("参数非法时不该调用搜索实现")
		return ResourceSearchReport{}, nil
	})
	t.Cleanup(func() { _ = svc.Close() })

	if _, fail := svc.Search(ResourceSearchRequest{Query: "   "}); fail == nil ||
		fail.Code != string(apperr.CodeInvalidArgument) {
		t.Fatalf("空关键词应报 invalid_argument，实际 %+v", fail)
	}
	if _, fail := svc.Search(ResourceSearchRequest{Query: "短剧", Scope: "bogus"}); fail == nil ||
		fail.Code != string(apperr.CodeInvalidArgument) {
		t.Fatalf("非法 scope 应报 invalid_argument，实际 %+v", fail)
	}
}

// TestResourcesSearchWithoutSearcher 验证没注入实现时明确报错，不假装成功。
func TestResourcesSearchWithoutSearcher(t *testing.T) {
	f := newFixture(t)
	svc := NewResourcesService(f.dir)
	t.Cleanup(func() { _ = svc.Close() })

	_, fail := svc.Search(ResourceSearchRequest{Query: "短剧"})
	if fail == nil || fail.Code != string(CodeIndexFailed) {
		t.Fatalf("未接入时应报 index_failed，实际 %+v", fail)
	}
	if !strings.Contains(fail.Message, "未接入") {
		t.Fatalf("错误文案应说明未接入，实际 %q", fail.Message)
	}
}

// TestResourcesSearchPassesNormalizedRequest 验证 scope/pages 归一化后交给实现，
// 并且搜索结束后长驻只读连接被丢掉（下一次查询会重新打开，拿到搜索后的数据）。
func TestResourcesSearchPassesNormalizedRequest(t *testing.T) {
	f := newFixture(t)
	var got ResourceSearchRequest
	var gotPath string
	svc := NewResourcesServiceWithSearch(f.dir, nil,
		func(ctx context.Context, indexPath string, req ResourceSearchRequest) (ResourceSearchReport, error) {
			got, gotPath = req, indexPath
			return ResourceSearchReport{Query: req.Query, Scope: req.Scope, Channels: 2, Scanned: 10, Resources: 7}, nil
		})
	t.Cleanup(func() { _ = svc.Close() })

	// 先查一次状态，让只读连接真的建立起来。
	if _, fail := svc.IndexStatus(); fail != nil {
		t.Fatalf("前置状态查询失败: %+v", fail)
	}

	rep, fail := svc.Search(ResourceSearchRequest{Query: " 短剧 ", Scope: " ALL ", Pages: 99})
	if fail != nil {
		t.Fatalf("搜索失败: %+v", fail)
	}
	if rep.Resources != 7 || rep.Channels != 2 {
		t.Fatalf("摘要没透传：%+v", rep)
	}
	if got.Query != "短剧" || got.Scope != "all" || got.Pages != 20 {
		t.Fatalf("入参没归一化：%+v", got)
	}
	if gotPath == "" || !strings.HasSuffix(filepath.ToSlash(gotPath), "search_index.db") {
		t.Fatalf("应把索引库路径交给实现，实际 %q", gotPath)
	}

	// 搜索之后仍能正常查状态（说明连接被关掉又重建，不是拿着旧快照）。
	if _, fail := svc.IndexStatus(); fail != nil {
		t.Fatalf("搜索后状态查询失败: %+v", fail)
	}
}

// ── 关键词宽松匹配（标点差异不再导致「搜不到」）────────────────────────────

// TestResourcesKeywordIgnoresPunctuation 守住真机报障（2027-01-02）：
//
// 库里真实剧名是「橙•琼明神女录」（中间带间隔号），用户在关键词框手打
// 「橙琼明神女录」→ 只做原样子串匹配时 0 条，界面显示「没有匹配的剧」。
// 数据一直在库里（series id=2075），错的是匹配口径。
//
// 这里用真实写入路径（UpsertResource）造带标点的剧集/图片/线索各一条，断言：
//  1. 不带标点的关键词能搜到带标点的（剧集/图片/线索三个列表）；
//  2. 带上标点照样能搜到（原样子串这条路不能被改坏）；
//  3. 无关关键词仍然是 0（宽松匹配不能退化成「全都命中」）；
//  4. 关键词全是标点时也不许把整库捞出来。
func TestResourcesKeywordIgnoresPunctuation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	st := f.store(t)

	writeRes := func(doc int64, msg int, title, name, kind, mime string) {
		t.Helper()
		if _, err := st.UpsertResource(ctx, searchindex.Resource{
			ContentKey:     searchindex.ContentKeyDoc(doc),
			DocumentID:     doc,
			Title:          title,
			NormTitle:      searchindex.NormalizeTitle(title),
			Kind:           kind,
			Size:           1000,
			Mime:           mime,
			DownloadStatus: searchindex.DlNone,
		}, []searchindex.ResourceSource{{
			SourceID:   "src1",
			ChatID:     -1001,
			MessageID:  msg,
			DocumentID: doc,
			Size:       1000,
			Name:       name,
			SeenAt:     testLater,
		}}); err != nil {
			t.Fatalf("写资源 %s 失败: %v", name, err)
		}
	}
	// 真机那条剧名的形状：间隔号 • 夹在名字中间。
	writeRes(9101, 501, "橙•琼明神女录", "橙•琼明神女录 第1集上半部分.mp4", "video", "video/mp4")
	// 井号后面跟频道标签：另一种常见写法。
	writeRes(9102, 502, "琼明神女录 #黄果短剧", "琼明神女录-第2集.mp4", "video", "video/mp4")
	writeRes(9103, 503, "橙•琼明神女录 海报", "橙•琼明神女录-海报.jpg", "photo", "image/jpeg")

	f.exec(t, `INSERT INTO listing_hints (source_id, message_id, text, links_json, names_json, created_at)
        VALUES ('src1', 950, '橙•琼明神女录 EP3 已更新', '[]', '[]', ?)`, testLater)

	if err := st.Close(); err != nil {
		t.Fatalf("关闭造数连接失败: %v", err)
	}

	svc := f.service(t)

	seriesCases := []struct {
		q    string
		want int
		why  string
	}{
		{"橙琼明神女录", 1, "不带间隔号要能搜到「橙•琼明神女录」"},
		{"橙•琼明神女录", 1, "带间隔号的原样写法不能被改坏"},
		{"琼明神女录", 2, "宽松匹配要能同时命中「琼明神女录 #黄果短剧」"},
		{"橙 琼明", 1, "空格也是标点，折叠后同样命中"},
		{"量子力学", 0, "无关关键词必须仍为 0"},
		{"•••", 0, "全是标点的关键词不能把整库捞出来"},
	}
	for _, c := range seriesCases {
		page, fail := svc.ListSeries(SeriesFilter{Q: c.q, Limit: 20})
		if fail != nil {
			t.Fatalf("剧集 q=%q 查询失败: %+v", c.q, fail)
		}
		if len(page.Items) != c.want || int(page.TotalHint) != c.want {
			t.Fatalf("剧集 q=%q items=%d totalHint=%d，期望 %d（%s）",
				c.q, len(page.Items), page.TotalHint, c.want, c.why)
		}
	}

	photos, fail := svc.ListPhotos(PhotoFilter{Q: "橙琼明神女录", Limit: 20})
	if fail != nil {
		t.Fatalf("图片查询失败: %+v", fail)
	}
	if len(photos.Items) != 1 || photos.Items[0].Name != "橙•琼明神女录 海报" {
		t.Fatalf("图片 q=橙琼明神女录 应命中带间隔号的那张，实际 %+v", photos.Items)
	}

	hints, fail := svc.ListHints(HintFilter{Q: "橙琼明神女录", Limit: 20})
	if fail != nil {
		t.Fatalf("线索查询失败: %+v", fail)
	}
	if len(hints.Items) != 1 {
		t.Fatalf("线索 q=橙琼明神女录 应命中「橙•琼明神女录 EP3」，实际 %d 条", len(hints.Items))
	}

	// 宽松键本身的折叠规则：标点/空白/大小写都要归一，字母数字和汉字留着。
	if got := looseQuery(" 橙•琼明-神女录_EP3 #黄果 "); got != "橙琼明神女录ep3黄果" {
		t.Fatalf("looseQuery 折叠不对：%q", got)
	}
}

// ── 线索展开（把文本清单里的链接取回成真实资源）──────────────────────────

// TestResourcesExpandHintReadsLinksAndReports 守住线索展开这条链路的三个要点：
//  1. 链接是从库里那条线索真实读出来的（不是前端传进来的，前端只给定位）；
//  2. 取不回来的链接要原样回传（界面要逐条显示原因，不能只说「部分失败」）；
//  3. 没接入实现 / 线索不在库里 / 线索里没有链接，三种情况必须分别是
//     INDEX_FAILED、not_found、invalid_argument，不能都当成功返回 0。
func TestResourcesExpandHintReadsLinksAndReports(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `INSERT INTO listing_hints (source_id, message_id, text, links_json, names_json, created_at)
        VALUES ('src1', 960, '清单：橙•琼明神女录', '["https://t.me/abc/11","https://t.me/abc/12"]', '[]', ?)`,
		testLater)
	// 没有链接的线索（纯文本）。
	f.exec(t, `INSERT INTO listing_hints (source_id, message_id, text, links_json, names_json, created_at)
        VALUES ('src1', 961, '本周无链接清单', '[]', '[]', ?)`, testNow)

	// 未接入实现：必须明确报错，不能假装「取回 0 条」。
	svcNoFn := f.service(t)
	if _, fail := svcNoFn.ExpandHint("src1", 960); fail == nil || fail.Code != string(CodeIndexFailed) {
		t.Fatalf("未接入时应报 INDEX_FAILED，实际 %+v", fail)
	}

	svc := f.service(t)
	var gotLinks []string
	svc.SetHintExpander(func(ctx context.Context, indexPath string, links []string) (HintExpandReport, error) {
		gotLinks = links
		if !strings.HasSuffix(filepath.ToSlash(indexPath), "search_index.db") {
			t.Errorf("应把索引库路径交给实现，实际 %q", indexPath)
		}
		return HintExpandReport{
			Links:     len(links),
			Fetched:   1,
			Channels:  1,
			Resources: 1,
			Inserted:  1,
			Failed: []HintLinkFailure{
				{Link: "https://t.me/abc/12", Reason: "取消息失败：消息不存在"},
			},
		}, nil
	})

	rep, fail := svc.ExpandHint("src1", 960)
	if fail != nil {
		t.Fatalf("展开线索失败: %+v", fail)
	}
	if len(gotLinks) != 2 || gotLinks[0] != "https://t.me/abc/11" {
		t.Fatalf("应该把库里的两条链接原样交给实现，实际 %v", gotLinks)
	}
	if rep.SourceID != "src1" || rep.MessageID != 960 {
		t.Fatalf("回执要带定位，实际 %+v", rep)
	}
	if rep.Inserted != 1 || rep.Fetched != 1 || rep.Channels != 1 {
		t.Fatalf("计数没透传：%+v", rep)
	}
	if len(rep.Failed) != 1 || rep.Failed[0].Link != "https://t.me/abc/12" {
		t.Fatalf("取不回来的链接要原样回传，实际 %+v", rep.Failed)
	}

	// 线索不在库里：报 not_found，而不是「0 条成功」。
	if _, fail := svc.ExpandHint("src1", 999999); fail == nil ||
		fail.Code != string(apperr.CodeNotFound) {
		t.Fatalf("线索不存在应报 not_found，实际 %+v", fail)
	}
	// 线索里没有链接：报 invalid_argument 并说明原因。
	if _, fail := svc.ExpandHint("src1", 961); fail == nil ||
		fail.Code != string(apperr.CodeInvalidArgument) {
		t.Fatalf("没有链接应报 invalid_argument，实际 %+v", fail)
	}
	// 定位参数不完整：先拦下来，不去碰库。
	if _, fail := svc.ExpandHint("", 0); fail == nil ||
		fail.Code != string(apperr.CodeInvalidArgument) {
		t.Fatalf("空定位应报 invalid_argument，实际 %+v", fail)
	}
}

// TestResourcesSearchAutoExpandsHintLinks 钉住「搜索剧集时直接把清单内容拿过来」：
// 搜索成功后，本服务要自己按关键词捞相关线索里的链接交给展开实现，并把展开的
// 新增数并进报告——不再要求用户先去线索 tab 手动点「取回链接」。
func TestResourcesSearchAutoExpandsHintLinks(t *testing.T) {
	f := newFixture(t)
	// 线索正文写的是带间隔号的「橙•琼明神女录」，用户搜不带标点的写法也要命中。
	f.exec(t, `INSERT INTO listing_hints (source_id, message_id, text, links_json, names_json, created_at)
        VALUES ('src1', 970, '清单：橙•琼明神女录 EP1-EP3', ?, '[]', ?)`,
		`["https://t.me/abc/21","https://t.me/abc/22"]`, testLater)
	// 另一条同关键词线索，含一条重复链接（去重后仍只展开一次）。
	f.exec(t, `INSERT INTO listing_hints (source_id, message_id, text, links_json, names_json, created_at)
        VALUES ('src1', 971, '橙•琼明神女录 合集', ?, '[]', ?)`,
		`["https://t.me/abc/22","https://t.me/abc/23"]`, testNow)

	svc := NewResourcesServiceWithSearch(f.dir, nil,
		func(ctx context.Context, indexPath string, req ResourceSearchRequest) (ResourceSearchReport, error) {
			return ResourceSearchReport{
				Query: req.Query, Scope: req.Scope, Channels: 3, Scanned: 16,
				Resources: 5, Inserted: 1,
			}, nil
		})
	t.Cleanup(func() { _ = svc.Close() })

	var gotLinks []string
	calls := 0
	svc.SetHintExpander(func(ctx context.Context, indexPath string, links []string) (HintExpandReport, error) {
		calls++
		gotLinks = links
		if !strings.HasSuffix(filepath.ToSlash(indexPath), "search_index.db") {
			t.Errorf("应把索引库路径交给展开实现，实际 %q", indexPath)
		}
		return HintExpandReport{
			Links:     len(links),
			Fetched:   len(links),
			Channels:  2,
			Resources: len(links),
			Inserted:  3,
			Failed: []HintLinkFailure{
				{Link: "https://t.me/abc/23", Reason: "取消息失败：频道不可访问"},
			},
		}, nil
	})

	rep, fail := svc.Search(ResourceSearchRequest{Query: "橙琼明神女录", Scope: "channels"})
	if fail != nil {
		t.Fatalf("搜索失败: %+v", fail)
	}
	if calls != 1 {
		t.Fatalf("搜索后应当自动展开一次，实际调用 %d 次", calls)
	}
	// 三条不重复的链接（取 970 与 971 两条线索，重复的 abc/22 只算一次）。
	// 顺序不钉：线索行按 created_at 排，这里是同一轮写入，先后不影响「都取到了」。
	want := map[string]bool{
		"https://t.me/abc/21": true,
		"https://t.me/abc/22": true,
		"https://t.me/abc/23": true,
	}
	if len(gotLinks) != len(want) {
		t.Fatalf("应把命中的线索链接去重后交给实现，实际 %v（期望 %v）", gotLinks, want)
	}
	for _, l := range gotLinks {
		if !want[l] {
			t.Fatalf("出现了不该展开的链接 %q（整批 %v）", l, gotLinks)
		}
	}
	if rep.ExpandedLinks != 3 || rep.ExpandedInserted != 3 || rep.ExpandedFetched != 3 {
		t.Fatalf("展开计数没回填：%+v", rep)
	}
	// 搜索本身新增 1 条 + 展开新增 3 条：界面上的「新增资源」要含展开来的。
	if rep.Inserted != 4 {
		t.Fatalf("新增资源应合并搜索与展开，实际 %d 期望 4", rep.Inserted)
	}
	if len(rep.ExpandFailed) != 1 || rep.ExpandFailed[0].Link != "https://t.me/abc/23" {
		t.Fatalf("取不回来的链接要原样回传，实际 %+v", rep.ExpandFailed)
	}
	if rep.ExpandError != "" {
		t.Fatalf("成功时不该有 expandError，实际 %q", rep.ExpandError)
	}

	// 无关关键词：库里没有匹配线索，不能凭空调用展开实现。
	before := calls
	rep2, fail := svc.Search(ResourceSearchRequest{Query: "完全不存在的关键词XYZ", Scope: "channels"})
	if fail != nil {
		t.Fatalf("第二次搜索失败: %+v", fail)
	}
	if calls != before {
		t.Fatalf("没有相关线索时不该调用展开实现，实际多调用 %d 次", calls-before)
	}
	if rep2.ExpandedLinks != 0 || rep2.ExpandSkipped != 0 {
		t.Fatalf("没有相关线索时展开计数应为 0，实际 %+v", rep2)
	}
}

// TestResourcesSearchAutoExpandLinksCapped 验证预算上限：链接超过上限时只展开前 N 条，
// 并把没展开的条数如实报出来（不假装全展开了）。
func TestResourcesSearchAutoExpandLinksCapped(t *testing.T) {
	f := newFixture(t)
	links := make([]string, 0, hintAutoExpandLinks+3)
	for i := 0; i < hintAutoExpandLinks+3; i++ {
		links = append(links, "https://t.me/cap/"+strconv.Itoa(i+1))
	}
	raw, err := json.Marshal(links)
	if err != nil {
		t.Fatalf("拼链接失败: %v", err)
	}
	f.exec(t, `INSERT INTO listing_hints (source_id, message_id, text, links_json, names_json, created_at)
        VALUES ('src1', 980, '上限测试清单 01.mp4', ?, '[]', ?)`,
		string(raw), testLater)

	svc := NewResourcesServiceWithSearch(f.dir, nil,
		func(ctx context.Context, indexPath string, req ResourceSearchRequest) (ResourceSearchReport, error) {
			return ResourceSearchReport{Query: req.Query, Scope: req.Scope, Channels: 1, Scanned: 1}, nil
		})
	t.Cleanup(func() { _ = svc.Close() })
	var got int
	svc.SetHintExpander(func(ctx context.Context, indexPath string, links []string) (HintExpandReport, error) {
		got = len(links)
		return HintExpandReport{Links: len(links)}, nil
	})

	rep, fail := svc.Search(ResourceSearchRequest{Query: "上限测试清单", Scope: "channels"})
	if fail != nil {
		t.Fatalf("搜索失败: %+v", fail)
	}
	if got != hintAutoExpandLinks {
		t.Fatalf("最多只该展开 %d 条，实际 %d", hintAutoExpandLinks, got)
	}
	if rep.ExpandSkipped != 3 {
		t.Fatalf("超出上限的条数要如实报出，实际 %d 期望 3", rep.ExpandSkipped)
	}
}
