package service

// dialogs_telegram_test.go 守住「点线索里的链接 → 在 Telegram 里跳到那条消息」
// 这个约定：链接怎么翻译成 tg:// 深链、翻译不出来时怎么报错。
//
// 这几条是纯函数，不需要登录、不碰网络，所以可以钉死：
// 深链格式错了用户点到的是浏览器或什么都不发生，属于「报成功其实没跳」。

import (
	"testing"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

func TestTelegramDeepLink(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		deep string
		web  string
	}{
		{
			name: "公开频道消息",
			raw:  "https://t.me/abc/123",
			deep: "tg://resolve?domain=abc&post=123",
			web:  "https://t.me/abc/123",
		},
		{
			name: "省略协议",
			raw:  "t.me/abc/123",
			deep: "tg://resolve?domain=abc&post=123",
			web:  "https://t.me/abc/123",
		},
		{
			name: "带 single 参数（链接本身要原样保留给浏览器兜底）",
			raw:  "https://t.me/abc/123?single",
			deep: "tg://resolve?domain=abc&post=123",
			web:  "https://t.me/abc/123?single",
		},
		{
			name: "私有频道（t.me/c）走 privatepost",
			raw:  "https://t.me/c/1234567890/55",
			deep: "tg://privatepost?channel=1234567890&post=55",
			web:  "https://t.me/c/1234567890/55",
		},
		{
			name: "话题形态只取最后一个数字当消息号",
			raw:  "https://t.me/abc/999/123",
			deep: "tg://resolve?domain=abc&post=123",
			web:  "https://t.me/abc/999/123",
		},
		{
			name: "网页预览 /s/ 形态与公开链接同义",
			raw:  "https://t.me/s/abc/123",
			deep: "tg://resolve?domain=abc&post=123",
			web:  "https://t.me/s/abc/123",
		},
		{
			name: "只到频道、不带消息号",
			raw:  "https://t.me/abc",
			deep: "tg://resolve?domain=abc",
			web:  "https://t.me/abc",
		},
		{
			name: "tg:// 深链原样透传",
			raw:  "tg://resolve?domain=abc&post=123",
			deep: "tg://resolve?domain=abc&post=123",
			web:  "",
		},
		{
			name: "邀请链接没有深链，只能交给浏览器/客户端",
			raw:  "https://t.me/+abcdefghijklmn",
			deep: "",
			web:  "https://t.me/+abcdefghijklmn",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			deep, web, err := telegramDeepLink(c.raw)
			if err != nil {
				t.Fatalf("不该报错：%v", err)
			}
			if deep != c.deep {
				t.Fatalf("deep = %q，期望 %q", deep, c.deep)
			}
			if web != c.web {
				t.Fatalf("web = %q，期望 %q", web, c.web)
			}
		})
	}
}

// TestTelegramDeepLinkRejects 一句话说清哪类输入不该被当成可跳转的链接：
// 非 Telegram 域名、纯垃圾字符串。这类输入必须报错，而不是「装作跳过去了」。
func TestTelegramDeepLinkRejects(t *testing.T) {
	for _, raw := range []string{
		"https://example.com/abc/123",
		"随便一段文字",
		"https://t.me/",
	} {
		if _, _, err := telegramDeepLink(raw); err == nil {
			t.Fatalf("%q 不该被当成可跳转的 Telegram 链接", raw)
		}
	}
}

// TestOpenTelegramValidatesInput 守住空输入与非法链接在开窗之前就被拦下。
func TestOpenTelegramValidatesInput(t *testing.T) {
	s := &DialogService{}
	if fail := s.OpenTelegram("   "); fail == nil ||
		fail.Code != string(apperr.CodeInvalidArgument) {
		t.Fatalf("空链接应报 invalid_argument，实际 %+v", fail)
	}
	if fail := s.OpenTelegram("https://example.com/x"); fail == nil ||
		fail.Code != string(apperr.CodeInvalidArgument) {
		t.Fatalf("非 Telegram 链接应报 invalid_argument，实际 %+v", fail)
	}
}
