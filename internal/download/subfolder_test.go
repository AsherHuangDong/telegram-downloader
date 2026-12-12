package download

import (
	"strings"
	"testing"
)

func TestSubfolderName(t *testing.T) {
	cases := []struct {
		name     string
		chatName string
		chatID   int64
		want     string
	}{
		{"普通名称", "黄瓜漫剧", 1, "黄瓜漫剧"},
		// 会话名里常带竖线、冒号等 Windows 非法字符，必须清理。
		{"非法字符", `黄瓜漫剧|黄果短剧|AI短剧魔改`, 1, "黄瓜漫剧_黄果短剧_AI短剧魔改"},
		{"空名回退", "   ", 12345, "chat_12345"},
		{"纯非法字符回退", "///", 678, "chat_678"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := SubfolderName(c.chatName, c.chatID)
			if got != c.want {
				t.Fatalf("SubfolderName(%q, %d) = %q，期望 %q", c.chatName, c.chatID, got, c.want)
			}
		})
	}
}

func TestSubfolderNameTruncates(t *testing.T) {
	long := strings.Repeat("很长的会话名", 20)
	got := SubfolderName(long, 1)
	if len(got) > 60 {
		t.Fatalf("子目录名应截断到 60 字节以内，实际 %d", len(got))
	}
	if got == "" {
		t.Fatal("截断后不应为空")
	}
}