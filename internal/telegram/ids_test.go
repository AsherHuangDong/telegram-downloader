package telegram

import "testing"

// 全 ID 与裸 ID 的换算必须互逆，且不误伤用户 ID / 普通群 ID / 已经是裸 ID 的值。
func TestChannelIDNormalize(t *testing.T) {
	cases := []struct {
		in      int64
		raw     int64
		isChann bool
	}{
		{in: -1004350770363, raw: 4350770363, isChann: true}, // @youzidj（实测）
		{in: -1003918995486, raw: 3918995486, isChann: true}, // 私有采集来源（实测）
		{in: -1001006503122, raw: 1006503122, isChann: true}, // @durov（实测）
		{in: 4350770363, raw: 4350770363, isChann: true},     // 已是裸 ID
		{in: -123456789, raw: -123456789, isChann: false},    // 普通群
		{in: 777000, raw: 777000, isChann: false},            // 用户
		{in: 0, raw: 0, isChann: false},                      // 空值
	}
	for _, c := range cases {
		got := ChannelRawID(c.in)
		if got != c.raw {
			t.Fatalf("ChannelRawID(%d)=%d 期望 %d", c.in, got, c.raw)
		}
		if c.isChann && got > 0 {
			if back := ChannelFullID(got); back != c.in && c.in < 0 {
				t.Fatalf("ChannelFullID(%d)=%d 期望 %d（应与入参互逆）", got, back, c.in)
			}
		}
	}
}

// 负数但不是频道全 ID 的值不能被折成"裸 ID"，否则普通群会被当成频道去解析。
func TestChannelRawIDLeavesGroupIDs(t *testing.T) {
	for _, id := range []int64{-1, -100, -123456789, -999999999999} {
		if got := ChannelRawID(id); got != id {
			t.Fatalf("ChannelRawID(%d)=%d，普通群 ID 不应被改写", id, got)
		}
	}
}
