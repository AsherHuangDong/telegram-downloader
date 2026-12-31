package main

// searchcmd_test.go 只测命令行的纯函数部分（游标编解码走 telegram 包的导出实现，
// 这里只验证「命令行拿到的字符串能原样回传」这一契约）。
// 网络腿（messages.searchGlobal / messages.search）靠真机验证，不在这里造假连接。

import (
	"testing"

	"github.com/pczx/telegram-downloader/internal/telegram"
)

func TestSearchCursorRoundTrip(t *testing.T) {
	in := telegram.SearchCursor{Rate: 1735660000, PeerID: 4350770363, PeerKind: "channel", OffsetID: 46154}
	enc := telegram.FormatSearchCursor(in)
	out := telegram.ParseSearchCursor(enc)
	if out != in {
		t.Fatalf("round trip 变了：%+v → %q → %+v", in, enc, out)
	}
}

func TestSearchCursorParseRejectsGarbage(t *testing.T) {
	for _, s := range []string{"", "  ", "abc", "1|2|channel", "1|2|channel|3|4"} {
		if got := telegram.ParseSearchCursor(s); got != (telegram.SearchCursor{}) {
			t.Fatalf("ParseSearchCursor(%q) = %+v, want 零值", s, got)
		}
	}
}

func TestFormatSearchCursorEmpty(t *testing.T) {
	if got := telegram.FormatSearchCursor(telegram.SearchCursor{}); got != "" {
		t.Fatalf("零游标应编成空串，得到 %q", got)
	}
}
