package download

import (
	"strings"
	"testing"

	"github.com/iyear/tdl/core/tmedia"
)

// Phase28：链接与导出页改成「在客户端里改名，下载直接用这个名字」，
// 前端填的 customName 必须压过命名模板，没填时仍按模板/原名落盘。
func TestSaveNameForPrefersCustomName(t *testing.T) {
	var m Manager
	m.template = "{{ .MessageID }}_{{ .FileName }}"
	media := &tmedia.Media{Name: "origin.mp4", Size: 100, Date: 1700000000}

	cases := []struct {
		name   string
		custom string
		want   string
	}{
		{"改过名但没写扩展名", "改名后的视频", "改名后的视频.mp4"},
		{"改过名且带扩展名", "改名.mp4", "改名.mp4"},
		{"自定义名压过模板", "手动名.mp4", "手动名.mp4"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			item := ItemSpec{ChatID: 1, MessageID: 42, CustomName: c.custom}
			if got := m.saveNameFor(item, media); got != c.want {
				t.Fatalf("saveNameFor = %q, want %q", got, c.want)
			}
		})
	}
}

func TestSaveNameForFallsBackToTemplateWhenNameUntouched(t *testing.T) {
	var m Manager
	m.template = "{{ .MessageID }}_{{ .FileName }}"
	media := &tmedia.Media{Name: "origin.mp4", Size: 1, Date: 1}

	got := m.saveNameFor(ItemSpec{ChatID: 1, MessageID: 42}, media)
	if got != "42_origin.mp4" {
		t.Fatalf("saveNameFor = %q, want %q", got, "42_origin.mp4")
	}
}

// 自定义名同样要过非法字符过滤，不能让前端填进来的「a/b:c.mp4」写出目录或失败。
func TestSaveNameForSanitizesCustomName(t *testing.T) {
	var m Manager
	media := &tmedia.Media{Name: "a.mp4", Size: 1, Date: 1}

	got := m.saveNameFor(ItemSpec{ChatID: 1, MessageID: 7, CustomName: `bad/na*me?.mp4`}, media)
	if strings.ContainsAny(got, `\/:*?"<>|`) {
		t.Fatalf("saveNameFor 没过滤非法字符：%q", got)
	}
	if !strings.HasSuffix(got, ".mp4") {
		t.Fatalf("saveNameFor 丢了扩展名：%q", got)
	}
}
