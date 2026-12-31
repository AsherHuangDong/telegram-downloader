package telegram

// resource_search_test.go 只测搜索内核里不需要网络的部分：参数归一化/校验、
// 一页横跨多频道时的分组、游标编解码。真搜索腿靠真机验证（见 SKILL 的 Phase E 一节）。

import (
	"testing"

	"github.com/pczx/telegram-downloader/internal/searchindex"
)

func TestResourceSearchOptionsNormalize(t *testing.T) {
	got := ResourceSearchOptions{Query: "  短剧  "}.Normalize()
	if got.Query != "短剧" {
		t.Fatalf("Query 没去掉空白：%q", got.Query)
	}
	if got.Scope != SearchScopeAll {
		t.Fatalf("空 scope 应为 all，得到 %q", got.Scope)
	}
	if got.Pages != 2 || got.Limit != 100 || got.MaxChats != 200 {
		t.Fatalf("默认值不对：pages=%d limit=%d maxChats=%d", got.Pages, got.Limit, got.MaxChats)
	}

	big := ResourceSearchOptions{Scope: " JOINED ", Pages: 999, Limit: 9999}.Normalize()
	if big.Scope != SearchScopeJoined {
		t.Fatalf("scope 应小写去空白，得到 %q", big.Scope)
	}
	if big.Pages != 20 || big.Limit != 100 {
		t.Fatalf("上限没夹住：pages=%d limit=%d", big.Pages, big.Limit)
	}
}

func TestResourceSearchOptionsValidate(t *testing.T) {
	if err := (ResourceSearchOptions{Query: ""}).Validate(); err == nil {
		t.Fatal("空关键词应报错")
	}
	if err := (ResourceSearchOptions{Query: "x", Scope: "bogus"}).Validate(); err == nil {
		t.Fatal("非法 scope 应报错")
	}
	for _, s := range []string{SearchScopeChannels, SearchScopeJoined, SearchScopeAll} {
		if err := (ResourceSearchOptions{Query: "x", Scope: s}).Validate(); err != nil {
			t.Fatalf("scope=%s 不该报错：%v", s, err)
		}
	}
}

func TestGroupByChatSplitsAcrossChannels(t *testing.T) {
	entries := []searchindex.PageEntry{
		{MessageID: 1, ChatID: -100111},
		{MessageID: 2, ChatID: -100222},
		{MessageID: 3, ChatID: -100111},
	}
	got := groupByChat(entries)
	if len(got) != 2 {
		t.Fatalf("分组数 = %d, want 2", len(got))
	}
	if len(got[-100111]) != 2 || len(got[-100222]) != 1 {
		t.Fatalf("分组内容错了：%+v", got)
	}
}

func TestSearchCursorFormatParse(t *testing.T) {
	in := SearchCursor{Rate: 1735660000, PeerID: 4350770363, PeerKind: "channel", OffsetID: 46154}
	if out := ParseSearchCursor(FormatSearchCursor(in)); out != in {
		t.Fatalf("round trip 变了：%+v → %+v", in, out)
	}
	if FormatSearchCursor(SearchCursor{}) != "" {
		t.Fatal("零游标应编成空串")
	}
	for _, s := range []string{"", "abc", "1|2|channel"} {
		if got := ParseSearchCursor(s); got != (SearchCursor{}) {
			t.Fatalf("ParseSearchCursor(%q) 应为零值，得到 %+v", s, got)
		}
	}
}
