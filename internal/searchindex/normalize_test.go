package searchindex

// D1 归一化测试：规则逐条对齐 C:\Users\Public\phaseC\c5\build_overview.py。
//
// 每个用例都写成「输入 → 期望的四个返回值」，断言失败时一次把四个值都打出来，
// 免得改规则时只看到「episode 不对」却不知道剧名/季也被带偏了。

import (
	"strings"
	"testing"
)

func TestNormalizeCases(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		caption     string
		kind        string
		wantTitle   string
		wantSeason  int
		wantEpisode int
		wantSource  string
		why         string
	}{
		{
			name: "末尾数字+中文 → 集号（用户点名）",
			raw:  "疯狂的办公室8.mp4", kind: "video",
			wantTitle: "疯狂的办公室", wantSeason: 0, wantEpisode: 8, wantSource: "filename",
			why: "中文后紧跟 1-3 位数字，是本项目里最主要的集号形态",
		},
		{
			name: "第N集",
			raw:  "合租的夏天 第2集.mp4", kind: "video",
			wantTitle: "合租的夏天", wantEpisode: 2, wantSource: "filename",
			why: "显式「第N集」优先于末尾数字，切掉的集号后缀不留在剧名里",
		},
		{
			name: "SxxEyy",
			raw:  "我的剧 xxx S01E02.mkv", kind: "video",
			wantTitle: "我的剧 xxx", wantSeason: 1, wantEpisode: 2, wantSource: "filename",
			why: "S 组的季必须保留（有意偏离脚本：脚本会把它覆盖成 0，那会把 S01/S02 并成一部剧）",
		},
		{
			name: "EP 形式",
			raw:  "某某 EP12.mp4", kind: "video",
			wantTitle: "某某", wantEpisode: 12, wantSource: "filename",
			why: "EP 前面要有词边界，不会把 SLEEP12 这类词切开",
		},
		{
			name: "IMG_6025 不切（用户点名）",
			raw:  "IMG_6025.mp4", kind: "video",
			wantTitle: "IMG_6025", wantEpisode: 0, wantSource: "",
			why: "系统名没有中文，末尾数字不是集号",
		},
		{
			name: "Gram_42 不切（用户点名）",
			raw:  "Gram_42.mp4", kind: "video",
			wantTitle: "Gram_42", wantEpisode: 0, wantSource: "",
			why: "同 IMG_：无中文的「_数字」不切",
		},
		{
			name: "韵母攻略第二季2048版（用户点名）",
			raw:  "韵母攻略第二季2048版.mp4", kind: "video",
			wantTitle: "韵母攻略第二季2048版", wantSeason: 2, wantEpisode: 0, wantSource: "",
			why: "季进 season，base 保留季词；末尾是「版」不是数字，2048 中间的数字不当集号",
		},
		{
			name: "时间区间必须被清掉（用户点名）",
			raw:  "办公室御姐攻略9 (00h00m00s-00h05m00s).mp4", kind: "video",
			wantTitle: "办公室御姐攻略", wantEpisode: 9, wantSource: "filename",
			why: "00h00m00s-00h05m00s 是时长水印，清掉后才能看到真正的集号 9",
		},
		{
			name: "notes.ts 不切（用户点名）",
			raw:  "notes.ts", kind: "video",
			wantTitle: "notes", wantEpisode: 0, wantSource: "",
			why: ".ts 在扩展名表里，去掉后没有数字",
		},
		{
			name: "01.tsx 的已知误判",
			raw:  "01.tsx", kind: "video",
			wantTitle: "01.tsx", wantEpisode: 0, wantSource: "",
			why: ".tsx 不在扩展名表里，且首字符不是中文 → 不切集号（这是已知的、被接受的误判）",
		},
		{
			name: "caption 优先于 filename",
			raw:  "疯狂的办公室8.mp4", caption: "疯狂的办公室 第10集", kind: "video",
			wantTitle: "疯狂的办公室", wantEpisode: 10, wantSource: "caption",
			why: "说明里写明第 10 集时，文件名里的 8 让位",
		},
		{
			name: "caption 只有自由文本时不造假集号",
			raw:  "合租的夏天.mp4", caption: "今日更新 3 部，简介：xxx", kind: "video",
			wantTitle: "合租的夏天", wantEpisode: 0, wantSource: "",
			why: "caption 的「3」不是集号：caption 只认显式形态，宽松规则不套到自由文本上",
		},
		{
			name: "中文数字",
			raw:  "合租的夏天 第十集.mp4", kind: "video",
			wantTitle: "合租的夏天", wantEpisode: 10, wantSource: "filename",
			why: "第十集 → 10（CN_NUM 映射）",
		},
		{
			name: "Emoji/广告词/频道号清理",
			raw:  "🔥疯狂的办公室8 @dianbo t.me/abc 加群.mp4", kind: "video",
			wantTitle: "疯狂的办公室", wantEpisode: 8, wantSource: "filename",
			why: "去 Emoji、去 @频道、去 t.me 链接、去广告词之后再切集号",
		},
		{
			name: "括号序号清理",
			raw:  "疯狂的办公室8 (123).mp4", kind: "video",
			wantTitle: "疯狂的办公室", wantEpisode: 8, wantSource: "filename",
			why: "(123) 是转发序号，清掉",
		},
		{
			name: "图片不切集号",
			raw:  "疯狂的办公室8.jpg", kind: "photo",
			wantTitle: "疯狂的办公室8", wantEpisode: 0, wantSource: "",
			why: "只有 video/document 才切集号：图片的文件名多是系统名，切了只会造假集号",
		},
		{
			name: "只有集号没有剧名",
			raw:  "EP12.mp4", kind: "video",
			wantTitle: "", wantEpisode: 12, wantSource: "filename",
			why: "剧名为空由调用方决定放弃建剧（不要造一个叫「未命名」的垃圾剧）",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotTitle, gotSeason, gotEpisode, gotSource := Normalize(c.raw, c.caption, c.kind)
			if gotTitle != c.wantTitle || gotSeason != c.wantSeason ||
				gotEpisode != c.wantEpisode || gotSource != c.wantSource {
				t.Fatalf("Normalize(%q, %q, %q) = (%q, %d, %d, %q)，want (%q, %d, %d, %q)\n原因：%s",
					c.raw, c.caption, c.kind, gotTitle, gotSeason, gotEpisode, gotSource,
					c.wantTitle, c.wantSeason, c.wantEpisode, c.wantSource, c.why)
			}
		})
	}
}

// 时间区间清理要彻底：base 里不许残留 00h00m00s。
func TestNormalizeStripsTimeRangeCompletely(t *testing.T) {
	title, _, ep, _ := Normalize("办公室御姐攻略9 (00h00m00s-00h05m00s).mp4", "", "video")
	if strings.Contains(title, "00h") || strings.Contains(title, "h00m") {
		t.Fatalf("剧名里残留时间区间: %q", title)
	}
	if ep != 9 {
		t.Fatalf("集号 = %d, want 9", ep)
	}
}

// SeriesEligible 是「谁能进 series」的唯一判定：只收 video/document，且不能是 junk 名。
func TestSeriesEligible(t *testing.T) {
	cases := []struct {
		kind, raw string
		want      bool
	}{
		{"video", "疯狂的办公室8.mp4", true},
		{"document", "合租的夏天 第2集.pdf", true},
		{"photo", "疯狂的办公室8.jpg", false},
		{"audio", "疯狂的办公室8.mp3", false},
		{"sticker", "sticker.webp", false},
		{"video", "IMG_6025.mp4", false},    // junk 名
		{"video", "video_12345.mp4", false}, // junk 名
		{"video", "document_9.pdf", false},  // junk 名
		{"video", "#hashtag.mp4", false},    // junk 名
	}
	for _, c := range cases {
		if got := SeriesEligible(c.kind, c.raw); got != c.want {
			t.Fatalf("SeriesEligible(%q, %q) = %v, want %v", c.kind, c.raw, got, c.want)
		}
	}
}

// 季单独成条：base 保留季词（脚本口径），所以 S1/S2 两条的 norm_title 天然不同，
// 不会被并成一行；season 列再把这个事实显式化，便于按季查询与展示。
func TestNormalizeSeasonKeepsTitleIdentity(t *testing.T) {
	t1, s1, _, _ := Normalize("韵母攻略2048版.mp4", "", "video")
	t2, s2, _, _ := Normalize("韵母攻略第二季2048版.mp4", "", "video")
	if s1 != 0 || s2 != 2 {
		t.Fatalf("季 = %d / %d，want 0 / 2", s1, s2)
	}
	if !strings.Contains(t2, "第二季") {
		t.Fatalf("base 必须保留季词，得到 %q", t2)
	}
	if strings.Contains(t1, "季") {
		t.Fatalf("无季版本的剧名不该带季词，得到 %q", t1)
	}
	if NormalizeTitle(t1) == NormalizeTitle(t2) {
		t.Fatalf("两季的 norm_title 相同（%q），会被 unique(norm_title,season) 之前的口径并掉", t1)
	}
}
