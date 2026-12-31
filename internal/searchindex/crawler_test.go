package searchindex

// Phase C3 采集内核的测试。全程 fake fetcher + fake clock：
//   - 不联网（没有任何 telegram 客户端包被 import，本文件只用 searchindex 包自身）
//   - 不真 sleep（Clock 注入，Sleep 只记录时长）
//   - 不碰真实数据目录（库一律 t.TempDir()，见 store_test.go 的 openTemp）

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// 测试替身
// ---------------------------------------------------------------------------

// fetchCall 记录一次取页请求。
type fetchCall struct {
	offsetID int64
	limit    int
}

// fakeFetcher 是可编程的取页器：pages 决定每个 offset 返回什么，err 决定是否失败。
type fakeFetcher struct {
	// pages 按 offsetID 返回一页；nil 视为「到底了」。
	pages func(offsetID int64, callIndex int) []PageEntry
	// err 非 nil 时每次调用都返回它（用来构造 FLOOD_WAIT / 权限失败）。
	err error
	// accessHash 模拟源元数据里的 access_hash。采集内核**从不读取**它（T14 的验证点）。
	accessHash int64
	// calls 记录每次请求的 offset 与 limit。
	calls []fetchCall
}

// FetchPage 实现 PageFetcher。
func (f *fakeFetcher) FetchPage(_ context.Context, _ string, offsetID int64, limit int) ([]PageEntry, error) {
	f.calls = append(f.calls, fetchCall{offsetID: offsetID, limit: limit})
	if f.err != nil {
		return nil, f.err
	}
	if f.pages == nil {
		return nil, nil
	}
	return f.pages(offsetID, len(f.calls)), nil
}

// fakeClock 是可推进的假时钟，Sleep 只记录不阻塞。
type fakeClock struct {
	now   time.Time
	slept []time.Duration
}

// Now 返回固定时间。
func (c *fakeClock) Now() time.Time { return c.now }

// Sleep 记录等待时长。
func (c *fakeClock) Sleep(d time.Duration) { c.slept = append(c.slept, d) }

// newClock 返回 2026-12-31T00:00:00Z 的假时钟。
func newClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)}
}

// pageMap 把「offset → 一页」的静态表包成 fakeFetcher.pages。
func pageMap(m map[int64][]PageEntry) func(int64, int) []PageEntry {
	return func(off int64, _ int) []PageEntry { return m[off] }
}

// pe 造一条页内消息。
func pe(id int64, facts MsgFacts, links ...string) PageEntry {
	return PageEntry{
		MessageID: id,
		Date:      time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
		Facts:     facts,
		Links:     links,
	}
}

// videoPE 造一条视频消息。
func videoPE(id int64, name string) PageEntry {
	return pe(id, MsgFacts{HasMedia: true, MediaKind: "video", FileName: name})
}

// newSource 建一个源，返回 source_id。
//
// 注意 Ref 必须按 chatID 区分：UpsertSource 在 chat_id 查不到时会退化成按 (kind, ref)
// 找已有行，ref 全为空会让两个不同源的建库调用命中同一行（连 crawl_state 也会共用）。
func newSource(t *testing.T, s *Store, chatID int64) string {
	t.Helper()
	id, created, err := s.UpsertSource(context.Background(), SourceChannel{
		Kind:    SourceJoined,
		Ref:     "test:joined:" + itoa(int(chatID)),
		ChatID:  chatID,
		Title:   "测试源",
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("UpsertSource: %v", err)
	}
	if !created && id == "" {
		t.Fatalf("UpsertSource 没给出 id")
	}
	return id
}

// count 数一行标量（复用 store.go 的 scalar）。
func count(t *testing.T, s *Store, q string, args ...any) int {
	t.Helper()
	n, err := scalar(context.Background(), s.DB(), q, args...)
	if err != nil {
		t.Fatalf("count %q: %v", q, err)
	}
	return n
}

// ---------------------------------------------------------------------------
// T03 页级事务：一页的四写要么全成、要么整页回滚
// ---------------------------------------------------------------------------

// TestT03PageTransactionRollsBackWholePage 验证：第 2 页里有一条非法消息时，
// 整页回滚（包括同页里那条本来合法的消息），第 1 页的数据与游标保留。
func TestT03PageTransactionRollsBackWholePage(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7001)
	ctx := context.Background()

	ff := &fakeFetcher{
		pages: pageMap(map[int64][]PageEntry{
			// 第 1 页：三条视频。
			0: {videoPE(30, "a-03.mp4"), videoPE(29, "a-02.mp4"), videoPE(28, "a-01.mp4")},
			// 第 2 页：第一条合法、第二条 MessageID=0（非法）→ 整页必须回滚。
			28: {videoPE(27, "a-04.mp4"), pe(0, MsgFacts{HasMedia: true, MediaKind: "video"})},
		}),
	}
	c := NewCrawler(s, ff, newClock())

	res, err := c.CrawlOnce(ctx, src)
	if err == nil {
		t.Fatalf("预期第 2 页失败返回 error，实际 nil（Stopped=%q）", res.Stopped)
	}
	if res.Stopped != StoppedError {
		t.Errorf("Stopped = %q, 期望 %q", res.Stopped, StoppedError)
	}

	// 第 1 页保留：3 条消息、3 条资源。
	if got := count(t, s, `SELECT COUNT(*) FROM indexed_messages WHERE source_id = ?`, src); got != 3 {
		t.Errorf("indexed_messages = %d, 期望 3（第 1 页保留）", got)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM discovered_resources`); got != 3 {
		t.Errorf("discovered_resources = %d, 期望 3（第 2 页整页回滚）", got)
	}
	// 第 2 页里那条合法的 27 不得残留。
	if got := count(t, s, `SELECT COUNT(*) FROM indexed_messages WHERE message_id = 27`); got != 0 {
		t.Errorf("message 27 残留 = %d, 期望 0（同页回滚）", got)
	}

	cs, ok, err2 := s.LoadCrawlState(ctx, src)
	if err2 != nil || !ok {
		t.Fatalf("LoadCrawlState: %v ok=%v", err2, ok)
	}
	if cs.NextOffset != 28 {
		t.Errorf("crawl_state.next_offset = %d, 期望 28（停在第 2 页起点的上界，不前进）", cs.NextOffset)
	}
	if cs.Phase != "error" {
		t.Errorf("phase = %q, 期望 error", cs.Phase)
	}
}

// ---------------------------------------------------------------------------
// T04 幂等：同一页跑两遍 Inserted==0
// ---------------------------------------------------------------------------

// TestT04SamePageTwiceInsertsNothing 验证：把游标倒回同一页再跑，消息/资源/线索都不新增。
func TestT04SamePageTwiceInsertsNothing(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7002)
	ctx := context.Background()

	page := []PageEntry{
		videoPE(200, "b-02.mp4"),
		videoPE(199, "b-01.mp4"),
		pe(198, MsgFacts{Text: "第1集.mp4\n第2集.mkv"}),
		pe(197, MsgFacts{Text: "下载 t.me/abc/9"}),
	}
	ff := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{0: page})}

	first, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
	if err != nil {
		t.Fatalf("first CrawlOnce: %v", err)
	}
	if first.Inserted != 4 || first.Resources != 2 || first.Hints != 1 {
		t.Fatalf("first = %+v, 期望 Inserted=4 Resources=2 Hints=1", first)
	}

	// 把游标倒回 0，模拟「同一页再采一次」。
	if err := s.SaveCrawlState(ctx, CrawlState{SourceID: src, NextOffset: 0}); err != nil {
		t.Fatalf("SaveCrawlState: %v", err)
	}
	second, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
	if err != nil {
		t.Fatalf("second CrawlOnce: %v", err)
	}
	if second.Inserted != 0 {
		t.Errorf("second.Inserted = %d, 期望 0", second.Inserted)
	}
	if second.Updated != 4 {
		t.Errorf("second.Updated = %d, 期望 4", second.Updated)
	}
	if second.Resources != 0 || second.Hints != 0 {
		t.Errorf("second.Resources=%d second.Hints=%d, 期望都是 0", second.Resources, second.Hints)
	}

	if got := count(t, s, `SELECT COUNT(*) FROM indexed_messages WHERE source_id = ?`, src); got != 4 {
		t.Errorf("indexed_messages = %d, 期望 4（不重复）", got)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM discovered_resources`); got != 2 {
		t.Errorf("discovered_resources = %d, 期望 2", got)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM listing_hints WHERE source_id = ?`, src); got != 1 {
		t.Errorf("listing_hints = %d, 期望 1", got)
	}
}

// ---------------------------------------------------------------------------
// T05 断点：只信 crawl_state.next_offset
// ---------------------------------------------------------------------------

// TestT05ResumeFromStoredOffset 验证：第二轮从库里记的 offset 起，不从 0 起，也不重复已采的。
func TestT05ResumeFromStoredOffset(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7003)
	ctx := context.Background()

	first := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{
		0: {videoPE(300, "c-03.mp4"), videoPE(299, "c-02.mp4"), videoPE(298, "c-01.mp4")},
	})}
	r1, err := NewCrawler(s, first, newClock()).CrawlOnce(ctx, src)
	if err != nil {
		t.Fatalf("r1: %v", err)
	}
	if r1.Stopped != StoppedDone || r1.NextOffset != 298 {
		t.Fatalf("r1 = %+v, 期望 done / NextOffset=298", r1)
	}
	if len(first.calls) != 2 || first.calls[1].offsetID != 298 {
		t.Fatalf("r1 calls = %+v, 期望第二次用 offset 298 探到底", first.calls)
	}

	// 第二轮：库里 next_offset=298，fetcher 只在 298 上有料。
	second := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{
		298: {videoPE(297, "c-04.mp4"), videoPE(296, "c-05.mp4")},
	})}
	r2, err := NewCrawler(s, second, newClock()).CrawlOnce(ctx, src)
	if err != nil {
		t.Fatalf("r2: %v", err)
	}
	if len(second.calls) == 0 {
		t.Fatalf("r2 没有取页")
	}
	if got := second.calls[0].offsetID; got != 298 {
		t.Errorf("r2 首次 offset = %d, 期望 298（重启不从 0 起）", got)
	}
	if r2.Inserted != 2 || r2.Stopped != StoppedDone {
		t.Errorf("r2 = %+v, 期望 Inserted=2 / done", r2)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM indexed_messages WHERE source_id = ?`, src); got != 5 {
		t.Errorf("indexed_messages = %d, 期望 5（不重复采）", got)
	}
}

// ---------------------------------------------------------------------------
// T06 上界：20 页 / 2000 条，先到者停，NextOffset 指向下一页首条的上界
// ---------------------------------------------------------------------------

// TestT06PageLimit 验证：无限有料时停在 20 页，NextOffset 是第 21 页首条的上界（不跳号、不卡住）。
func TestT06PageLimit(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7004)
	ctx := context.Background()

	// 每页 1 条，offset=0 → 1000；offset=O → O-1。永远取不完。
	ff := &fakeFetcher{pages: func(off int64, _ int) []PageEntry {
		if off == 0 {
			return []PageEntry{videoPE(1000, "d-1000.mp4")}
		}
		return []PageEntry{videoPE(off-1, "d-"+itoa(int(off-1))+".mp4")}
	}}
	res, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
	if err != nil {
		t.Fatalf("CrawlOnce: %v", err)
	}
	if res.Stopped != StoppedPageLimit {
		t.Errorf("Stopped = %q, 期望 %q", res.Stopped, StoppedPageLimit)
	}
	if res.Pages != CrawlMaxPages {
		t.Errorf("Pages = %d, 期望 %d", res.Pages, CrawlMaxPages)
	}
	if res.Messages != CrawlMaxPages {
		t.Errorf("Messages = %d, 期望 %d", res.Messages, CrawlMaxPages)
	}
	// 20 页采到 1000..981，第 21 页首条应是 980，其 offset 上界就是 981。
	if res.NextOffset != 981 {
		t.Errorf("NextOffset = %d, 期望 981（第 21 页首条 980 的上界）", res.NextOffset)
	}
	next := ff.pages(res.NextOffset, 0)
	if len(next) != 1 || next[0].MessageID != 980 {
		t.Errorf("用 NextOffset=%d 续采得到 %+v, 期望首条 980（不跳号）", res.NextOffset, next)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM indexed_messages WHERE source_id = ?`, src); got != 20 {
		t.Errorf("indexed_messages = %d, 期望 20", got)
	}
	cs, ok, err2 := s.LoadCrawlState(ctx, src)
	if err2 != nil || !ok {
		t.Fatalf("LoadCrawlState: %v ok=%v", err2, ok)
	}
	if cs.Phase != PhasePartial {
		t.Errorf("phase = %q, 期望 %q（撞 20 页上限不是「正在采」）", cs.Phase, PhasePartial)
	}
	if cs.NextOffset != int(res.NextOffset) {
		t.Errorf("库里 next_offset = %d, 期望 %d（与结果一致）", cs.NextOffset, res.NextOffset)
	}
}

// TestT06MessageLimit 验证：fetcher 超发（每页 150 条）时，撞 2000 条上限即停。
func TestT06MessageLimit(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7005)
	ctx := context.Background()

	const perPage = 150
	ff := &fakeFetcher{pages: func(off int64, call int) []PageEntry {
		start := int64(5000) - int64(call-1)*perPage
		out := make([]PageEntry, 0, perPage)
		for i := 0; i < perPage; i++ {
			out = append(out, videoPE(start-int64(i), "e-"+itoa(int(start)-i)+".mp4"))
		}
		return out
	}}
	res, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
	if err != nil {
		t.Fatalf("CrawlOnce: %v", err)
	}
	if res.Stopped != StoppedMsgLimit {
		t.Errorf("Stopped = %q, 期望 %q", res.Stopped, StoppedMsgLimit)
	}
	if res.Messages < CrawlMaxMessages {
		t.Errorf("Messages = %d, 期望 >= %d", res.Messages, CrawlMaxMessages)
	}
	if res.Messages-res.Pages*perPage != 0 {
		t.Errorf("Messages=%d Pages=%d, 与每页 %d 条不符", res.Messages, res.Pages, perPage)
	}
	if res.Pages >= CrawlMaxPages {
		t.Errorf("Pages = %d, 期望 < %d（先到者停）", res.Pages, CrawlMaxPages)
	}
	if res.NextOffset <= 0 {
		t.Errorf("NextOffset = %d, 期望 > 0（指向第 2001 条的上界）", res.NextOffset)
	}
	cs, ok, err2 := s.LoadCrawlState(ctx, src)
	if err2 != nil || !ok {
		t.Fatalf("LoadCrawlState: %v ok=%v", err2, ok)
	}
	if cs.Phase != PhasePartial {
		t.Errorf("phase = %q, 期望 %q（撞 2000 条上限）", cs.Phase, PhasePartial)
	}
}

// ---------------------------------------------------------------------------
// C5-1 phase 与停止原因必须一致：done→idle、撞上限→partial、失败→error
// ---------------------------------------------------------------------------

// TestC5PhaseReflectsStopped 验证 crawl_state.phase 不会停在 'running'（「正在采」的假象）。
func TestC5PhaseReflectsStopped(t *testing.T) {
	ctx := context.Background()

	loadPhase := func(t *testing.T, s *Store, src string) (string, int64) {
		t.Helper()
		cs, ok, err := s.LoadCrawlState(ctx, src)
		if err != nil {
			t.Fatalf("LoadCrawlState: %v", err)
		}
		if !ok {
			t.Fatalf("没有任何 crawl_state 行")
		}
		return cs.Phase, int64(cs.NextOffset)
	}

	t.Run("done→idle", func(t *testing.T) {
		s, _ := openTemp(t)
		src := newSource(t, s, 7201)
		ff := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{
			0: {videoPE(300, "p-done-300.mp4"), videoPE(299, "p-done-299.mp4")},
		})}
		res, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
		if err != nil {
			t.Fatalf("CrawlOnce: %v", err)
		}
		if res.Stopped != StoppedDone {
			t.Fatalf("Stopped = %q, 期望 %q", res.Stopped, StoppedDone)
		}
		if phase, next := loadPhase(t, s, src); phase != PhaseIdle || next != 299 {
			t.Errorf("phase=%q next_offset=%d, 期望 idle / 299", phase, next)
		}
	})

	t.Run("page_limit→partial 且 next_offset 指未采部分", func(t *testing.T) {
		s, _ := openTemp(t)
		src := newSource(t, s, 7202)
		ff := &fakeFetcher{pages: func(off int64, _ int) []PageEntry {
			if off == 0 {
				return []PageEntry{videoPE(1000, "p-page-1000.mp4")}
			}
			return []PageEntry{videoPE(off-1, "p-page-"+itoa(int(off-1))+".mp4")}
		}}
		res, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
		if err != nil {
			t.Fatalf("CrawlOnce: %v", err)
		}
		if res.Stopped != StoppedPageLimit {
			t.Fatalf("Stopped = %q, 期望 %q", res.Stopped, StoppedPageLimit)
		}
		phase, next := loadPhase(t, s, src)
		if phase != PhasePartial {
			t.Errorf("phase = %q, 期望 %q（撞上限不是还在跑）", phase, PhasePartial)
		}
		if next != res.NextOffset || next != 981 {
			t.Errorf("next_offset = %d (res=%d), 期望 981（第 21 页首条 980 的上界）", next, res.NextOffset)
		}

		// 再跑一轮：从 partial 的 next_offset 接着采，采空后必须回到 idle。
		ff2 := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{})}
		res2, err := NewCrawler(s, ff2, newClock()).CrawlOnce(ctx, src)
		if err != nil {
			t.Fatalf("第二圈 CrawlOnce: %v", err)
		}
		if res2.Stopped != StoppedDone {
			t.Errorf("第二圈 Stopped = %q, 期望 %q", res2.Stopped, StoppedDone)
		}
		if len(ff2.calls) == 0 || ff2.calls[0].offsetID != 981 {
			t.Errorf("第二圈首次 offset = %+v, 期望 981（接着未采部分，不从 0 重来）", ff2.calls)
		}
		if phase, next := loadPhase(t, s, src); phase != PhaseIdle || next != 981 {
			t.Errorf("第二圈 phase=%q next_offset=%d, 期望 idle / 981", phase, next)
		}
	})

	t.Run("msg_limit→partial", func(t *testing.T) {
		s, _ := openTemp(t)
		src := newSource(t, s, 7203)
		const perPage = 150
		ff := &fakeFetcher{pages: func(_ int64, call int) []PageEntry {
			start := int64(5000) - int64(call-1)*perPage
			out := make([]PageEntry, 0, perPage)
			for i := 0; i < perPage; i++ {
				out = append(out, videoPE(start-int64(i), "p-msg-"+itoa(int(start)-i)+".mp4"))
			}
			return out
		}}
		res, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
		if err != nil {
			t.Fatalf("CrawlOnce: %v", err)
		}
		if res.Stopped != StoppedMsgLimit {
			t.Fatalf("Stopped = %q, 期望 %q", res.Stopped, StoppedMsgLimit)
		}
		if phase, next := loadPhase(t, s, src); phase != PhasePartial || next != res.NextOffset {
			t.Errorf("phase=%q next_offset=%d (res=%d), 期望 partial / %d", phase, next, res.NextOffset, res.NextOffset)
		}
	})

	t.Run("flood→error", func(t *testing.T) {
		s, _ := openTemp(t)
		src := newSource(t, s, 7204)
		ff := &fakeFetcher{err: &ErrFloodWait{Seconds: 5}}
		if _, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src); err == nil {
			t.Fatalf("期望返回 error，实际 nil")
		}
		if phase, _ := loadPhase(t, s, src); phase != PhaseError {
			t.Errorf("phase = %q, 期望 %q", phase, PhaseError)
		}
	})

	t.Run("其它取页错误→error", func(t *testing.T) {
		s, _ := openTemp(t)
		src := newSource(t, s, 7205)
		ff := &fakeFetcher{err: errors.New("boom-network")}
		if _, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src); err == nil {
			t.Fatalf("期望返回 error，实际 nil")
		}
		if phase, _ := loadPhase(t, s, src); phase != PhaseError {
			t.Errorf("phase = %q, 期望 %q（网络错误不许留在 running）", phase, PhaseError)
		}
	})
}

// ---------------------------------------------------------------------------
// T07 FLOOD_WAIT：等待后重试同一页，最多 3 次，失败记 flood 且不前进
// ---------------------------------------------------------------------------

// TestT07FloodWaitRetriesThenStops 验证限流三条：等待秒数来自错误、最多 3 次、失败不前进 offset 并记 flood。
func TestT07FloodWaitRetriesThenStops(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7006)
	ctx := context.Background()

	clk := newClock()
	ff := &fakeFetcher{err: &ErrFloodWait{Seconds: 5}}
	c := NewCrawler(s, ff, clk)

	res, err := c.CrawlOnce(ctx, src)
	if err == nil {
		t.Fatalf("期望返回 error，实际 nil")
	}
	var flood *ErrFloodWait
	if !errors.As(err, &flood) {
		t.Errorf("error = %v, 期望可用 errors.As 取到 *ErrFloodWait", err)
	}
	if res.Stopped != StoppedFlood {
		t.Errorf("Stopped = %q, 期望 %q", res.Stopped, StoppedFlood)
	}
	if len(ff.calls) != crawlFloodRetries {
		t.Errorf("取页次数 = %d, 期望 %d（含首次）", len(ff.calls), crawlFloodRetries)
	}
	want := []time.Duration{5 * time.Second, 5 * time.Second}
	if !reflect.DeepEqual(clk.slept, want) {
		t.Errorf("sleep = %v, 期望 %v（3 次尝试之间等 2 次）", clk.slept, want)
	}
	for i, c2 := range ff.calls {
		if c2.offsetID != 0 {
			t.Errorf("第 %d 次取页 offset = %d, 期望 0（重试同一页）", i+1, c2.offsetID)
		}
	}

	cs, _, err2 := s.LoadCrawlState(ctx, src)
	if err2 != nil {
		t.Fatalf("LoadCrawlState: %v", err2)
	}
	if cs.Phase != "error" {
		t.Errorf("phase = %q, 期望 error", cs.Phase)
	}
	if cs.NextOffset != 0 {
		t.Errorf("next_offset = %d, 期望 0（不前进）", cs.NextOffset)
	}
	kind := ""
	var retry int
	var nextRetry string
	if err := s.DB().QueryRowContext(ctx,
		`SELECT last_error_kind, retry_count, next_retry_at FROM source_channels WHERE id = ?`, src).
		Scan(&kind, &retry, &nextRetry); err != nil {
		t.Fatalf("读 source_channels: %v", err)
	}
	if kind != "flood" {
		t.Errorf("last_error_kind = %q, 期望 flood", kind)
	}
	if retry != 1 {
		t.Errorf("retry_count = %d, 期望 1", retry)
	}
	if want := clk.now.Add(time.Hour).Format(time.RFC3339); nextRetry != want {
		t.Errorf("next_retry_at = %q, 期望 %q（第 1 档 1h）", nextRetry, want)
	}

	// 限流解除后必须能继续（不是「判死」）。
	ff.err = nil
	ff.pages = pageMap(map[int64][]PageEntry{0: {videoPE(50, "f-01.mp4")}})
	r2, err3 := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
	if err3 != nil {
		t.Fatalf("限流解除后 CrawlOnce: %v", err3)
	}
	if r2.Inserted != 1 {
		t.Errorf("限流解除后 Inserted = %d, 期望 1", r2.Inserted)
	}
}

// ---------------------------------------------------------------------------
// T12 分类分流：资源 / 线索 / 索引 / 跳过，文本三类永不产资源
// ---------------------------------------------------------------------------

// TestT12ClassRouting 验证七条消息按类别分别落到四张表，且文本三类不产资源。
func TestT12ClassRouting(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7007)
	ctx := context.Background()

	page := []PageEntry{
		videoPE(507, "g-01.mp4"),
		pe(506, MsgFacts{HasMedia: true, MediaKind: "audio", FileName: "g-01.mp3"}),
		pe(505, MsgFacts{HasMedia: true, MediaKind: "document", FileName: "g-01.zip"}),
		pe(504, MsgFacts{HasMedia: true, MediaKind: "photo"}),
		pe(503, MsgFacts{Text: "第1集.mp4\n第2集.mkv", FileName: "清单.txt"}, "https://t.me/abc/7"),
		pe(502, MsgFacts{Text: "下载 t.me/abc/9 里的东西"}),
		pe(501, MsgFacts{Text: "大家好，今天不更新。"}),
	}
	ff := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{0: page})}
	res, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
	if err != nil {
		t.Fatalf("CrawlOnce: %v", err)
	}

	if res.Inserted != 7 {
		t.Errorf("Inserted = %d, 期望 7（七条都留索引）", res.Inserted)
	}
	if res.Resources != 4 {
		t.Errorf("Resources = %d, 期望 4（只有四类媒体产资源）", res.Resources)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM discovered_resources`); got != 4 {
		t.Errorf("discovered_resources = %d, 期望 4", got)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM resource_sources`); got != 4 {
		t.Errorf("resource_sources = %d, 期望 4", got)
	}
	if res.Hints != 1 {
		t.Errorf("Hints = %d, 期望 1（只有 text_listing 写线索）", res.Hints)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM listing_hints WHERE source_id = ?`, src); got != 1 {
		t.Errorf("listing_hints = %d, 期望 1", got)
	}

	// 文本三类的消息行不得带资源：content_key 空、parse_status 按 v3 的真实枚举。
	wantStatus := map[int]string{
		507: string(ParseOK), 506: string(ParseOK), 505: string(ParseOK), 504: string(ParseOK),
		503: string(ParseSkippedListing), // text_listing：线索进 listing_hints，落 skipped_listing
		502: string(ParseNeedsReview),    // unknown_text：待人工复核
		501: string(ParseSkippedListing), // text_note：确认不是清单，同样落 skipped_listing
	}
	for id, want := range wantStatus {
		var got string
		var ckey string
		if err := s.DB().QueryRowContext(ctx,
			`SELECT parse_status, content_key FROM indexed_messages WHERE source_id = ? AND message_id = ?`,
			src, id).Scan(&got, &ckey); err != nil {
			t.Fatalf("读消息 %d: %v", id, err)
		}
		if got != want {
			t.Errorf("message %d parse_status = %q, 期望 %q", id, got, want)
		}
		if ckey != "" {
			t.Errorf("message %d content_key = %q, 期望空（文本类不产内容身份）", id, ckey)
		}
	}

	// 线索行内容：text/links_json/names_json。
	var hintText, links, names string
	if err := s.DB().QueryRowContext(ctx,
		`SELECT text, links_json, names_json FROM listing_hints WHERE source_id = ? AND message_id = ?`,
		src, 503).Scan(&hintText, &links, &names); err != nil {
		t.Fatalf("读 listing_hints: %v", err)
	}
	if !strings.Contains(hintText, "第1集.mp4") {
		t.Errorf("listing_hints.text = %q, 期望含原文", hintText)
	}
	if !strings.Contains(links, "t.me/abc/7") {
		t.Errorf("links_json = %q, 期望含 t.me/abc/7", links)
	}
	if !strings.Contains(names, "第1集.mp4") || !strings.Contains(names, "第2集.mkv") {
		t.Errorf("names_json = %q, 期望含两个文件名", names)
	}
}

// ---------------------------------------------------------------------------
// T14 硬门禁（双保险）：access_hash 篡改不影响结果 + 静态 AST 断言
// ---------------------------------------------------------------------------

// TestT14AccessHashTamperDoesNotChangeResult 行为侧：把 fake 源元数据里的 access_hash
// 改成错误值，CrawlResult 与四张表的写入结果必须逐字段相等（采集内核根本不读它）。
func TestT14AccessHashTamperDoesNotChangeResult(t *testing.T) {
	run := func(hash int64) (CrawlResult, map[string]int) {
		s, _ := openTemp(t)
		src := newSource(t, s, 7008)
		ff := &fakeFetcher{
			accessHash: hash,
			pages: pageMap(map[int64][]PageEntry{
				0:   {videoPE(120, "h-02.mp4"), videoPE(119, "h-01.mp4")},
				119: {pe(118, MsgFacts{Text: "第1集.mp4\n第2集.mkv"})},
			}),
		}
		res, err := NewCrawler(s, ff, newClock()).CrawlOnce(context.Background(), src)
		if err != nil {
			t.Fatalf("hash=%d CrawlOnce: %v", hash, err)
		}
		counts := map[string]int{
			"messages":  count(t, s, `SELECT COUNT(*) FROM indexed_messages`),
			"resources": count(t, s, `SELECT COUNT(*) FROM discovered_resources`),
			"sources":   count(t, s, `SELECT COUNT(*) FROM resource_sources`),
			"hints":     count(t, s, `SELECT COUNT(*) FROM listing_hints`),
		}
		return res, counts
	}

	good, goodCounts := run(0x1122334455667788)
	bad, badCounts := run(0x0BAD0BAD) // 错误值：真实采集若依赖它必然失败或结果不同
	if !reflect.DeepEqual(good, bad) {
		t.Errorf("CrawlResult 受 access_hash 影响：good=%+v bad=%+v", good, bad)
	}
	if !reflect.DeepEqual(goodCounts, badCounts) {
		t.Errorf("写入结果受 access_hash 影响：good=%v bad=%v", goodCounts, badCounts)
	}
	if good.Inserted != 3 || good.Resources != 2 || good.Hints != 1 {
		t.Errorf("基准结果 %+v, 期望 Inserted=3 Resources=2 Hints=1", good)
	}
}

// TestT14StaticNoAccessHashNoTelegramImport 静态侧：crawler.go 不许出现任何含 AccessHash
// 的标识符，searchindex 不许 import internal/telegram。
//
// 这条**必须能失败**：故意在 crawler.go 里加一行 `var _ = SourceChannel{}.AccessHash.T()` 之类
// 的引用，就会 FAIL；删掉后恢复 PASS（两次输出都进报告）。
func TestT14StaticNoAccessHashNoTelegramImport(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue // 只看非测试文件
		}
		af, err := parser.ParseFile(fset, f, nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		checked++
		base := filepath.Base(f)

		// ① 不许 import internal/telegram。
		for _, imp := range af.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(p, "internal/telegram") {
				t.Errorf("%s import 了 %q：采集内核必须只依赖注入接口", base, p)
			}
		}

		// ② crawler.go 里不许有含 AccessHash 的标识符。
		if base != "crawler.go" {
			continue
		}
		ast.Inspect(af, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if ok && strings.Contains(id.Name, "AccessHash") {
				t.Errorf("crawler.go 出现含 AccessHash 的标识符 %q（第 %d 行）：采集内核不得读写访问哈希",
					id.Name, fset.Position(id.Pos()).Line)
			}
			return true
		})
	}
	if checked < 5 {
		t.Fatalf("只检查到 %d 个非测试文件，期望 >= 5（解析范围不对）", checked)
	}
}

// ---------------------------------------------------------------------------
// T17 游标对账 / 软删审计 / 重探退避 / 强制重探
// ---------------------------------------------------------------------------

// TestT17CursorReconcileUsesIndexTable 验证：cursor_top 被写坏时按索引表重算，并留 op=reconcile 审计。
func TestT17CursorReconcileUsesIndexTable(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7009)
	ctx := context.Background()

	ff := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{
		0: {videoPE(90, "i-03.mp4"), videoPE(89, "i-02.mp4"), videoPE(88, "i-01.mp4")},
	})}
	if _, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src); err != nil {
		t.Fatalf("CrawlOnce: %v", err)
	}
	if got := count(t, s, `SELECT cursor_top FROM source_channels WHERE id = ?`, src); got != 90 {
		t.Fatalf("采集后 cursor_top = %d, 期望 90", got)
	}

	// 把游标写坏。
	if _, err := s.DB().ExecContext(ctx,
		`UPDATE source_channels SET cursor_top = 999999 WHERE id = ?`, src); err != nil {
		t.Fatalf("写坏 cursor_top: %v", err)
	}
	c := NewCrawler(s, &fakeFetcher{}, newClock())
	if err := c.reconcileCursor(ctx, src); err != nil {
		t.Fatalf("reconcileCursor: %v", err)
	}
	if got := count(t, s, `SELECT cursor_top FROM source_channels WHERE id = ?`, src); got != 90 {
		t.Errorf("对账后 cursor_top = %d, 期望 90（按索引表重算）", got)
	}
	if got := count(t, s,
		`SELECT COUNT(*) FROM maintenance_log WHERE op = 'reconcile' AND target = ? AND actor = 'system'`,
		src); got != 1 {
		t.Errorf("reconcile 审计行 = %d, 期望 1（actor=system）", got)
	}

	// 已经一致时不应再写审计（幂等）。
	if err := c.reconcileCursor(ctx, src); err != nil {
		t.Fatalf("reconcileCursor 第二次: %v", err)
	}
	if got := count(t, s,
		`SELECT COUNT(*) FROM maintenance_log WHERE op = 'reconcile' AND target = ?`, src); got != 1 {
		t.Errorf("一致时又写了审计：%d 行, 期望仍 1", got)
	}
}

// TestT17PermissionBranchDiffersByRecoverability 验证 R3-2：
//   - ErrChannelPrivate（join_required，可恢复）→ 只落状态，**不软删**
//   - ErrChannelInvalid（频道确实没了）→ 允许软删，但要留 soft_delete 审计、不删行
func TestT17PermissionBranchDiffersByRecoverability(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		status     AccessStatus
		softDelete bool // 是否应该软删证据
	}{
		{"private_join_required_keeps_evidence", ErrChannelPrivate, AccessJoinRequired, false},
		{"invalid_soft_deletes_with_audit", ErrChannelInvalid, AccessInvalid, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := openTemp(t)
			src := newSource(t, s, 7010)
			ctx := context.Background()

			// 先成功采一页，制造两条证据行。
			ok := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{
				0: {videoPE(70, "j-02.mp4"), videoPE(69, "j-01.mp4")},
			})}
			if _, err := NewCrawler(s, ok, newClock()).CrawlOnce(ctx, src); err != nil {
				t.Fatalf("首轮: %v", err)
			}
			before := count(t, s, `SELECT COUNT(*) FROM resource_sources WHERE source_id = ?`, src)
			if before != 2 {
				t.Fatalf("首轮证据行 = %d, 期望 2", before)
			}

			bad := &fakeFetcher{err: tc.err}
			res, err := NewCrawler(s, bad, newClock()).CrawlOnce(ctx, src)
			if err == nil {
				t.Fatalf("期望返回 error")
			}
			if res.Stopped != StoppedPermission {
				t.Errorf("Stopped = %q, 期望 %q", res.Stopped, StoppedPermission)
			}

			var status string
			if err := s.DB().QueryRowContext(ctx,
				`SELECT access_status FROM source_channels WHERE id = ?`, src).Scan(&status); err != nil {
				t.Fatalf("读 access_status: %v", err)
			}
			if status != string(tc.status) {
				t.Errorf("access_status = %q, 期望 %q", status, tc.status)
			}

			// 行数任何时候都不减（不变式 I3）。
			if got := count(t, s, `SELECT COUNT(*) FROM resource_sources WHERE source_id = ?`, src); got != before {
				t.Errorf("证据行数 = %d, 期望仍 %d（永不删行）", got, before)
			}
			alive := count(t, s,
				`SELECT COUNT(*) FROM resource_sources WHERE source_id = ? AND alive = 1`, src)
			logs := count(t, s,
				`SELECT COUNT(*) FROM maintenance_log WHERE op = 'soft_delete' AND target = ? AND actor = 'system'`,
				src)

			if tc.softDelete {
				if alive != 0 {
					t.Errorf("alive=1 = %d, 期望 0（invalid 要软删）", alive)
				}
				if logs != 1 {
					t.Errorf("soft_delete 审计 = %d, 期望 1", logs)
				}
			} else {
				if alive != before {
					t.Errorf("alive=1 = %d, 期望 %d（join_required 不得软删，用户加回来还能读）", alive, before)
				}
				if logs != 0 {
					t.Errorf("soft_delete 审计 = %d, 期望 0（可恢复状态不判死）", logs)
				}
			}
		})
	}
}

// TestT17RetryBackoffTable 验证 1h/6h/24h/72h 与第 4 次后停止自动。
func TestT17RetryBackoffTable(t *testing.T) {
	want := map[int]time.Duration{
		0: 0,
		1: time.Hour,
		2: 6 * time.Hour,
		3: 24 * time.Hour,
		4: 72 * time.Hour,
		5: 0,
	}
	for n, d := range want {
		if got := RetryBackoff(n); got != d {
			t.Errorf("RetryBackoff(%d) = %v, 期望 %v", n, got, d)
		}
	}
	now := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	if got, want2 := NextRetryAt(now, 1), "2026-12-31T01:00:00Z"; got != want2 {
		t.Errorf("NextRetryAt(now,1) = %q, 期望 %q", got, want2)
	}
	if got, want2 := NextRetryAt(now, 4), "2027-01-03T00:00:00Z"; got != want2 {
		t.Errorf("NextRetryAt(now,4) = %q, 期望 %q", got, want2)
	}
	if got := NextRetryAt(now, 5); got != "" {
		t.Errorf("NextRetryAt(now,5) = %q, 期望空串（第 4 次后停止自动）", got)
	}
}

// TestT17ForceProbeKeepsRetryCount 验证人工强制重探只写审计，不动 retry_count / next_retry_at。
func TestT17ForceProbeKeepsRetryCount(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7011)
	ctx := context.Background()

	// 先制造一次失败，让 retry_count=1、next_retry_at 非空。
	if _, err := NewCrawler(s, &fakeFetcher{err: &ErrFloodWait{Seconds: 1}}, newClock()).CrawlOnce(ctx, src); err == nil {
		t.Fatalf("期望限流失败")
	}
	var retryBefore int
	var nextBefore string
	if err := s.DB().QueryRowContext(ctx,
		`SELECT retry_count, next_retry_at FROM source_channels WHERE id = ?`, src).
		Scan(&retryBefore, &nextBefore); err != nil {
		t.Fatalf("读 source_channels: %v", err)
	}
	if retryBefore != 1 || nextBefore == "" {
		t.Fatalf("前置失败态不对：retry=%d next=%q", retryBefore, nextBefore)
	}

	c := NewCrawler(s, &fakeFetcher{}, newClock())
	if err := c.ForceProbe(ctx, src); err != nil {
		t.Fatalf("ForceProbe: %v", err)
	}

	var retryAfter int
	var nextAfter string
	if err := s.DB().QueryRowContext(ctx,
		`SELECT retry_count, next_retry_at FROM source_channels WHERE id = ?`, src).
		Scan(&retryAfter, &nextAfter); err != nil {
		t.Fatalf("读 source_channels: %v", err)
	}
	if retryAfter != retryBefore {
		t.Errorf("retry_count = %d, 期望不变 %d", retryAfter, retryBefore)
	}
	if nextAfter != nextBefore {
		t.Errorf("next_retry_at = %q, 期望不变 %q", nextAfter, nextBefore)
	}
	if got := count(t, s,
		`SELECT COUNT(*) FROM maintenance_log WHERE op = 'probe_force' AND target = ? AND actor = 'human'`,
		src); got != 1 {
		t.Errorf("probe_force 审计行 = %d, 期望 1（actor=human）", got)
	}
}

// ---------------------------------------------------------------------------
// R3-1 资源身份：doc content_key 优先，跨源合并成「1 资源 N 来源」
// ---------------------------------------------------------------------------

// docPE 造一条带真实文档元信息的视频消息。
func docPE(id, documentID, size int64, name, mime string) PageEntry {
	return PageEntry{
		MessageID:  id,
		Date:       time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
		Facts:      MsgFacts{HasMedia: true, MediaKind: "video", FileName: name},
		DocumentID: documentID,
		Size:       size,
		Mime:       mime,
	}
}

// TestR3SameDocumentFromTwoSourcesMergesToOneResource 验证跨源合并：
// 同一个 DocumentID 从两个源各采一遍 → 1 行资源、source_count=2、2 行证据、第二次 Resources=0。
func TestR3SameDocumentFromTwoSourcesMergesToOneResource(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	srcA := newSource(t, s, 7101)
	srcB := newSource(t, s, 7102)

	const docID, size = 555, 1048576
	const mime = "video/mp4"
	const name = "修仙-01.mp4"

	// 源 A
	ffA := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{
		0: {docPE(910, docID, size, name, mime)},
	})}
	rA, err := NewCrawler(s, ffA, newClock()).CrawlOnce(ctx, srcA)
	if err != nil {
		t.Fatalf("源A: %v", err)
	}
	if rA.Resources != 1 {
		t.Fatalf("源A Resources = %d, 期望 1", rA.Resources)
	}

	// 源 B：同一个文件（转发不改变 DocumentID，但消息 ID 与源都不同）
	ffB := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{
		0: {docPE(120, docID, size, name, mime)},
	})}
	rB, err := NewCrawler(s, ffB, newClock()).CrawlOnce(ctx, srcB)
	if err != nil {
		t.Fatalf("源B: %v", err)
	}
	if rB.Resources != 0 {
		t.Errorf("源B Resources = %d, 期望 0（并到源A那行，不新建）", rB.Resources)
	}
	if rB.Inserted != 1 {
		t.Errorf("源B Inserted = %d, 期望 1（消息行各自留档）", rB.Inserted)
	}

	if got := count(t, s, `SELECT COUNT(*) FROM discovered_resources`); got != 1 {
		t.Errorf("discovered_resources = %d, 期望 1（同一文件只成一行）", got)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM resource_sources`); got != 2 {
		t.Errorf("resource_sources = %d, 期望 2（两个源各一条证据）", got)
	}

	var id, ckey string
	var gotDoc, gotSize, srcCount int64
	var gotMime string
	if err := s.DB().QueryRowContext(ctx, `
SELECT id, content_key, document_id, size, mime, source_count FROM discovered_resources`).
		Scan(&id, &ckey, &gotDoc, &gotSize, &gotMime, &srcCount); err != nil {
		t.Fatalf("读资源行: %v", err)
	}
	if ckey != ContentKeyDoc(docID) {
		t.Errorf("content_key = %q, 期望 %q", ckey, ContentKeyDoc(docID))
	}
	if id != "doc:"+sha1Hex(ContentKeyDoc(docID)) {
		t.Errorf("id = %q, 期望 doc:sha1(contentKey)", id)
	}
	if id != "doc:"+sha1Hex(ckey) {
		t.Errorf("id 与 content_key 不一致：id=%q ckey=%q", id, ckey)
	}
	// 三条列必须写真实值（R3-1 第 3 条）。
	if gotDoc != docID {
		t.Errorf("document_id = %d, 期望 %d（真实值）", gotDoc, docID)
	}
	if gotSize != size {
		t.Errorf("size = %d, 期望 %d（真实值）", gotSize, size)
	}
	if gotMime != mime {
		t.Errorf("mime = %q, 期望 %q（真实值）", gotMime, mime)
	}
	if srcCount != 2 {
		t.Errorf("source_count = %d, 期望 2", srcCount)
	}

	// 消息行的 content_key 也必须写 doc:…（守住「content_key<>'' ⇒ 有证据行」）。
	if got := count(t, s,
		`SELECT COUNT(*) FROM indexed_messages WHERE content_key = ?`, ContentKeyDoc(docID)); got != 2 {
		t.Errorf("带 content_key 的消息行 = %d, 期望 2", got)
	}
	if got := count(t, s, `
SELECT COUNT(*) FROM indexed_messages m
 WHERE m.content_key <> ''
   AND NOT EXISTS (SELECT 1 FROM resource_sources r
                    WHERE r.source_id = m.source_id AND r.message_id = m.message_id)`); got != 0 {
		t.Errorf("有 %d 条消息写了 content_key 却没有证据行（违反不变式）", got)
	}
}

// TestR3DistinctDocumentsStayApart 验证两个不同 DocumentID 是两行资源。
func TestR3DistinctDocumentsStayApart(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7103)
	ctx := context.Background()

	ff := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{
		0: {docPE(920, 601, 1024, "a-01.mp4", "video/mp4"),
			docPE(919, 602, 2048, "a-02.mp4", "video/mp4")},
	})}
	res, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
	if err != nil {
		t.Fatalf("CrawlOnce: %v", err)
	}
	if res.Resources != 2 {
		t.Errorf("Resources = %d, 期望 2", res.Resources)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM discovered_resources`); got != 2 {
		t.Errorf("discovered_resources = %d, 期望 2", got)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM discovered_resources WHERE content_key <> ''`); got != 2 {
		t.Errorf("带 content_key 的资源 = %d, 期望 2（全是 doc:）", got)
	}
}

// TestR3NoDocumentFallsBackToNmFingerprint 验证 DocumentID=0 仍按 nm 指纹各成一行、content_key 为空。
func TestR3NoDocumentFallsBackToNmFingerprint(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7104)
	ctx := context.Background()

	// 同一个标题、同一个大小，但两条不同消息 → 必须两行（宁多行，不吞行）。
	ff := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{
		0: {videoPE(930, "无名.mp4"), videoPE(929, "无名.mp4")},
	})}
	res, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
	if err != nil {
		t.Fatalf("CrawlOnce: %v", err)
	}
	if res.Resources != 2 {
		t.Errorf("Resources = %d, 期望 2", res.Resources)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM discovered_resources WHERE content_key = ''`); got != 2 {
		t.Errorf("content_key='' 的资源 = %d, 期望 2", got)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM discovered_resources WHERE id LIKE 'nm:%'`); got != 2 {
		t.Errorf("nm: 前缀资源 = %d, 期望 2", got)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM resource_sources`); got != 2 {
		t.Errorf("resource_sources = %d, 期望 2", got)
	}
}

// ---------------------------------------------------------------------------
// R3-3 文本三类的 JOIN 重建 + listing_hints 注入失败回滚
// ---------------------------------------------------------------------------

// textClassQuery 是 R6 定的重建查询（与 parseStatusOf 注释里那条一致，改用 v3 真实枚举）。
const textClassQuery = `
SELECT CASE WHEN h.message_id IS NOT NULL THEN 'text_listing'
            WHEN m.parse_status = 'needs_review' THEN 'unknown_text'
            WHEN m.parse_status = 'skipped_listing' THEN 'text_note'
            ELSE m.parse_status END AS class, COUNT(*)
  FROM indexed_messages m
  LEFT JOIN listing_hints h
         ON h.source_id = m.source_id AND h.message_id = m.message_id
 WHERE m.source_id = ?
 GROUP BY class`

// TestR3TextClassRebuildFromJoin 验证三类文本能靠 LEFT JOIN 重建，各 1 条且不产资源。
func TestR3TextClassRebuildFromJoin(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7105)
	ctx := context.Background()

	page := []PageEntry{
		pe(941, MsgFacts{Text: "第1集.mp4\n第2集.mkv"}),   // text_listing
		pe(940, MsgFacts{Text: "下载 t.me/abc/9 里的东西"}), // unknown_text
		pe(939, MsgFacts{Text: "大家好，今天不更新。"}),         // text_note
	}
	ff := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{0: page})}
	res, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
	if err != nil {
		t.Fatalf("CrawlOnce: %v", err)
	}
	if res.Inserted != 3 || res.Resources != 0 || res.Hints != 1 {
		t.Fatalf("Inserted=%d Resources=%d Hints=%d, 期望 3/0/1", res.Inserted, res.Resources, res.Hints)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM discovered_resources`); got != 0 {
		t.Errorf("discovered_resources = %d, 期望 0（文本三类永不产资源）", got)
	}

	rows, err := s.DB().QueryContext(ctx, textClassQuery, src)
	if err != nil {
		t.Fatalf("重建查询: %v", err)
	}
	defer rows.Close()
	got := map[string]int{}
	for rows.Next() {
		var class string
		var n int
		if err := rows.Scan(&class, &n); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got[class] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	want := map[string]int{"text_listing": 1, "unknown_text": 1, "text_note": 1}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("JOIN 重建结果 = %v, 期望 %v", got, want)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM listing_hints WHERE source_id = ?`, src); got != 1 {
		t.Errorf("listing_hints = %d, 期望 1", got)
	}
}

// TestR3ListingHintFailureRollsBackWholePage 验证原子性：listing_hints 写不进去时整页回滚
// （消息行不留、资源行不留、crawl_state.next_offset 不动）。
func TestR3ListingHintFailureRollsBackWholePage(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7106)
	ctx := context.Background()

	// 把 listing_hints 改名，模拟「线索写入失败」这一环。
	if _, err := s.DB().ExecContext(ctx,
		`ALTER TABLE listing_hints RENAME TO listing_hints_off`); err != nil {
		t.Fatalf("制造注入失败: %v", err)
	}

	// 一页里先放一条能正常写资源的视频，再放一条要写线索的清单：
	// 若没有整页事务，视频那三写会残留。
	page := []PageEntry{
		docPE(950, 777, 4096, "k-01.mp4", "video/mp4"),
		pe(949, MsgFacts{Text: "第1集.mp4\n第2集.mkv"}, "https://t.me/abc/7"),
	}
	ff := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{0: page})}
	res, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
	if err == nil {
		t.Fatalf("期望注入失败返回 error，实际 nil（Stopped=%q）", res.Stopped)
	}
	if res.Stopped != StoppedError {
		t.Errorf("Stopped = %q, 期望 %q", res.Stopped, StoppedError)
	}

	if got := count(t, s, `SELECT COUNT(*) FROM indexed_messages WHERE source_id = ?`, src); got != 0 {
		t.Errorf("indexed_messages = %d, 期望 0（整页回滚，消息行也不留）", got)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM discovered_resources`); got != 0 {
		t.Errorf("discovered_resources = %d, 期望 0（同页视频资源也回滚）", got)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM resource_sources`); got != 0 {
		t.Errorf("resource_sources = %d, 期望 0", got)
	}
	cs, ok, err2 := s.LoadCrawlState(ctx, src)
	if err2 != nil || !ok {
		t.Fatalf("LoadCrawlState: %v ok=%v", err2, ok)
	}
	if cs.NextOffset != 0 {
		t.Errorf("crawl_state.next_offset = %d, 期望 0（未推进）", cs.NextOffset)
	}
}

// ---------------------------------------------------------------------------
// 接口缝的自守：错误分类只看 errors.As/Is，不看错误文本
// ---------------------------------------------------------------------------

// TestErrorsAreTypedNotStrings 验证三种错误都能被类型化判定（防止有人日后改成字符串匹配）。
func TestErrorsAreTypedNotStrings(t *testing.T) {
	var flood *ErrFloodWait
	if !errors.As(error(&ErrFloodWait{Seconds: 9}), &flood) || flood.Seconds != 9 {
		t.Errorf("ErrFloodWait 不能用 errors.As 取 Seconds")
	}
	if !errors.Is(ErrChannelPrivate, ErrChannelPrivate) {
		t.Errorf("ErrChannelPrivate 不是可用 errors.Is 判定的哨兵")
	}
	if !errors.Is(ErrChannelInvalid, ErrChannelInvalid) {
		t.Errorf("ErrChannelInvalid 不是可用 errors.Is 判定的哨兵")
	}
	// 走一遍真实包装路径，确保 errors.Is 能穿过 %w / Unwrap 命中。
	if !errors.Is(fmtWrap(ErrChannelPrivate), ErrChannelPrivate) {
		t.Errorf("包装后的 ErrChannelPrivate 不能被 errors.Is 命中")
	}
}

// fmtWrap 用 %w 包装一个错误（模拟真实调用链里的包装）。
func fmtWrap(err error) error { return &wrappedErr{err} }

// wrappedErr 是极简包装器。
type wrappedErr struct{ err error }

// Error 实现 error。
func (w *wrappedErr) Error() string { return "wrap: " + w.err.Error() }

// Unwrap 支持 errors.Is / errors.As 下钻。
func (w *wrappedErr) Unwrap() error { return w.err }

// itoa 是测试里用的简版整数转字符串（避免与生产代码 helper 混淆）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		return "-" + string(b)
	}
	return string(b)
}

// ---------------------------------------------------------------------------
// R6：parseStatusOf 真实枚举 + 状态写入失败不许静默
// ---------------------------------------------------------------------------

// TestR6ParseStatusOfMapping 钉住 v3 的真实落库值（R6-1.6）。
func TestR6ParseStatusOfMapping(t *testing.T) {
	cases := map[MsgClass]ParseStatus{
		ClassVideo:       ParseOK,
		ClassAudio:       ParseOK,
		ClassDocument:    ParseOK,
		ClassPhoto:       ParseOK,
		ClassUnknownText: ParseNeedsReview,
		ClassTextListing: ParseSkippedListing,
		ClassTextNote:    ParseSkippedListing,
		ClassWebpage:     ParseSkip,
	}
	for class, want := range cases {
		if got := parseStatusOf(class); got != want {
			t.Errorf("parseStatusOf(%q) = %q, 期望 %q", class, got, want)
		}
	}
	// 落库值字面量也钉一下，防止有人把常量改回去而 CHECK 仍能接受。
	if string(ParseNeedsReview) != "needs_review" || string(ParseSkippedListing) != "skipped_listing" {
		t.Fatalf("新枚举字面量 = %q / %q", ParseNeedsReview, ParseSkippedListing)
	}
	if string(AccessUnresolvable) != "unresolvable" || string(AccessStaleHash) != "stale_hash" {
		t.Fatalf("新 access 枚举字面量 = %q / %q", AccessUnresolvable, AccessStaleHash)
	}
}

// TestR6AccessPersistErrorNotSwallowed R6-2：状态写库失败必须上抛，不再被 `_ =` 吞掉。
//
// 失败注入不靠测试钩子：在库上放一个 BEFORE UPDATE 触发器直接 RAISE(ABORT)，
// 于是 setAccessStatus 必然失败。若代码仍是 `_ = c.setAccessStatus(...)`，
// 返回的错误里就不会出现触发器那句话（只有原始的 ErrChannelPrivate）。
func TestR6AccessPersistErrorNotSwallowed(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7201)
	ctx := context.Background()

	if _, err := s.DB().ExecContext(ctx, `
CREATE TRIGGER r6_block_source_update BEFORE UPDATE ON source_channels
BEGIN SELECT RAISE(ABORT, 'r6-blocked: simulated write failure'); END;`); err != nil {
		t.Fatalf("建触发器: %v", err)
	}

	ff := &fakeFetcher{err: ErrChannelPrivate}
	_, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
	if err == nil {
		t.Fatalf("写库失败必须返回错误，但它返回了 nil")
	}
	if !strings.Contains(err.Error(), "r6-blocked") {
		t.Fatalf("错误里没有写库失败的原因（说明被静默吞掉了）: %v", err)
	}
	if !errors.Is(err, ErrChannelPrivate) {
		t.Fatalf("原始错误必须仍在 errors.Is 链上: %v", err)
	}
	t.Logf("写库失败的上抛错误: %v", err)

	// 触发器挡掉的写法确实没落库（源仍是 unknown），证明我们没在骗自己。
	var status string
	if err := s.DB().QueryRowContext(ctx,
		`SELECT access_status FROM source_channels WHERE id = ?`, src).Scan(&status); err != nil {
		t.Fatalf("读状态: %v", err)
	}
	if status != string(AccessUnknown) {
		t.Fatalf("被挡住后 access_status = %q, 期望仍是 unknown", status)
	}
}
