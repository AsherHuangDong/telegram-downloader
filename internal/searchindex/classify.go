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
//	        ① 强特征：Text 或 FileName 出现 .mp4/.mkv/.avi/.ts/.m3u8（大小写不敏感）
//	           → text_listing（只看后缀，不看长度）；
//	        ② 组合特征：4 个弱特征（W1..W4）命中 >= 2 个 → text_listing；
//	        ③ 只命中 1 个弱特征 → unknown_text（**不是** text_listing，不得当资源、不得写 listing_hints）；
//	        ④ 命中 0 个弱特征 → text_note。
//
// 明令禁止的两件事（写进代码注释，防止后人「优化」）：
//   - 「行长 > 50」只能作为 W4 参与组合，**不许单独**当成 text_listing 依据；
//   - unknown_text 既不是资源也不是线索，任何下游都不得把它写进 discovered_resources 或 listing_hints。

import (
	"regexp"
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

// 强特征后缀：出现即判文本清单，与环境无关。
var listingSuffixes = []string{".mp4", ".mkv", ".avi", ".ts", ".m3u8"}

// W1 的两种时间轴形态。两种都算，次数合计。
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

// hasListingSuffix 判断文本里是否出现清单后缀（大小写不敏感）。
//
// 刻意只看「出现」不看「是不是合法文件名」：清单帖里常见「01.mp4 提取码」这种写法，
// 文件名边界本来就不可靠，把判据放宽到「出现过后缀」才有召回。
func hasListingSuffix(s string) bool {
	if s == "" {
		return false
	}
	low := strings.ToLower(s)
	for _, suf := range listingSuffixes {
		if strings.Contains(low, suf) {
			return true
		}
	}
	return false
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

// timeAxisHits 统计时间轴出现次数。两条正则是「形态」而非「互斥」：
// 带方括号的完整时间（如 [01:02:03]）会同时被两条正则计入，因此合计可能比肉眼条数多。
// 这是对需求字面「两种形态都算，合计 >= 2 次」的直接实现；若后续要按「时间轴条数」去重，
// 应改在 W1 内部做区间合并，而不是放宽其它规则。
func timeAxisHits(text string) int {
	return len(reBracketTime.FindAllStringIndex(text, -1)) + len(reBareTime.FindAllStringIndex(text, -1))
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
