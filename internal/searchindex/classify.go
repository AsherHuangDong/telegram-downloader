package searchindex

// 本文件是 v0.3.0 采集链路的**纯逻辑分类层**（Phase C2）。
//
// 边界刻意画死：这里不连 Telegram、不读库、不写库、不取时间、不依赖任何外部状态。
// 输入只有 MsgFacts（消息的四项事实），输出只有 MsgClass（八个类别之一）。
// 这样做的理由：分错了会导致整条链路的「资源 / 清单线索 / 闲聊」判断错位，
// 必须先把它做成可以穷举断言的纯函数，再谈采集与入库。
//
// # 判定顺序
//
//	第一步  有媒体 → 按 MediaKind 归类，**媒体优先**。正文里出现 ".mp4" 也不改判文本类。
//	第二步  无媒体 → 文本三级判定，命中即止：
//	        ① 强特征：Text 或 FileName 出现 .mp4/.mkv/.avi/.m3u8（大小写不敏感）
//	           → text_listing（只看后缀，不看长度）；.ts 另有收紧条件：`.ts` 之前
//	           1..20 个字符内要有阿拉伯数字或「集」，否则不算命中（见 R2-2）；
//	        ② 组合特征：4 个弱特征（W1..W4）命中 >= 2 个 → text_listing；
//	        ③ 只命中 1 个弱特征 → unknown_text（**不是** text_listing，不得当资源、不得写 listing_hints）；
//	        ④ 命中 0 个弱特征 → text_note。
//
// 明令禁止的两件事（写进代码注释，防止后人「优化」）：
//   - 「行长 > 50」只能作为 W4 参与组合，**不许单独**当成 text_listing 依据；
//   - unknown_text 既不是资源也不是线索，任何下游都不得把它写进 discovered_resources 或 listing_hints。

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// MsgFacts 是一条消息里分类器需要的全部事实。别往里加字段——加字段等于把网络/库依赖
// 重新引进来；真要更多依据，先证明它是纯文本可推导的。
type MsgFacts struct {
	// HasMedia 表示这条消息带媒体（video/audio/document/photo/webpage 之一）。
	HasMedia bool
	// MediaKind 取值：video / audio / document / photo / webpage / 空串。
	MediaKind string
	// Text 是正文（caption 或 text，已由调用方取成纯文本）。
	Text string
	// FileName 是媒体文件名；无媒体时可能被发帖者写在正文里，也可能为空。
	FileName string
}

// MsgClass 是分类结论。
type MsgClass string

const (
	// ClassVideo 视频资源。
	ClassVideo MsgClass = "video"
	// ClassAudio 音频资源。
	ClassAudio MsgClass = "audio"
	// ClassDocument 普通文件资源（含「有媒体但类型未知」的兜底）。
	ClassDocument MsgClass = "document"
	// ClassPhoto 图片资源。
	ClassPhoto MsgClass = "photo"
	// ClassWebpage 网页/链接预览，不是可下载资源。
	ClassWebpage MsgClass = "webpage"
	// ClassTextListing 文本清单（剧集列表、资源列表），只写 listing_hints，不写资源表。
	ClassTextListing MsgClass = "text_listing"
	// ClassUnknownText 疑似清单但证据不足（只命中 1 个弱特征），既不是资源也不是线索。
	ClassUnknownText MsgClass = "unknown_text"
	// ClassTextNote 普通闲聊/说明文字。
	ClassTextNote MsgClass = "text_note"
)

// 强特征后缀 = 一组「宽松后缀」+ 一个「收紧后缀」。
//
// 宽松（出现即算）：.mp4 / .mkv / .avi / .m3u8 —— 它们在日常文本里几乎不会误出现。
// 收紧（R2-2）：.ts 在英文里太常见（notes.ts、list.ts、vite.config.ts），
// 必须带文件名特征才算：`.ts` 之前 1..20 个字符内出现阿拉伯数字或「集」。
// 反例：notes.ts / list.ts 更新了 / the notes.ts file → 不得命中；
// 正例：01.ts / 第1集.ts / episode01.ts / EP12.TS → 必须命中。
var listingLooseSuffixes = []string{".mp4", ".mkv", ".avi", ".m3u8"}

const (
	// listingTSMarker 是收紧匹配的后缀本体。
	listingTSMarker = ".ts"
	// listingTSWindow 是「往前看多少个 rune」的窗口（含 1，不含 0）。
	listingTSWindow = 20
)

// W1 的两种时间轴形态。两种都算，**但按位置合并**：同一段文本被两条正则同时命中只算 1 次。
var (
	// 形态一：[12:34] / [01:02:03]
	reBracketTime = regexp.MustCompile(`\[\d{1,2}:\d{2}(:\d{2})?\]`)
	// 形态二：裸写的 01:02:03（必须带秒，避免把「时长约 12:34」这类说明误计）
	reBareTime = regexp.MustCompile(`\b\d{1,2}:\d{2}:\d{2}\b`)
)

// Classify 按「先媒体、后文本三级」的顺序给出分类。
//
// 纯函数：同样的 MsgFacts 永远得到同样的结果，不打日志、不写库、不看时间。
func Classify(m MsgFacts) MsgClass {
	// 1) 媒体优先。有媒体就按媒体类型定，正文里写什么文件名都不改判。
	if m.HasMedia {
		switch strings.ToLower(strings.TrimSpace(m.MediaKind)) {
		case "video":
			return ClassVideo
		case "audio":
			return ClassAudio
		case "photo":
			return ClassPhoto
		case "webpage":
			return ClassWebpage
		case "document":
			return ClassDocument
		default:
			// 有媒体但类型为空/未识别：按 document 兜底（它是「任意文件」的容器类型）。
			// 不返回网页/文本类——那会把真实文件降级成不可下载的东西。
			return ClassDocument
		}
	}

	// 2) 无媒体 → 文本三级。
	// ① 强特征只看后缀，不看长短：10 个字的「第1集.mp4」同样成立。
	if hasListingSuffix(m.Text) || hasListingSuffix(m.FileName) {
		return ClassTextListing
	}

	// ②③④ 统计弱特征个数。
	switch weakFeatureHits(m.Text) {
	case 0:
		return ClassTextNote
	case 1:
		return ClassUnknownText
	default:
		return ClassTextListing
	}
}

// IsResourceClass 判断这个类别是否应当进入资源表（discovered_resources）。
// 只有四种媒体类为真；webpage 与三种文本类都不是资源。
func IsResourceClass(c MsgClass) bool {
	switch c {
	case ClassVideo, ClassAudio, ClassDocument, ClassPhoto:
		return true
	default:
		return false
	}
}

// WantsListingHint 判断这个类别是否应当写 listing_hints（清单线索表）。
// 只有 text_listing 为真：unknown_text 证据不足，写进去会把垃圾线索灌给下游。
func WantsListingHint(c MsgClass) bool {
	return c == ClassTextListing
}

// hasListingSuffix 判断文本里是否出现清单后缀。
//
// 宽松后缀只看「出现」不看「是不是合法文件名」：清单帖里常见「01.mp4 提取码」这种写法，
// 文件名边界本来就不可靠，把判据放宽到「出现过后缀」才有召回。
// .ts 例外，必须走 hasTSListing 的文件名特征判断（理由见 listingLooseSuffixes 注释）。
func hasListingSuffix(s string) bool {
	if s == "" {
		return false
	}
	low := strings.ToLower(s)
	for _, suf := range listingLooseSuffixes {
		if strings.Contains(low, suf) {
			return true
		}
	}
	return hasTSListing(low)
}

// hasTSListing 判断 .ts 是否「像文件名」：每个 `.ts` 出现位置往前 1..20 个 rune 内
// 必须出现阿拉伯数字或「集」字。
//
// 为什么按「每个出现位置」而不是「整段里有没有数字」：一段里既有 notes.ts 又有第1集
// 的帖子确实该判清单（第1集 那处命中即可），但「正文别处恰好有个数字」不能给 notes.ts 背书。
func hasTSListing(low string) bool {
	from := 0
	for {
		i := strings.Index(low[from:], listingTSMarker)
		if i < 0 {
			return false
		}
		pos := from + i

		// 取 `.ts` 之前最多 window 个 rune（rune 安全，中文/emoji 不会算错长度）。
		prefix := []rune(low[:pos])
		start := len(prefix) - listingTSWindow
		if start < 0 {
			start = 0
		}
		for _, c := range prefix[start:] {
			if (c >= '0' && c <= '9') || c == '集' {
				return true
			}
		}

		from = pos + len(listingTSMarker)
		if from >= len(low) {
			return false
		}
	}
}

// weakFeatureHits 返回 4 个弱特征里命中了几个（W1..W4，每个最多算 1）。
func weakFeatureHits(text string) int {
	if text == "" {
		return 0
	}
	hits := 0

	// W1：时间轴 >= 2 次。两种形态都算，次数合计。
	if timeAxisHits(text) >= 2 {
		hits++
	}
	// W2：出现 t.me/ 链接。
	if strings.Contains(text, "t.me/") {
		hits++
	}

	lines := splitLines(text)
	// W3：以 emoji 开头的行 >= 3 行。
	if emojiStartLines(lines) >= 3 {
		hits++
	}
	// W4：存在长度 > 50 rune 的行，且总行数 >= 3。
	// 单独成立时只能算「一个弱特征」，绝不能据此直接判 text_listing。
	if len(lines) >= 3 && hasLongLine(lines, 50) {
		hits++
	}

	return hits
}

// timeAxisHits 统计时间轴出现次数：两条正则的结果按**位置**合并去重。
//
// 为什么要合并：带方括号的完整时间（如 [01:02:03]）会被两条正则各命中一次，
// 直接相加会把「一条时间轴」算成 2 次，导致「[00:12:34] 下载 t.me/abc/7」这种普通帖
// 同时命中 W1+W2 被判 text_listing（R2 修正前的真实误报）。
//
// 规则：区间重叠（同一段文本）→ 只算 1 次；位置不同（即使时间值相同）→ 各算 1 次。
// 例：`[00:12:34]` → 1；`[00:01:02] [00:03:04]` → 2；`[00:12:34] 00:15:00` → 2。
func timeAxisHits(text string) int {
	spans := make([][2]int, 0, 4)
	for _, re := range []*regexp.Regexp{reBracketTime, reBareTime} {
		for _, m := range re.FindAllStringIndex(text, -1) {
			spans = append(spans, [2]int{m[0], m[1]})
		}
	}
	if len(spans) == 0 {
		return 0
	}
	// 按起点升序（起点相同按终点升序），再一遍扫描合并重叠区间。
	sort.Slice(spans, func(i, j int) bool {
		if spans[i][0] != spans[j][0] {
			return spans[i][0] < spans[j][0]
		}
		return spans[i][1] < spans[j][1]
	})
	n := 0
	lastEnd := -1
	for _, s := range spans {
		if s[0] >= lastEnd {
			// 与上一个区间不重叠 → 新的时间轴。
			n++
			lastEnd = s[1]
			continue
		}
		if s[1] > lastEnd {
			// 部分重叠 → 仍属同一段，只延长区间，不计数。
			lastEnd = s[1]
		}
	}
	return n
}

// splitLines 按 \n 切行，顺手去掉行尾的 \r（Windows 换行），并丢弃末尾空行带来的空串。
func splitLines(text string) []string {
	raw := strings.Split(text, "\n")
	lines := make([]string, 0, len(raw))
	for _, l := range raw {
		lines = append(lines, strings.TrimSuffix(l, "\r"))
	}
	return lines
}

// emojiStartLines 统计「去掉前导空白后以 emoji 开头」的行数。
//
// emoji 判定：首个 rune >= U+1F300，或落在 U+2600..U+27BF（杂项符号与装饰符号区）。
// 只认这两个区间是刻意的——范围给太宽会把中文标点、破折号也算成 emoji。
func emojiStartLines(lines []string) int {
	n := 0
	for _, l := range lines {
		t := strings.TrimLeft(l, " \t\u00a0\u3000")
		if t == "" {
			continue
		}
		r, _ := utf8.DecodeRuneInString(t)
		if isEmojiRune(r) {
			n++
		}
	}
	return n
}

// isEmojiRune 判断单个 rune 是否属于上面约定的 emoji 区间。
func isEmojiRune(r rune) bool {
	return r >= 0x1F300 || (r >= 0x2600 && r <= 0x27BF)
}

// hasLongLine 判断是否存在「rune 数 > limit」的行。
func hasLongLine(lines []string, limit int) bool {
	for _, l := range lines {
		if utf8.RuneCountInString(l) > limit {
			return true
		}
	}
	return false
}
