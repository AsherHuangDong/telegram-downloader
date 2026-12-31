package searchindex

// D1 剧集归类测试：series / series_resources 的聚合、集号来源、推测集号的边界。
//
// 三条要守住的事实（对照外部评审的三条原则）：
//  1. 写库只在事务里（页事务 / Store.UpsertResource 事务）；这里有一条回滚证据。
//  2. guessed=1 的集号**不得**参与业务：EstablishedEpisodes 永远看不到它。
//  3. 季单独成条、图片不进 series。

import (
	"context"
	"testing"
)

// addNamedResource 走 Store.UpsertResource 这条写路径建一条资源（同时写剧集归属）。
func addNamedResource(t *testing.T, s *Store, sourceID string, msgID int, name string) string {
	t.Helper()
	res, err := s.UpsertResource(context.Background(),
		Resource{Title: name, Kind: "video"},
		[]ResourceSource{{SourceID: sourceID, MessageID: msgID, Name: name}})
	if err != nil {
		t.Fatalf("UpsertResource(%q): %v", name, err)
	}
	return res.ResourceID
}

// countSeries 数 series / series_resources 的行数。
func countSeries(t *testing.T, s *Store) (int, int) {
	t.Helper()
	st, err := s.SeriesStats(context.Background())
	if err != nil {
		t.Fatalf("SeriesStats: %v", err)
	}
	return st.Series, st.SeriesResources
}

// srRow 是 series_resources 的一行（测试断言用）。
type srRow struct {
	episode int
	source  string
	guessed int
	conf    float64
	batchID string
	resID   string
}

// seriesRows 读出某部剧的全部归属行，按 (guessed, episode, resource_id) 排序。
func seriesRows(t *testing.T, s *Store, seriesID int64) []srRow {
	t.Helper()
	rows, err := s.DB().QueryContext(context.Background(), `
SELECT resource_id, episode_number, episode_source, guessed, confidence, release_batch_id
  FROM series_resources WHERE series_id = ?
 ORDER BY guessed, episode_number, resource_id`, seriesID)
	if err != nil {
		t.Fatalf("读 series_resources: %v", err)
	}
	defer rows.Close()
	var out []srRow
	for rows.Next() {
		var r srRow
		if err := rows.Scan(&r.resID, &r.episode, &r.source, &r.guessed, &r.conf, &r.batchID); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

// 同剧 3 条真实集号 + 2 条无集号：真实行 guessed=0，推测行 guessed=1 且序号接续；
// 换一个真实集号锚点之后（第二批）编号从头起，不许跨批接续。
func TestSeriesRealEpisodesAndSequenceGuesses(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	src := newSource(t, s, 3001)

	addNamedResource(t, s, src, 10, "合租的夏天1.mp4")
	addNamedResource(t, s, src, 20, "合租的夏天2.mp4")
	addNamedResource(t, s, src, 30, "合租的夏天3.mp4")
	addNamedResource(t, s, src, 40, "合租的夏天.mp4")
	addNamedResource(t, s, src, 41, "合租的夏天.mp4")
	// 第二批：新锚点（第 4 集）之后再来一条无集号的。
	addNamedResource(t, s, src, 60, "合租的夏天4.mp4")
	addNamedResource(t, s, src, 70, "合租的夏天.mp4")

	series, srs := countSeries(t, s)
	if series != 1 || srs != 7 {
		t.Fatalf("series=%d seriesResources=%d，want 1 / 7", series, srs)
	}
	id := mustSeriesID(t, s, NormalizeTitle("合租的夏天"))

	var (
		guessedCount int
		realEpisodes []int
	)
	all := seriesRows(t, s, id)
	for _, r := range all {
		if r.guessed == 1 {
			guessedCount++
		} else {
			realEpisodes = append(realEpisodes, r.episode)
		}
	}

	if guessedCount != 3 {
		t.Fatalf("guessed 行数 = %d, want 3（40、41、70 三条无集号）", guessedCount)
	}
	if len(realEpisodes) != 4 {
		t.Fatalf("真实集号行 = %d 行，want 4：%v", len(realEpisodes), realEpisodes)
	}

	eps, err := s.EstablishedEpisodes(ctx, id)
	if err != nil {
		t.Fatalf("EstablishedEpisodes: %v", err)
	}
	if len(eps) != 4 || eps[0] != 1 || eps[1] != 2 || eps[2] != 3 || eps[3] != 4 {
		t.Fatalf("EstablishedEpisodes = %v，want [1 2 3 4]", eps)
	}

	// 推测号：同段内接续 1,2；换锚点后从 1 重起（不许接成 3）。
	var guessed []srRow
	for _, r := range all {
		if r.guessed == 1 {
			guessed = append(guessed, r)
		}
	}
	if len(guessed) != 3 {
		t.Fatalf("guessed 行 = %d, want 3", len(guessed))
	}
	// 按 message_id 取回三条猜测行对应的 msgID，便于断言具体号。
	getMsg := func(resID string) int {
		var m int
		if err := s.DB().QueryRowContext(ctx,
			`SELECT message_id FROM resource_sources WHERE resource_id = ? ORDER BY message_id LIMIT 1`,
			resID).Scan(&m); err != nil {
			t.Fatalf("读 msgID: %v", err)
		}
		return m
	}
	gen := map[int]srRow{}
	for _, r := range guessed {
		gen[getMsg(r.resID)] = r
	}
	if gen[40].episode != 1 || gen[41].episode != 2 {
		t.Fatalf("同段内推测号应接续 1,2，实际 40→%d 41→%d", gen[40].episode, gen[41].episode)
	}
	if gen[70].episode != 1 {
		t.Fatalf("第二批的推测号必须从 1 重起（不许跨批接续），实际 %d", gen[70].episode)
	}
	if gen[40].source != EpisodeSourceSequence || gen[40].conf != confidenceGuess {
		t.Fatalf("推测行的来源/置信度 = %q/%v，want %q/%v",
			gen[40].source, gen[40].conf, EpisodeSourceSequence, confidenceGuess)
	}
	if gen[40].batchID == "" || gen[40].batchID != gen[41].batchID {
		t.Fatalf("同段应共享 release_batch_id，实际 %q / %q", gen[40].batchID, gen[41].batchID)
	}
	if gen[70].batchID == gen[40].batchID {
		t.Fatalf("不同锚点段必须有不同的 release_batch_id")
	}

	// 聚合列：resource_count=7、episode_count=4（只数真实集号）。
	var rc, ec int
	if err := s.DB().QueryRowContext(ctx,
		`SELECT resource_count, episode_count FROM series WHERE id = ?`, id).Scan(&rc, &ec); err != nil {
		t.Fatalf("读 series 聚合: %v", err)
	}
	if rc != 7 || ec != 4 {
		t.Fatalf("series.resource_count=%d episode_count=%d，want 7 / 4（推测号不计入集数）", rc, ec)
	}
}

// 重复采集同一页：行数不变、集号判定不变（幂等）。
func TestSeriesRequeueIsIdempotent(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 3002)

	addNamedResource(t, s, src, 10, "合租的夏天1.mp4")
	addNamedResource(t, s, src, 20, "合租的夏天.mp4")
	series, srs := countSeries(t, s)
	if series != 1 || srs != 2 {
		t.Fatalf("首轮 series=%d sr=%d，want 1 / 2", series, srs)
	}

	addNamedResource(t, s, src, 10, "合租的夏天1.mp4")
	addNamedResource(t, s, src, 20, "合租的夏天.mp4")
	series2, srs2 := countSeries(t, s)
	if series2 != series || srs2 != srs {
		t.Fatalf("重采后行数变化: %d/%d -> %d/%d", series, srs, series2, srs2)
	}
	id := mustSeriesID(t, s, NormalizeTitle("合租的夏天"))
	if eps, err := s.EstablishedEpisodes(context.Background(), id); err != nil || len(eps) != 1 || eps[0] != 1 {
		t.Fatalf("重采后真实集号 = %v err=%v，want [1]", eps, err)
	}
}

// 推测 → 真实：同一份内容（同 content_key）后来拿到了集号，必须单向升级，不得继续 guessed。
func TestSeriesGuessedUpgradesToEstablished(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	src := newSource(t, s, 3003)

	res, err := s.UpsertResource(ctx,
		Resource{Title: "合租的夏天.mp4", Kind: "video", ContentKey: "doc:9001"},
		[]ResourceSource{{SourceID: src, MessageID: 10, Name: "合租的夏天.mp4", DocumentID: 9001}})
	if err != nil {
		t.Fatalf("首次 UpsertResource: %v", err)
	}
	id := mustSeriesID(t, s, NormalizeTitle("合租的夏天"))
	var guessed, ep int
	if err := s.DB().QueryRowContext(ctx,
		`SELECT guessed, episode_number FROM series_resources WHERE series_id = ? AND resource_id = ?`,
		id, res.ResourceID).Scan(&guessed, &ep); err != nil {
		t.Fatalf("读首轮归属: %v", err)
	}
	if guessed != 1 || ep != 1 {
		t.Fatalf("首轮应为推测 1 集，实际 guessed=%d ep=%d", guessed, ep)
	}

	// 同一 content_key 再来一次，这次文件名带集号 → 同一个 resource id。
	if _, err := s.UpsertResource(ctx,
		Resource{Title: "合租的夏天6.mp4", Kind: "video", ContentKey: "doc:9001"},
		[]ResourceSource{{SourceID: src, MessageID: 11, Name: "合租的夏天6.mp4", DocumentID: 9001}}); err != nil {
		t.Fatalf("二次 UpsertResource: %v", err)
	}
	if err := s.DB().QueryRowContext(ctx,
		`SELECT guessed, episode_number, episode_source FROM series_resources WHERE series_id = ? AND resource_id = ?`,
		id, res.ResourceID).Scan(&guessed, &ep, new(string)); err != nil {
		t.Fatalf("读升级后归属: %v", err)
	}
	if guessed != 0 || ep != 6 {
		t.Fatalf("推测应单向升级为真实 6 集，实际 guessed=%d ep=%d", guessed, ep)
	}
	eps, err := s.EstablishedEpisodes(ctx, id)
	if err != nil || len(eps) != 1 || eps[0] != 6 {
		t.Fatalf("升级后 EstablishedEpisodes = %v err=%v，want [6]", eps, err)
	}
}

// 图片 / 音频 / junk 名一律不进 series（原则 3）。
func TestSeriesExcludesPhotosAudioAndJunk(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	src := newSource(t, s, 3004)

	for i, c := range []struct {
		kind, name string
	}{
		{"photo", "合租的夏天8.jpg"},
		{"audio", "合租的夏天8.mp3"},
		{"video", "IMG_6025.mp4"},
		{"video", "video_12345.mp4"},
	} {
		if _, err := s.UpsertResource(ctx,
			Resource{Title: c.name, Kind: c.kind},
			[]ResourceSource{{SourceID: src, MessageID: 100 + i, Name: c.name}}); err != nil {
			t.Fatalf("UpsertResource(%q): %v", c.name, err)
		}
	}

	series, srs := countSeries(t, s)
	if series != 0 || srs != 0 {
		t.Fatalf("图片/音频/junk 不许建剧，实际 series=%d sr=%d", series, srs)
	}
	st, err := s.SeriesStats(ctx)
	if err != nil {
		t.Fatalf("SeriesStats: %v", err)
	}
	if st.PhotoInSeries != 0 {
		t.Fatalf("photo 进了 series 表 %d 行", st.PhotoInSeries)
	}
}

// 集号来源必须是 caption/filename/sequence_guess 三个真实值之一（没有集号则为空串）。
func TestSeriesEpisodeSourceValues(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	src := newSource(t, s, 3005)

	addNamedResource(t, s, src, 10, "合租的夏天1.mp4") // filename
	if _, err := s.UpsertResource(ctx,
		Resource{Title: "合租的夏天2.mp4", Kind: "video"},
		[]ResourceSource{{SourceID: src, MessageID: 20, Name: "合租的夏天2.mp4",
			Caption: "合租的夏天 第2集"}}); err != nil { // caption
		t.Fatalf("UpsertResource(caption): %v", err)
	}
	addNamedResource(t, s, src, 30, "合租的夏天.mp4") // sequence_guess

	rows, err := s.DB().QueryContext(ctx, `SELECT episode_source, COUNT(*) FROM series_resources GROUP BY episode_source`)
	if err != nil {
		t.Fatalf("分组查询: %v", err)
	}
	defer rows.Close()
	got := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got[k] = n
	}
	if got[EpisodeSourceFilename] != 1 || got[EpisodeSourceCaption] != 1 || got[EpisodeSourceSequence] != 1 {
		t.Fatalf("episode_source 分布 = %v，want filename/caption/sequence_guess 各 1", got)
	}
}

// 页事务回滚证据：一页里后一条消息非法 → 整页回滚，series 一行都不许留下。
func TestSeriesWrittenInsidePageTransaction(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	src := newSource(t, s, 3006)

	ff := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{
		0: {videoPE(30, "合租的夏天3.mp4"), pe(0, MsgFacts{})},
	})}
	if _, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src); err == nil {
		t.Fatalf("页内 msgID=0 必须让整页失败")
	}

	series, srs := countSeries(t, s)
	if series != 0 || srs != 0 {
		t.Fatalf("页事务回滚后 series=%d sr=%d，应为 0", series, srs)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM discovered_resources`); n != 0 {
		t.Fatalf("页事务回滚后资源行 = %d，应为 0", n)
	}
}

// 页事务内正向：一页多条同类文件正确落到同一部剧（证明 ⑤ 步真在同一事务里跑）。
func TestSeriesWrittenInPageForCrawl(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	src := newSource(t, s, 3007)

	ff := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{
		0: {videoPE(40, "合租的夏天.mp4"), videoPE(30, "合租的夏天3.mp4"), videoPE(20, "合租的夏天2.mp4")},
	})}
	if _, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src); err != nil {
		t.Fatalf("CrawlOnce: %v", err)
	}

	series, srs := countSeries(t, s)
	if series != 1 || srs != 3 {
		t.Fatalf("一页三条同类文件应成 1 部剧 3 条归属，实际 series=%d sr=%d", series, srs)
	}
	id := mustSeriesID(t, s, NormalizeTitle("合租的夏天"))
	if eps, err := s.EstablishedEpisodes(ctx, id); err != nil || len(eps) != 2 {
		t.Fatalf("真实集号 = %v err=%v，want 2 个（2、3）", eps, err)
	}
	// 无集号的那条在锚点 3 之后（page 内升序处理后 msg 40 排最后），推测号应为 1。
	var guessed, ep int
	if err := s.DB().QueryRowContext(ctx, `
SELECT sr.guessed, sr.episode_number FROM series_resources sr
  JOIN resource_sources rs ON rs.resource_id = sr.resource_id
 WHERE rs.source_id = ? AND rs.message_id = 40`, src).Scan(&guessed, &ep); err != nil {
		t.Fatalf("读 msg40 的归属: %v", err)
	}
	if guessed != 1 || ep != 1 {
		t.Fatalf("msg40 应被标成推测第 1 集，实际 guessed=%d ep=%d", guessed, ep)
	}
}
