package telegram

// search_cursor_test.go 钉住「继续翻页的游标怎么来」这一条：rate 必须取服务端给的 next_rate，
// 完整结果（没有 next_rate）时不能给游标。
//
// 为什么值得单独测：2027-01-02 真机报障「点继续翻页，数据没有任何更新」。查下来是游标里的
// rate 用了末条命中的日期，服务端不认——首页 15 条、hasMore 真，翻第二页直接 0 条。
// 这类错在单测里看不见（没有网络），所以把「游标由什么决定」抽成纯函数 cursorFor 钉死。

import (
	"testing"

	"github.com/gotd/td/tg"
)

// TestCursorForUsesServerNextRate：分片结果有 next_rate 时，游标 rate 必须是它。
func TestCursorForUsesServerNextRate(t *testing.T) {
	slice := &tg.MessagesMessagesSlice{
		Count:    3456,
		NextRate: 1798820908,
	}
	cur, more := cursorFor(slice, 75232, 6032480017, "channel")
	if !more {
		t.Fatal("分片 + 有 next_rate + 有末条定位，应该还能续翻")
	}
	if cur.Rate != 1798820908 {
		t.Fatalf("游标 rate 应取服务端 next_rate，实际 %d", cur.Rate)
	}
	if cur.OffsetID != 75232 || cur.PeerID != 6032480017 || cur.PeerKind != "channel" {
		t.Fatalf("游标的 peer/id 应取本页末条，实际 %+v", cur)
	}
}

// TestCursorForCompleteResultHasNoCursor：一次返回全部命中（MessagesMessages）时没有下一页，
// 游标必须为零值——否则界面会一直挂着「继续翻页」，点下去只能拿到空页。
func TestCursorForCompleteResultHasNoCursor(t *testing.T) {
	done := &tg.MessagesMessages{Messages: []tg.MessageClass{&tg.Message{ID: 1, Date: 1798539803, PeerID: &tg.PeerChannel{ChannelID: 6032480017}}}}
	cur, more := cursorFor(done, 2161, 6032480017, "channel")
	if more {
		t.Fatal("完整结果不该说还有下一页")
	}
	if cur != (SearchCursor{}) {
		t.Fatalf("完整结果应给零值游标，实际 %+v", cur)
	}
}

// TestCursorForSliceWithoutNextRate：分片但 next_rate 为 0（服务端没给继续点），同样不能给游标。
func TestCursorForSliceWithoutNextRate(t *testing.T) {
	slice := &tg.MessagesMessagesSlice{Count: 100}
	if cur, more := cursorFor(slice, 22, 6032480017, "channel"); more || cur != (SearchCursor{}) {
		t.Fatalf("没有 next_rate 时不该给游标，实际 more=%v cur=%+v", more, cur)
	}
}

// TestCursorForNeedsAnchor：有 next_rate 但拿不到末条 peer/id 时，游标用不了，不能报「还有下一页」。
func TestCursorForNeedsAnchor(t *testing.T) {
	slice := &tg.MessagesMessagesSlice{Count: 100, NextRate: 1798820908}
	if _, more := cursorFor(slice, 0, 6032480017, "channel"); more {
		t.Fatal("没有末条消息 id 时不该说还有下一页")
	}
	if _, more := cursorFor(slice, 22, 0, ""); more {
		t.Fatal("没有末条 peer 时不该说还有下一页")
	}
}
