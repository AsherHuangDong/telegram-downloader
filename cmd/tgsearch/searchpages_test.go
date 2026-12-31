package main

// searchpages_test.go：旧模式翻页内核的口径（不触网，全部用假 fetch）。
//
// 钉住四件事：
//   1. 跨页去重按「会话 + 消息 ID」，不同会话同 ID 不许合并；
//   2. 第 1 页失败整单失败、第 2 页起失败只降级（已拿到的照常返回）；
//   3. 游标生成/解析往返，且「不是本会话的游标」必须被拒（不许拿全局游标翻会话内）；
//   4. hasMore 与 nextCursor 自洽：到底了给空串，翻不下去了不许留 hasMore=true。

import (
	"errors"
	"testing"

	"github.com/pczx/telegram-downloader/internal/telegram"
)

func fakeHit(chatID int64, id int) telegram.SearchHit {
	return telegram.SearchHit{
		ChatID:   chatID,
		ChatName: "频道" + string(rune('A'+id%26)),
		ChatKind: "channel",
		Message:  telegram.Message{ID: id, Date: 1700000000 + id, Text: "t"},
	}
}

func TestClampOldModePages(t *testing.T) {
	cases := map[int]int{-3: 1, 0: 1, 1: 1, 2: 2, 10: 10, 11: 10, 9999: 10}
	for in, want := range cases {
		if got := clampOldModePages(in); got != want {
			t.Fatalf("clampOldModePages(%d)=%d, 期望 %d", in, got, want)
		}
	}
}

func TestChatCursorRoundTrip(t *testing.T) {
	cur := formatChatCursor(123, 456)
	if cur != "0|123|chat|456" {
		t.Fatalf("会话内游标格式不对: %q", cur)
	}
	off, ok := parseChatCursor(cur, 123)
	if !ok || off != 456 {
		t.Fatalf("往返失败: off=%d ok=%v", off, ok)
	}
	// 空 offset / 空 chatId 一律给空串，别产出「能解析但没意义」的游标。
	if formatChatCursor(123, 0) != "" || formatChatCursor(0, 456) != "" {
		t.Fatal("零值不该产出游标")
	}
}

func TestChatCursorRejectsForeignCursor(t *testing.T) {
	// 全局游标不能当会话内游标用（锚点会落到别的会话的消息 ID 上）。
	global := "1798314621|3472522363|channel|3835748"
	if _, ok := parseChatCursor(global, 3472522363); ok {
		t.Fatal("全局游标被当成了会话内游标")
	}
	// 别的会话的会话内游标也不行。
	if _, ok := parseChatCursor("0|999|chat|456", 123); ok {
		t.Fatal("别的会话的游标被接受了")
	}
	// 垃圾串与空串。
	for _, s := range []string{"", "  ", "abc", "0|123|chat"} {
		if _, ok := parseChatCursor(s, 123); ok {
			t.Fatalf("垃圾游标 %q 被接受了", s)
		}
	}
}

func TestParseCursorForOldModeWarns(t *testing.T) {
	// 全局模式：合法游标回填三段，垃圾游标告警且不回填。
	q, warn := parseCursorForOldMode("1798314621|3472522363|channel|3835748", true, 0)
	if warn != "" || q.OffsetRate != 1798314621 || q.OffsetPeerID != 3472522363 || q.OffsetPeerKind != "channel" || q.OffsetID != 3835748 {
		t.Fatalf("全局游标回填不对: q=%+v warn=%q", q, warn)
	}
	if _, warn = parseCursorForOldMode("garbage", true, 0); warn == "" {
		t.Fatal("垃圾游标应告警")
	}
	// 会话内模式：本会话游标可用，全局游标告警。
	if q, warn = parseCursorForOldMode("0|123|chat|456", false, 123); warn != "" || q.OffsetID != 456 {
		t.Fatalf("会话内游标回填不对: q=%+v warn=%q", q, warn)
	}
	if _, warn = parseCursorForOldMode("1798314621|3472522363|channel|3835748", false, 123); warn == "" {
		t.Fatal("全局游标在会话内模式应告警")
	}
	// 不带游标：什么都不说（保持改动前的静默行为）。
	if q, warn = parseCursorForOldMode("  ", false, 123); warn != "" || q.OffsetID != 0 {
		t.Fatalf("空游标不该告警: q=%+v warn=%q", q, warn)
	}
}

func TestSearchPagesDedupAcrossPages(t *testing.T) {
	pages := []telegram.SearchPage{
		{Hits: []telegram.SearchHit{fakeHit(1, 101), fakeHit(1, 102)}, HasMore: true, OldestID: 102, Scanned: 100, Total: 900},
		// 页边界上服务端会重复吐 102。
		{Hits: []telegram.SearchHit{fakeHit(1, 102), fakeHit(1, 103)}, HasMore: true, OldestID: 103, Scanned: 100, Total: 900},
		{Hits: []telegram.SearchHit{fakeHit(1, 103), fakeHit(1, 104)}, HasMore: false, OldestID: 104, Scanned: 100, Total: 900},
	}
	var offsets []int
	i := 0
	res, err := searchPages(telegram.SearchQuery{ChatID: 1, Limit: 100}, false, 5, func(q telegram.SearchQuery) (telegram.SearchPage, error) {
		offsets = append(offsets, q.OffsetID)
		p := pages[i]
		i++
		return p, nil
	})
	if err != nil {
		t.Fatalf("不该失败: %v", err)
	}
	if len(res.hits) != 4 {
		t.Fatalf("去重后应有 4 条，实际 %d", len(res.hits))
	}
	for j, want := range []int{101, 102, 103, 104} {
		if res.hits[j].ID != want {
			t.Fatalf("第 %d 条 ID=%d，期望 %d", j, res.hits[j].ID, want)
		}
	}
	// 三页的起点：第一页 0，之后用上一页的 oldestId。
	if len(offsets) != 3 || offsets[0] != 0 || offsets[1] != 102 || offsets[2] != 103 {
		t.Fatalf("翻页起点不对: %v", offsets)
	}
	if res.pages != 3 || res.scanned != 300 || res.total != 900 {
		t.Fatalf("计数不对: pages=%d scanned=%d total=%d", res.pages, res.scanned, res.total)
	}
	if res.more || res.next != "" {
		t.Fatalf("到底了不该再给游标: more=%v next=%q", res.more, res.next)
	}
}

func TestSearchPagesDedupKeepsSameIDInOtherChat(t *testing.T) {
	page := telegram.SearchPage{Hits: []telegram.SearchHit{fakeHit(1, 7), fakeHit(2, 7)}, HasMore: false}
	res, err := searchPages(telegram.SearchQuery{Limit: 50}, false, 3, func(telegram.SearchQuery) (telegram.SearchPage, error) {
		return page, nil
	})
	if err != nil {
		t.Fatalf("不该失败: %v", err)
	}
	if len(res.hits) != 2 {
		t.Fatalf("跨会话同 ID 不该被去重，实际 %d 条", len(res.hits))
	}
}

func TestSearchPagesPartialFailureKeepsHits(t *testing.T) {
	boom := errors.New("rpc: FLOOD_WAIT_12")
	i := 0
	res, err := searchPages(telegram.SearchQuery{ChatID: 1, Limit: 100}, false, 5, func(telegram.SearchQuery) (telegram.SearchPage, error) {
		i++
		if i == 1 {
			return telegram.SearchPage{Hits: []telegram.SearchHit{fakeHit(1, 11), fakeHit(1, 12)}, HasMore: true, OldestID: 12, Scanned: 40, Total: 500}, nil
		}
		return telegram.SearchPage{}, boom
	})
	if err != nil {
		t.Fatalf("第 2 页失败不该整单失败: %v", err)
	}
	if len(res.hits) != 2 || res.pages != 1 {
		t.Fatalf("应保留已拿到的 2 条 / 1 页，实际 hits=%d pages=%d", len(res.hits), res.pages)
	}
	if res.softErr == nil || !errors.Is(res.softErr, boom) {
		t.Fatalf("softErr 应带回原始错误，实际 %v", res.softErr)
	}
	// 第 1 页说还有下一页，所以游标必须留着，调用方才能续翻。
	if !res.more || res.next != "0|1|chat|12" {
		t.Fatalf("软失败后游标不对: more=%v next=%q", res.more, res.next)
	}
	if res.scanned != 40 || res.total != 500 {
		t.Fatalf("软失败页不该计数: scanned=%d total=%d", res.scanned, res.total)
	}
}

func TestSearchPagesFirstPageFailureIsError(t *testing.T) {
	boom := errors.New("没登录")
	res, err := searchPages(telegram.SearchQuery{Limit: 10}, false, 3, func(telegram.SearchQuery) (telegram.SearchPage, error) {
		return telegram.SearchPage{}, boom
	})
	if err == nil || !errors.Is(err, boom) {
		t.Fatalf("第 1 页失败应整单失败并带回原因，实际 %v", err)
	}
	if res.pages != 0 || len(res.hits) != 0 || res.softErr != nil {
		t.Fatalf("第 1 页失败不该留下半截结果: pages=%d hits=%d", res.pages, len(res.hits))
	}
}

func TestSearchPagesGlobalCursorAdvances(t *testing.T) {
	var got []telegram.SearchQuery
	i := 0
	res, err := searchPages(telegram.SearchQuery{ChatID: 0, Limit: 100}, true, 4, func(q telegram.SearchQuery) (telegram.SearchPage, error) {
		got = append(got, q)
		i++
		if i == 1 {
			return telegram.SearchPage{
				Hits: []telegram.SearchHit{fakeHit(7, 21)}, HasMore: true,
				NextRate: 1798314621, NextPeerID: 3472522363, NextPeerKind: "channel", NextOffsetID: 3835748,
				Scanned: 100, Total: 11529,
			}, nil
		}
		return telegram.SearchPage{Hits: []telegram.SearchHit{fakeHit(7, 22)}, HasMore: false, Scanned: 100}, nil
	})
	if err != nil {
		t.Fatalf("不该失败: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("应翻 2 页，实际 %d", len(got))
	}
	if got[1].OffsetRate != 1798314621 || got[1].OffsetPeerID != 3472522363 || got[1].OffsetPeerKind != "channel" || got[1].OffsetID != 3835748 {
		t.Fatalf("第 2 页没用上一页的游标: %+v", got[1])
	}
	if res.pages != 2 || len(res.hits) != 2 || res.total != 11529 {
		t.Fatalf("合并计数不对: pages=%d hits=%d total=%d", res.pages, len(res.hits), res.total)
	}
	if res.more || res.next != "" {
		t.Fatalf("到底了不该再给游标: more=%v next=%q", res.more, res.next)
	}
}

func TestSearchPagesGlobalEmitsCursorWhenMore(t *testing.T) {
	i := 0
	res, err := searchPages(telegram.SearchQuery{Limit: 100}, true, 1, func(telegram.SearchQuery) (telegram.SearchPage, error) {
		i++
		return telegram.SearchPage{
			Hits: []telegram.SearchHit{fakeHit(7, 21)}, HasMore: true,
			NextRate: 1798314621, NextPeerID: 3472522363, NextPeerKind: "channel", NextOffsetID: 3835748,
		}, nil
	})
	if err != nil {
		t.Fatalf("不该失败: %v", err)
	}
	if !res.more || res.next != "1798314621|3472522363|channel|3835748" {
		t.Fatalf("还有下一页时必须给全局游标: more=%v next=%q", res.more, res.next)
	}
	if i != 1 {
		t.Fatalf("-pages 1 只该调一次 fetch，实际 %d", i)
	}
}

func TestSearchPagesNoCursorWithHasMoreStops(t *testing.T) {
	// 服务端说还有，但没给任何游标（peer/offset 全 0）：翻不下去了，不许留 hasMore=true。
	calls := 0
	res, err := searchPages(telegram.SearchQuery{ChatID: 1, Limit: 100}, false, 5, func(telegram.SearchQuery) (telegram.SearchPage, error) {
		calls++
		return telegram.SearchPage{Hits: []telegram.SearchHit{fakeHit(1, 31)}, HasMore: true, OldestID: 0}, nil
	})
	if err != nil {
		t.Fatalf("不该失败: %v", err)
	}
	if calls != 1 || res.more || res.next != "" {
		t.Fatalf("无游标时应停: calls=%d more=%v next=%q", calls, res.more, res.next)
	}

	calls = 0
	res2, err := searchPages(telegram.SearchQuery{Limit: 100}, true, 5, func(telegram.SearchQuery) (telegram.SearchPage, error) {
		calls++
		return telegram.SearchPage{Hits: []telegram.SearchHit{fakeHit(1, 31)}, HasMore: true}, nil
	})
	if err != nil {
		t.Fatalf("全局无游标不该失败: %v", err)
	}
	if calls != 1 || res2.more || res2.next != "" {
		t.Fatalf("全局无游标应停在第一页且置 hasMore=false: calls=%d more=%v next=%q", calls, res2.more, res2.next)
	}
}
