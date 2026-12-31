package searchindex

import (
	"strings"
	"testing"
)

// T01 八类各至少一例，并锁死三个边界：
//   - 短文本（<=10 字）但含 .mp4 → text_listing（后缀不看长度）
//   - 长文本（3 行 × 80 字）只有 W4 → text_note（长文本本身不成立）
//   - 有媒体（video）且正文含 .mp4 → video（媒体优先）
func TestClassifyMediaFirstAndEightClasses(t *testing.T) {
	// 3 行、每行 80 个 rune：只命中 W4（长行 + 行数 >= 3），不含任何后缀/链接/时间轴/emoji。
	longOnlyW4 := strings.Repeat(strings.Repeat("说明文字", 20)+"\n", 3)

	cases := []struct {
		name string
		in   MsgFacts
		want MsgClass
	}{
		// —— 五个媒体类 ——
		{"media/video", MsgFacts{HasMedia: true, MediaKind: "video", Text: "第1集"}, ClassVideo},
		{"media/audio", MsgFacts{HasMedia: true, MediaKind: "audio", Text: "第1集"}, ClassAudio},
		{"media/document", MsgFacts{HasMedia: true, MediaKind: "document", FileName: "a.pdf"}, ClassDocument},
		{"media/photo", MsgFacts{HasMedia: true, MediaKind: "photo"}, ClassPhoto},
		{"media/webpage", MsgFacts{HasMedia: true, MediaKind: "webpage", Text: "看这个"}, ClassWebpage},
		{"media/kind 大小写与空白", MsgFacts{HasMedia: true, MediaKind: "  VIDEO "}, ClassVideo},
		{"media/类型未知兜底为 document", MsgFacts{HasMedia: true, MediaKind: ""}, ClassDocument},

		// —— 三个文本类 ——
		{"text/强特征命中 text_listing", MsgFacts{Text: "第01集.mp4 第02集.mp4"}, ClassTextListing},
		{"text/未知文本", MsgFacts{Text: "资源在 t.me/abc/1 自己看"}, ClassUnknownText},
		{"text/普通说明", MsgFacts{Text: "今天停更一天，明天补上。"}, ClassTextNote},

		// —— 边界 1：短文本 + 后缀 ——
		{"边界/短文本含 .mp4", MsgFacts{Text: "第1集.mp4"}, ClassTextListing},
		{"边界/短文本含大写 .MKV", MsgFacts{Text: "1.MKV"}, ClassTextListing},

		// —— 边界 2：长文本只命中 W4 ——
		// 迭代单 T01 写的是「→ text_note」，但规则阶梯②写死「只有 1 个弱特征 → unknown_text」，
		// 两者冲突。这里按**规则阶梯**实现（W4 也是弱特征，命中 1 个只能到 unknown_text），
		// 关键是「长文本不得单独成立为 text_listing」。若要改成 text_note，只需改 Classify 的
		// case 1 分支（一行），行为在此锁死以便复核。
		{"边界/长文本只算一个弱特征（不许升级为 text_listing）", MsgFacts{Text: longOnlyW4}, ClassUnknownText},

		// —— 边界 3：媒体优先 ——
		{"边界/有视频时正文含后缀仍是 video",
			MsgFacts{HasMedia: true, MediaKind: "video", Text: "第1集.mp4", FileName: "第1集.mp4"}, ClassVideo},
		{"边界/有图片时正文含后缀仍是 photo",
			MsgFacts{HasMedia: true, MediaKind: "photo", Text: "封面.mp4"}, ClassPhoto},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Classify(c.in); got != c.want {
				t.Fatalf("Classify(%+v) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// 补充：强特征的五个后缀逐个断言（Text 与 FileName 两条通路），并覆盖大小写，
// 防止后缀表写漏某个形态（例如只写了 .mp4 忘了 .m3u8）。
func TestListingSuffixForms(t *testing.T) {
	suffixes := []string{".mp4", ".mkv", ".avi", ".ts", ".m3u8"}
	for _, suf := range suffixes {
		low := "第1集" + suf
		up := strings.ToUpper(suf) // ".MP4" / ".M3U8"
		t.Run("Text"+suf, func(t *testing.T) {
			if got := Classify(MsgFacts{Text: low}); got != ClassTextListing {
				t.Fatalf("Text=%q → %q, want %q", low, got, ClassTextListing)
			}
			if got := Classify(MsgFacts{Text: "第1集" + up}); got != ClassTextListing {
				t.Fatalf("Text=%q → %q, want %q", "第1集"+up, got, ClassTextListing)
			}
		})
		t.Run("FileName"+suf, func(t *testing.T) {
			if got := Classify(MsgFacts{FileName: low}); got != ClassTextListing {
				t.Fatalf("FileName=%q → %q, want %q", low, got, ClassTextListing)
			}
			if got := Classify(MsgFacts{FileName: "第1集" + up}); got != ClassTextListing {
				t.Fatalf("FileName=%q → %q, want %q", "第1集"+up, got, ClassTextListing)
			}
		})
	}
}

// T02 文本三类隔离：都不是资源类，只有 text_listing 要写清单线索。
func TestTextClassGates(t *testing.T) {
	textClasses := []MsgClass{ClassTextListing, ClassUnknownText, ClassTextNote}
	for _, c := range textClasses {
		if IsResourceClass(c) {
			t.Fatalf("IsResourceClass(%q) = true，文本类不许进资源表", c)
		}
	}
	if !WantsListingHint(ClassTextListing) {
		t.Fatal("WantsListingHint(text_listing) = false，清单线索必须能落 listing_hints")
	}
	for _, c := range []MsgClass{ClassUnknownText, ClassTextNote, ClassVideo, ClassAudio, ClassDocument, ClassPhoto, ClassWebpage} {
		if WantsListingHint(c) {
			t.Fatalf("WantsListingHint(%q) = true，只有 text_listing 允许写 listing_hints", c)
		}
	}

	// 资源类的正向断言，避免「全 false 也能过」。
	for _, c := range []MsgClass{ClassVideo, ClassAudio, ClassDocument, ClassPhoto} {
		if !IsResourceClass(c) {
			t.Fatalf("IsResourceClass(%q) = false，媒体类必须进资源表", c)
		}
	}
	if IsResourceClass(ClassWebpage) {
		t.Fatal("IsResourceClass(webpage) = true，网页预览不是可下载资源")
	}
}

// T15 unknown_text 边界：只命中一个弱特征时，一律 unknown_text，不许升级成 text_listing。
func TestUnknownTextBoundaries(t *testing.T) {
	// 只命中 W2：一个 t.me/ 链接。
	onlyW2 := "最新地址 t.me/somechannel/42"
	// 只命中 W1：两条时间轴（裸写的 HH:MM:SS）。
	onlyW1 := "00:01:02 开头\n00:03:04 结尾"

	cases := []struct {
		name string
		text string
	}{
		{"只命中 W2（单条 t.me 链接）", onlyW2},
		{"只命中 W1（两条时间轴）", onlyW1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Classify(MsgFacts{Text: c.text})
			if got != ClassUnknownText {
				t.Fatalf("Classify(%q) = %q, want %q", c.text, got, ClassUnknownText)
			}
			if IsResourceClass(got) || WantsListingHint(got) {
				t.Fatalf("unknown_text 不得当资源、不得写清单线索（IsResourceClass=%v WantsListingHint=%v）",
					IsResourceClass(got), WantsListingHint(got))
			}
		})
	}

	// 两条时间轴必须真的被 W1 数到 >= 2 次，否则上面那条只是碰巧过了。
	if n := timeAxisHits(onlyW1); n != 2 {
		t.Fatalf("timeAxisHits(onlyW1) = %d, want 2", n)
	}
	// 【R2-1 已取代旧断言】旧实现里 [00:12:34] 被两条正则各计一次（合计 2），
	// 那是 R2 修正前对「合计 >= 2 次」的字面实现，真实效果是把「一条时间轴」算成两次。
	// 现在按位置合并去重：同一段文本只算 1 次 → W1 不成立 → 0 个弱特征 → text_note。
	if n := timeAxisHits("[00:12:34]"); n != 1 {
		t.Fatalf("timeAxisHits([00:12:34]) = %d, want 1（R2-1 位置去重）", n)
	}
	if got := Classify(MsgFacts{Text: "[00:12:34]"}); got != ClassTextNote {
		t.Fatalf("单条方括号时间 = %q, want %q（W1 不成立，0 个弱特征）", got, ClassTextNote)
	}
}

// R2-1：W1 两条正则的结果必须按**位置**合并去重，同一个时间不能算两次。
func TestTimeAxisPositionDedup(t *testing.T) {
	cases := []struct {
		name string
		text string
		hits int
		cls  MsgClass
	}{
		{"单个方括号完整时间", "[00:12:34]", 1, ClassTextNote},
		{"两个不同位置（时间值不同）", "[00:01:02] [00:03:04]", 2, ClassUnknownText},
		{"两行两个方括号时间", "[00:01:02]\n[00:03:04]", 2, ClassUnknownText},
		{"一个方括号 + 一个裸写（时间值相同也算两处）", "[00:12:34] 00:12:34", 2, ClassUnknownText},
		{"两个裸写", "00:01:02\n00:03:04", 2, ClassUnknownText},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := timeAxisHits(c.text); got != c.hits {
				t.Fatalf("timeAxisHits(%q) = %d, want %d", c.text, got, c.hits)
			}
			if got := Classify(MsgFacts{Text: c.text}); got != c.cls {
				t.Fatalf("Classify(%q) = %q, want %q", c.text, got, c.cls)
			}
		})
	}
}

// R2-1 关键回归：一条时间轴 + 一条链接的普通帖，修正前是 text_listing，现在必须停在 unknown_text。
func TestTimeAxisPlusLinkIsNotListing(t *testing.T) {
	// 反例（本次要修掉的误报）：W1 因双计成立 + W2 成立 = 2 个弱特征 → 曾被判 text_listing。
	if got := Classify(MsgFacts{Text: "[00:12:34] 下载 t.me/abc/7"}); got != ClassUnknownText {
		t.Fatalf("一条时间轴+一条链接 = %q, want %q（R2-1 关键回归）", got, ClassUnknownText)
	}
	// 正例：真有两个不同位置的时间轴 + 一条链接 = 2 个弱特征 → text_listing。
	if got := Classify(MsgFacts{Text: "[00:01:02]\n[00:03:04]\nt.me/abc/7"}); got != ClassTextListing {
		t.Fatalf("两条时间轴+一条链接 = %q, want %q", got, ClassTextListing)
	}
	// 另一条不该被收紧误杀的正例：W2 + W3。
	if got := Classify(MsgFacts{Text: "😀第一集\n🎬第二集\n🔥第三集\n看 t.me/abc/7"}); got != ClassTextListing {
		t.Fatalf("W2+W3 组合 = %q, want %q", got, ClassTextListing)
	}
}

// R2-2 反例：.ts 只出现在普通英文/文件名里，不得命中强特征（Text 与 FileName 两条通路）。
func TestTSSuffixRejectsPlainWords(t *testing.T) {
	bad := []string{
		"notes.ts",
		"list.ts 更新了",
		"the notes.ts file",
		"今天的 notes.ts 我放共享盘了",
		"vite.config.ts 里改了配置",
		"objects.ts 编译报错",
	}
	for _, s := range bad {
		t.Run("Text/"+s, func(t *testing.T) {
			if got := Classify(MsgFacts{Text: s}); got != ClassTextNote {
				t.Fatalf("Text=%q → %q, want %q（.ts 不得凭出现就命中）", s, got, ClassTextNote)
			}
		})
		t.Run("FileName/"+s, func(t *testing.T) {
			if got := Classify(MsgFacts{FileName: s}); got != ClassTextNote {
				t.Fatalf("FileName=%q → %q, want %q（.ts 不得凭出现就命中）", s, got, ClassTextNote)
			}
		})
	}
}

// R2-2 正例：带集号特征的 .ts 必须仍然命中（Text 与 FileName 两条通路，含大小写）。
func TestTSSuffixAcceptsEpisodeForms(t *testing.T) {
	good := []string{"01.ts", "第1集.ts", "episode01.ts", "EP12.TS", "第12集.ts", "修仙-01.ts"}
	for _, s := range good {
		t.Run("Text/"+s, func(t *testing.T) {
			if got := Classify(MsgFacts{Text: s}); got != ClassTextListing {
				t.Fatalf("Text=%q → %q, want %q", s, got, ClassTextListing)
			}
		})
		t.Run("FileName/"+s, func(t *testing.T) {
			if got := Classify(MsgFacts{FileName: s}); got != ClassTextListing {
				t.Fatalf("FileName=%q → %q, want %q", s, got, ClassTextListing)
			}
		})
	}

	// 同一段里既有普通 .ts 又有集号 .ts：只要有一处像文件名，仍应命中。
	if got := Classify(MsgFacts{Text: "先看 notes.ts\n再下 第1集.ts"}); got != ClassTextListing {
		t.Fatalf("混合文本 → %q, want %q", got, ClassTextListing)
	}
}

// R2-2 回归护栏：其余四个后缀保持宽松，不许因为收紧 .ts 被动收窄。
func TestLooseSuffixesUnchanged(t *testing.T) {
	cases := []string{"1.MP4", "1.MKV", "1.M3U8", "1.avi", "预告.mp4 提取码 abc", "改名的 2.mkv"}
	for _, s := range cases {
		t.Run("Text/"+s, func(t *testing.T) {
			if got := Classify(MsgFacts{Text: s}); got != ClassTextListing {
				t.Fatalf("Text=%q → %q, want %q（宽松后缀不许被 .ts 收紧牵连）", s, got, ClassTextListing)
			}
		})
		t.Run("FileName/"+s, func(t *testing.T) {
			if got := Classify(MsgFacts{FileName: s}); got != ClassTextListing {
				t.Fatalf("FileName=%q → %q, want %q", s, got, ClassTextListing)
			}
		})
	}
}

// 补充：4 个弱特征各自单独命中时的取值逐条断言，防止正则写松/写漏。
func TestWeakFeatureSingleHits(t *testing.T) {
	// 每个样本都保证只命中目标弱特征：无后缀、无多余链接、行数/行长都不越界。
	samples := []struct {
		name     string
		text     string
		want     int // 期望命中的弱特征个数
		features string
	}{
		{name: "W1 两条裸时间轴", text: "00:01:02\n00:03:04", want: 1, features: "W1"},
		// R2-1 后：单个 [HH:MM:SS] 按位置去重只算 1 次 → W1 不成立（0 个弱特征）。
		{name: "W1 一条方括号时间（去重后只 1 次）", text: "[00:12:34]", want: 0, features: "无（R2-1 去重）"},
		{name: "W2 t.me 链接", text: "看这里 t.me/abc/7", want: 1, features: "W2"},
		{name: "W3 三行 emoji 开头", text: "😀第一集\n🎬第二集\n🔥第三集", want: 1, features: "W3"},
		{name: "W4 三行且有一行超 50 字",
			text: strings.Repeat("说", 60) + "\n短行\n短行", want: 1, features: "W4"},
		{name: "0 个弱特征", text: "今天没有更新\n明天再说", want: 0, features: "无"},
	}

	for _, s := range samples {
		t.Run(s.name, func(t *testing.T) {
			if got := weakFeatureHits(s.text); got != s.want {
				t.Fatalf("weakFeatureHits(%q) = %d, want %d（%s）", s.text, got, s.want, s.features)
			}
		})
	}

	// 单个弱特征一律停在 unknown_text；两个及以上才升 text_listing。
	single := []string{
		"00:01:02\n00:03:04",
		"看这里 t.me/abc/7",
		"😀第一集\n🎬第二集\n🔥第三集",
		strings.Repeat("说", 60) + "\n短行\n短行",
	}
	for _, text := range single {
		if got := Classify(MsgFacts{Text: text}); got != ClassUnknownText {
			t.Fatalf("单个弱特征 %q → %q, want %q", text, got, ClassUnknownText)
		}
	}

	// W3 + W4 → 两个弱特征 → text_listing（组合才成立）。
	// 三行都以 emoji 开头，且其中一行超过 50 rune，确保 W3、W4 同时命中。
	combo := "😀第一集\n🎬第二集\n🔥" + strings.Repeat("说", 60)
	if got := Classify(MsgFacts{Text: combo}); got != ClassTextListing {
		t.Fatalf("W3+W4 组合 → %q, want %q", got, ClassTextListing)
	}
	// W1 + W2 → 两个弱特征 → text_listing。
	if got := Classify(MsgFacts{Text: "00:01:02\n00:03:04 下载 t.me/abc/7"}); got != ClassTextListing {
		t.Fatalf("W1+W2 组合 → %q, want %q", got, ClassTextListing)
	}
}
