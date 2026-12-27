package telegram

import (
	"testing"

	"github.com/gotd/td/tg"
)

func TestTextLinksFromEntities(t *testing.T) {
	// 😀 是 1 个码点但 2 个 UTF-16 码元：实体给的偏移是码元，输出要换成码点。
	text := "😀 看图 https://t.me/xck999/123 好看"
	links := textLinks(text, []tg.MessageEntityClass{
		&tg.MessageEntityURL{Offset: 6, Length: 23},
	})
	if len(links) != 1 {
		t.Fatalf("应该解析出 1 条链接，实际 %d 条", len(links))
	}
	got := links[0]
	if got.Text != "https://t.me/xck999/123" {
		t.Fatalf("链接文字不对：%q", got.Text)
	}
	if got.URL != "https://t.me/xck999/123" || got.Kind != LinkKindTG {
		t.Fatalf("链接地址/种类不对：%+v", got)
	}
	runes := []rune(text)
	if string(runes[got.Offset:got.Offset+got.Length]) != got.Text {
		t.Fatalf("偏移按码点算才对：offset=%d length=%d", got.Offset, got.Length)
	}
}

func TestTextLinksTextURLAndMention(t *testing.T) {
	text := "点这里下载 @abc_channel"
	links := textLinks(text, []tg.MessageEntityClass{
		&tg.MessageEntityTextURL{Offset: 0, Length: 5, URL: "https://t.me/abc/7"},
		&tg.MessageEntityMention{Offset: 6, Length: 12},
	})
	if len(links) != 2 {
		t.Fatalf("应该解析出 2 条链接，实际 %d 条：%+v", len(links), links)
	}
	if links[0].Text != "点这里下载" || links[0].URL != "https://t.me/abc/7" || links[0].Kind != LinkKindTG {
		t.Fatalf("隐藏链接解析不对：%+v", links[0])
	}
	if links[1].Text != "@abc_channel" || links[1].URL != "https://t.me/abc_channel" {
		t.Fatalf("@用户名解析不对：%+v", links[1])
	}
}

func TestTextLinksBareFallback(t *testing.T) {
	text := "推荐 t.me/abc/12 和 @some_chan 看看"
	links := textLinks(text, nil)
	if len(links) != 2 {
		t.Fatalf("兜底应该抓到 2 条，实际 %d 条：%+v", len(links), links)
	}
	runes := []rune(text)
	for _, item := range links {
		if string(runes[item.Offset:item.Offset+item.Length]) != item.Text {
			t.Fatalf("兜底偏移不对：%+v", item)
		}
	}
	if links[0].URL != "https://t.me/abc/12" || links[0].Kind != LinkKindTG {
		t.Fatalf("兜底 t.me 链接不对：%+v", links[0])
	}
	if links[1].URL != "https://t.me/some_chan" || links[1].Kind != LinkKindTG {
		t.Fatalf("兜底 @用户名不对：%+v", links[1])
	}
}

func TestTextLinksSkipsWordPrefix(t *testing.T) {
	// 邮箱域名里的 t.me 不该被当成会话链接。
	links := textLinks("mail: xu@t.me.com 结束", nil)
	for _, item := range links {
		if item.Kind == LinkKindTG && item.URL == "https://t.me.com" {
			t.Fatalf("邮箱域名不该被当成会话链接：%+v", item)
		}
	}
}

func TestNormalizeTextLink(t *testing.T) {
	cases := []struct {
		raw, url, kind string
		ok             bool
	}{
		{"https://t.me/name/1", "https://t.me/name/1", LinkKindTG, true},
		{"t.me/name/1", "https://t.me/name/1", LinkKindTG, true},
		{"http://www.telegram.me/name", "https://telegram.me/name", LinkKindTG, true},
		{"tg://resolve?domain=name&post=3", "https://resolve?domain=name&post=3", LinkKindTG, true},
		{"https://example.com/a", "https://example.com/a", LinkKindWeb, true},
		{"example.com/a", "", "", false},
	}
	for _, c := range cases {
		url, kind, ok := NormalizeTextLink(c.raw)
		if ok != c.ok || url != c.url || kind != c.kind {
			t.Fatalf("%s = (%q,%q,%v)，期望 (%q,%q,%v)", c.raw, url, kind, ok, c.url, c.kind, c.ok)
		}
	}
}

func TestParseChatLinkWithoutMessage(t *testing.T) {
	link, err := ParseChatLink("@abc_channel")
	if err != nil {
		t.Fatal(err)
	}
	if link.Username != "abc_channel" || link.MessageID != 0 {
		t.Fatalf("@用户名解析不对：%+v", link)
	}

	link, err = ParseChatLink("https://t.me/abc_channel")
	if err != nil {
		t.Fatal(err)
	}
	if link.Username != "abc_channel" || link.MessageID != 0 {
		t.Fatalf("只看会话的链接解析不对：%+v", link)
	}

	link, err = ParseChatLink("https://t.me/abc_channel/88")
	if err != nil {
		t.Fatal(err)
	}
	if link.MessageID != 88 {
		t.Fatalf("消息 ID 没解析出来：%+v", link)
	}

	if _, err = ParseMessageLink("https://t.me/abc_channel"); err == nil {
		t.Fatal("下载用的 ParseMessageLink 仍然要求消息 ID")
	}
}
