package telegram

import (
	"strings"
	"testing"

	"github.com/gotd/td/tg"
)

// docWithVideo 造一个「视频文档」的媒体，用于测试命名。
func docWithVideo() tg.MessageMediaClass {
	return &tg.MessageMediaDocument{
		Document: &tg.Document{
			MimeType: "video/mp4",
			Attributes: []tg.DocumentAttributeClass{
				&tg.DocumentAttributeVideo{},
			},
		},
	}
}

// TestPrettyNameKeepsRealName 上传时的真实文件名必须原样保留，
// 哪怕它本身就是日期风格（频道常见「12月19日 (4)(6).mp4」）。
func TestPrettyNameKeepsRealName(t *testing.T) {
	cases := []string{
		"12月19日 (4)(6).mp4",
		"1-2.mp4",
		"第十三集.mp4",
		"wall3.jpg",
		"中榜啼鸣1珍藏版 (1)(00h00m00s-00h02m35s).mp4",
	}
	for _, name := range cases {
		if got := prettyName(name, docWithVideo(), "随便一段文案 #《剧名》EP1", 100, "video/mp4"); got != name {
			t.Fatalf("prettyName(%q) = %q, want the original name", name, got)
		}
	}
}

// TestPrettyNameUsesCaptionWhenMissing 文档 ID 顶替的名字（纯数字）要换成消息文案。
func TestPrettyNameUsesCaptionWhenMissing(t *testing.T) {
	got := prettyName("5120798200311056419.mp4", docWithVideo(), "😀😀😀😀 #《琼明神女录 黄豆版》 EP3", 6193, "video/mp4")
	want := "《琼明神女录 黄豆版》 EP3.mp4"
	if got != want {
		t.Fatalf("prettyName = %q, want %q", got, want)
	}
}

// TestPrettyNameCaptionFirstLineOnly 文案有多行时只取第一行（后面多是推广词）。
func TestPrettyNameCaptionFirstLineOnly(t *testing.T) {
	got := prettyName("1234567890123456789.mp4", docWithVideo(), "第一集\n加群 @xxx 免费看全集", 42, "video/mp4")
	if got != "第一集.mp4" {
		t.Fatalf("prettyName = %q, want 第一集.mp4", got)
	}
}

// TestPrettyNameCaptionSanitized 非法字符换成下划线、超长截断。
func TestPrettyNameCaptionSanitized(t *testing.T) {
	got := prettyName("1234567890123456789.mp4", docWithVideo(), `第1集: 她/他 的故事?`, 43, "video/mp4")
	if strings.ContainsAny(got, `/:?`) {
		t.Fatalf("prettyName = %q, want illegal chars replaced", got)
	}
	if !strings.HasSuffix(got, ".mp4") {
		t.Fatalf("prettyName = %q, want .mp4 suffix", got)
	}

	long := strings.Repeat("剧", captionNameLimit+20)
	got = prettyName("1234567890123456789.mp4", docWithVideo(), long, 44, "video/mp4")
	stem := strings.TrimSuffix(got, ".mp4")
	if n := len([]rune(stem)); n > captionNameLimit {
		t.Fatalf("caption stem = %d runes, want <= %d", n, captionNameLimit)
	}
}

// TestPrettyNameFallsBackToMessageID 文案也没有时退回 类型_消息ID，绝不出现日期。
func TestPrettyNameFallsBackToMessageID(t *testing.T) {
	got := prettyName("5120798200311056419.mp4", docWithVideo(), "   ", 6193, "video/mp4")
	if got != "video_6193.mp4" {
		t.Fatalf("prettyName = %q, want video_6193.mp4", got)
	}

	// 只有表情的文案也算空，仍走消息 ID。
	got = prettyName("5120798200311056419.jpg", &tg.MessageMediaPhoto{}, "😀😀😀", 7, "image/jpeg")
	if got != "photo_7.jpg" {
		t.Fatalf("prettyName = %q, want photo_7.jpg", got)
	}
}
