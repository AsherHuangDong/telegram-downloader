package searchindex

// 本文件是 D1 的归一化层：把「一条资源的原始名/说明」变成「剧名 + 季 + 集 + 集号来源」。
//
// 规则**逐条搬自** C:\Users\Public\phaseC\c5\build_overview.py（用户已认可该脚本的试验结果：
// 3974 文件 → 1635 条目 / 698 条目有集号 / 2854 集）。改规则要同时改脚本与本文件，不要另发明一套。
//
// 唯一一处有意偏离脚本的地方（见 parseSeriesName 的注释）：脚本算完 SxxEyy 的季又用 season_of(base)
// 覆盖掉，导致 `xxx S01E02` 的季恒为 0；这里保留 S 组的季 —— 因为 D1 的「季单独成条」要求
// series 唯一键含 season，把 S01/S02 并成一条会把两季的集号混在一起。

import (
	"regexp"
	"strconv"
	"strings"
)

// 资源 kind 的取值（小写，来自消息媒体类型）。series 只收 video / document。
const (
	kindVideo    = "video"
	kindDocument = "document"
)

// EpisodeSource 取值：集号从哪来。空串表示「没有集号」。
//
// 只有 caption / filename 算「明确集号」；context 与 sequence_guess 属于推测来源，
// 前者本期没有可用输入（频道上下文），后者由 series.go 的同段编号生成。
const (
	EpisodeSourceNone     = ""
	EpisodeSourceCaption  = "caption"
	EpisodeSourceFilename = "filename"
	EpisodeSourceContext  = "context"
	EpisodeSourceSequence = "sequence_guess"
)

// 归一化用的正则。与 build_overview.py 一一对应，顺序也一致（顺序影响结果）。
var (
	// 文件扩展名：只在末尾，大小写不敏感。
	reFileExt = regexp.MustCompile(`(?i)\.(mp4|mkv|avi|m3u8|ts|mov|wmv|flv|webm|m4v|rmvb|mpg|mpeg|jpg|jpeg|png|webp|gif|bmp|pdf|zip|rar|7z|txt|docx?|apk)$`)
	reURL     = regexp.MustCompile(`https?://\S+`)
	reTMe     = regexp.MustCompile(`(?i)t\.me/\S+`)
	reAtName  = regexp.MustCompile(`(?i)@[A-Za-z0-9_]{2,}`)
	reTgTag   = regexp.MustCompile(`(?i)tg[:\s]*@?[A-Za-z0-9_]{3,}`)
	// 广告词（中文）：整词去掉，逐个替换成空格。
	reAdWords = regexp.MustCompile(`(电报|频道|订阅|加群|群组|主页|点击|每日更新|持续更新|全集|完整版|无水印)`)
	// 时间区间 00h00m00s / 00h00m00s-00h05m00s。
	reTimeRange = regexp.MustCompile(`\d{1,2}h\d{2}m\d{2}s(\s*-\s*\d{1,2}h\d{2}m\d{2}s)?`)
	// (123) / （123） 这类括号序号。
	reParenNum = regexp.MustCompile(`[\(（]\s*\d{1,3}\s*[\)）]`)
	reSpaces   = regexp.MustCompile(`\s+`)

	// 集号阶梯（顺序即优先级）：SxxEyy → 第N集 → EPn → 末尾分隔符+数字 → 中文后紧跟数字。
	reSEpisode  = regexp.MustCompile(`(?i)s(\d{1,2})\s*e(\d{1,4})\s*$`)
	reCNEpisode = regexp.MustCompile(`第\s*([0-9]{1,4}|[一二三四五六七八九十]{1,3})\s*[集话期]\s*$`)
	reEPNum     = regexp.MustCompile(`(?i)\bep?\s*(\d{1,4})\s*$`)
	reSepNum    = regexp.MustCompile(`[-_ .·]+(\d{1,4})\s*$`)
	reTailNum   = regexp.MustCompile(`(\d{1,3})\s*$`)
	reSeason    = regexp.MustCompile(`第\s*([0-9]{1,2}|[一二三四五六七八九十]{1,3})\s*季`)

	reHan     = regexp.MustCompile(`[\x{4e00}-\x{9fa5}]`)
	reHanTail = regexp.MustCompile(`[\x{4e00}-\x{9fa5}]$`)

	// junk 名：没有剧名可言的系统名（IMG_6025、video_1234…）。junk 不进 series。
	reJunkName = regexp.MustCompile(`(?i)^(#|img_\d+|animatedsticker|sticker|photo_\d+|video_\d+|document_\d+)`)
)

// cnNum 是「第一集」这类中文数字。
var cnNum = map[string]int{
	"一": 1, "二": 2, "三": 3, "四": 4, "五": 5,
	"六": 6, "七": 7, "八": 8, "九": 9, "十": 10,
}

// Normalize 把一条资源的原始名与说明归一化成「剧名 + 季 + 集 + 集号来源」。
//
// 集号优先级：caption > filename > context > sequence_guess。本函数只负责前三档里的前两档
// （context 需要频道上下文，本期没有可用输入）；三档都没有集号时返回 episode=0、source=""，
// 由 series.go 决定要不要按「同段连续编号」补一个推测集号。
//
// title 可能为空：只有集号、没有剧名（例如文件名就叫 `EP12.mp4`）。调用方自行决定是否放弃建剧。
func Normalize(rawName, caption, kind string) (title string, season int, episode int, source string) {
	nameTitle, nameEp, nameSeason := parseSeriesName(normalizeName(strings.TrimSpace(rawName)), kind)
	capTitle, capEp, capSeason := parseCaption(normalizeCaption(caption), kind)

	title = nameTitle
	if title == "" {
		title = capTitle
	}
	switch {
	case capEp > 0:
		episode, source = capEp, EpisodeSourceCaption
	case nameEp > 0:
		episode, source = nameEp, EpisodeSourceFilename
	}
	season = nameSeason
	if season == 0 {
		season = capSeason
	}
	return title, season, episode, source
}

// normalizeName 是脚本的 norm()：去扩展名、去链接/@频道/广告词、去时间区间、去括号序号、
// 去 Emoji 与成对括号符号、折空白、修边。
func normalizeName(s string) string {
	s = strings.TrimSpace(s)
	s = reFileExt.ReplaceAllString(s, "")
	s = reURL.ReplaceAllString(s, " ")
	s = reTMe.ReplaceAllString(s, " ")
	s = reAtName.ReplaceAllString(s, " ")
	s = reTgTag.ReplaceAllString(s, " ")
	s = reAdWords.ReplaceAllString(s, " ")
	s = reTimeRange.ReplaceAllString(s, " ")
	s = reParenNum.ReplaceAllString(s, " ")
	s = stripSymbols(s)
	s = reSpaces.ReplaceAllString(s, " ")
	return strings.Trim(s, " -_.·|,，。:：")
}

// stripSymbols 去掉 Emoji / 变体选择符 / 零宽连接符，并把成对括号与引号折成空格。
func stripSymbols(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 0x1F000 && r <= 0x1FAFF, r >= 0x2600 && r <= 0x27BF, r == 0xFE0F, r == 0x200D:
			b.WriteRune(' ')
		case strings.ContainsRune("【】[]（）(){}<>《》\"“”'‘’", r):
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// cleanCaption 取说明的第一段（脚本切「简介:」之前），截断到 60 个字符。
func cleanCaption(c string) string {
	c = strings.TrimSpace(c)
	if c == "" {
		return ""
	}
	if i := strings.Index(c, "简介"); i >= 0 {
		// 脚本是 re.split('简介[:：]', c)[0].strip()：切在「简介」之前，冒号不影响结果。
		c = strings.TrimSpace(c[:i])
	}
	r := []rune(strings.TrimSpace(c))
	if len(r) > 60 {
		r = r[:60]
	}
	return string(r)
}

// normalizeCaption 归一化说明文本，用于「caption 里有没有剧名/集号」的判断。
func normalizeCaption(c string) string { return normalizeName(cleanCaption(c)) }

// parseSeriesName 按脚本的 parse_ep 阶梯从文件名里切出（剧名, 集号, 季）。
//
// 只有 video / document 才切集号：图片、音频的文件名常是 IMG_6025 这类系统名，
// 切了只会造出假集号。切不出来时剧名就是整串。
func parseSeriesName(s, kind string) (base string, episode, season int) {
	if s == "" {
		return "", 0, 0
	}
	season = seasonOf(s)
	if k := strings.ToLower(strings.TrimSpace(kind)); k != kindVideo && k != kindDocument {
		return s, 0, season
	}

	// ① SxxEyy（末尾）
	if m := reSEpisode.FindStringIndex(s); m != nil {
		sub := reSEpisode.FindStringSubmatch(s)
		episode = atoiOr0(sub[2])
		if season == 0 {
			season = atoiOr0(sub[1]) // 有意偏离脚本：S 组的季要保留（见文件头注释）
		}
		return trimBase(s[:m[0]]), episode, season
	}
	// ② 第N集 / 第N话 / 第N期（末尾）
	if m := reCNEpisode.FindStringIndex(s); m != nil {
		g := reCNEpisode.FindStringSubmatch(s)[1]
		if n, err := strconv.Atoi(g); err == nil {
			episode = n
		} else {
			episode = cnNum[g]
		}
		return trimBase(s[:m[0]]), episode, season
	}
	// ③ EPn（末尾，词边界起）
	if m := reEPNum.FindStringIndex(s); m != nil {
		episode = atoiOr0(reEPNum.FindStringSubmatch(s)[1])
		return trimBase(s[:m[0]]), episode, season
	}
	// ④ 分隔符 + 数字（末尾），要求串里有中文：`-office 08` 不算，`疯狂的办公室8` 走 ⑤
	if m := reSepNum.FindStringIndex(s); m != nil && reHan.MatchString(s) {
		episode = atoiOr0(reSepNum.FindStringSubmatch(s)[1])
		return trimBase(s[:m[0]]), episode, season
	}
	// ⑤ 中文后紧跟数字（末尾，最多 3 位）：`疯狂的办公室8` → 8
	if m := reTailNum.FindStringIndex(s); m != nil {
		head := s[:m[0]]
		if len([]rune(head)) >= 2 && reHanTail.MatchString(head) {
			episode = atoiOr0(reTailNum.FindStringSubmatch(s)[1])
			return trimBase(head), episode, season
		}
	}
	return s, 0, season
}

// explicitEpisode 只认显式集号（第N集 / SxxEyy / EPn），给 caption 用。
//
// caption 是自由文本，「更新 3 部」这类句子末尾也常有数字，套用 ④⑤ 两条宽松规则会大面积误切；
// 所以 caption 只走显式三档，宁可漏切也不造假集号。
func explicitEpisode(s string) (episode, season int) {
	if s == "" {
		return 0, 0
	}
	if reSEpisode.MatchString(s) {
		sub := reSEpisode.FindStringSubmatch(s)
		return atoiOr0(sub[2]), atoiOr0(sub[1])
	}
	if reCNEpisode.MatchString(s) {
		g := reCNEpisode.FindStringSubmatch(s)[1]
		if n, err := strconv.Atoi(g); err == nil {
			return n, 0
		}
		return cnNum[g], 0
	}
	if reEPNum.MatchString(s) {
		return atoiOr0(reEPNum.FindStringSubmatch(s)[1]), 0
	}
	return 0, 0
}

// parseCaption 从说明文本里取（剧名, 集号, 季）：剧名取「切掉显式集号后缀的前缀」。
func parseCaption(s, kind string) (base string, episode, season int) {
	if s == "" {
		return "", 0, 0
	}
	season = seasonOf(s)
	if k := strings.ToLower(strings.TrimSpace(kind)); k != kindVideo && k != kindDocument {
		return s, 0, season
	}
	episode, epSeason := explicitEpisode(s)
	if season == 0 {
		season = epSeason
	}
	if episode > 0 {
		base = s
		for _, re := range []*regexp.Regexp{reSEpisode, reCNEpisode, reEPNum} {
			if m := re.FindStringIndex(base); m != nil {
				base = trimBase(base[:m[0]])
				break
			}
		}
		return base, episode, season
	}
	return s, 0, season
}

// seasonOf 找「第二季 / 第2季」，返回季号；没有则 0。
func seasonOf(s string) int {
	m := reSeason.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	if n, err := strconv.Atoi(m[1]); err == nil {
		return n
	}
	return cnNum[m[1]]
}

// IsJunkName 判断一个原始文件名是不是「系统名」（IMG_6025、video_1234、sticker…）。
// junk 不进 series：它们没有剧名，进去只会把统计口径污染成噪音。
func IsJunkName(raw string) bool {
	return reJunkName.MatchString(strings.TrimSpace(raw))
}

// trimBase 修掉切完集号后残留的分隔符与标点。
func trimBase(s string) string { return strings.Trim(s, " -_.·") }

// atoiOr0 把数字串转 int；转不了按 0 处理（正则已保证是数字，这里只是防御）。
func atoiOr0(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}
