package telegram

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gotd/td/tg"
)

// TextLink 是消息正文里的一段可点击链接。
//
// Offset / Length 都按 Unicode 码点计（不是 UTF-16 码元），这样前端用
// Array.from(text) 切出来的下标与这里一一对应；Telegram 服务端返回的
// entities 是 UTF-16 码元，进这里之前已经换算过。
type TextLink struct {
	// Offset 在正文里的起始位置（码点）。
	Offset int `json:"offset"`
	// Length 长度（码点）。
	Length int `json:"length"`
	// Text 正文里显示的文字。
	Text string `json:"text"`
	// URL 归一化后的地址。
	URL string `json:"url"`
	// Kind 链接种类：tg=会话/消息，web=普通网页。
	Kind string `json:"kind"`
}

// bareLinkRe 兜底抓正文里没有被 entities 标记的 t.me 链接。
//
// 正常消息都由服务端附带 entities，但转发、导出的文本、以及某些旧消息
// 里链接是纯文本，这时候靠这个正则也能点。
var bareLinkRe = regexp.MustCompile(
	`(?i)(?:https?://)?(?:t\.me|telegram\.me|telegram\.dog)/[+A-Za-z0-9_]+(?:/[A-Za-z0-9_]+)?`)

// bareMentionRe 兜底抓 @用户名。
var bareMentionRe = regexp.MustCompile(`@[A-Za-z][A-Za-z0-9_]{3,31}`)

// textLinks 从正文与实体里算出可点击片段。
func textLinks(text string, entities []tg.MessageEntityClass) []TextLink {
	if text == "" {
		return nil
	}
	runes := []rune(text)
	bounds := utf16Boundaries(text)

	out := make([]TextLink, 0, len(entities))
	for _, entity := range entities {
		offset, length := entitySpan(entity)
		if offset < 0 || length <= 0 {
			continue
		}
		start, ok := bounds[offset]
		if !ok {
			continue
		}
		end, ok := bounds[offset+length]
		if !ok || end <= start || end > len(runes) {
			continue
		}
		shown := string(runes[start:end])

		var raw string
		switch v := entity.(type) {
		case *tg.MessageEntityURL:
			raw = shown
		case *tg.MessageEntityTextURL:
			raw = v.URL
		case *tg.MessageEntityMention:
			raw = "https://t.me/" + strings.TrimPrefix(shown, "@")
		default:
			continue
		}

		url, kind, ok := NormalizeTextLink(raw)
		if !ok {
			continue
		}
		out = append(out, TextLink{
			Offset: start,
			Length: end - start,
			Text:   shown,
			URL:    url,
			Kind:   kind,
		})
	}

	out = append(out, bareLinks(text, runes, out)...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Offset < out[j].Offset })
	return out
}

// entitySpan 取出实体的 UTF-16 区间。
func entitySpan(entity tg.MessageEntityClass) (int, int) {
	switch v := entity.(type) {
	case *tg.MessageEntityURL:
		return v.Offset, v.Length
	case *tg.MessageEntityTextURL:
		return v.Offset, v.Length
	case *tg.MessageEntityMention:
		return v.Offset, v.Length
	}
	return -1, 0
}

// utf16Boundaries 把「UTF-16 码元偏移」映射到「码点偏移」。
func utf16Boundaries(text string) map[int]int {
	m := make(map[int]int, len(text)+2)
	u16, runeIdx := 0, 0
	m[0] = 0
	for _, ch := range text {
		runeIdx++
		if ch > 0xFFFF {
			u16 += 2
		} else {
			u16++
		}
		m[u16] = runeIdx
	}
	return m
}

// bareLinks 兜底扫描没有被实体覆盖的链接，避免「纯文本 t.me 链接点不动」。
func bareLinks(text string, runes []rune, existing []TextLink) []TextLink {
	var out []TextLink
	add := func(start, end int, raw string) {
		if start < 0 || end > len(runes) || end <= start {
			return
		}
		for _, item := range existing {
			if start < item.Offset+item.Length && item.Offset < end {
				return
			}
		}
		url, kind, ok := NormalizeTextLink(raw)
		if !ok {
			return
		}
		out = append(out, TextLink{
			Offset: start,
			Length: end - start,
			Text:   string(runes[start:end]),
			URL:    url,
			Kind:   kind,
		})
	}

	for _, loc := range bareLinkRe.FindAllStringIndex(text, -1) {
		start := utf8.RuneCountInString(text[:loc[0]])
		end := utf8.RuneCountInString(text[:loc[1]])
		if start > 0 && isWordRune(runes[start-1]) {
			// 前面还连着字母数字，多半是别的域名的一部分。
			continue
		}
		add(start, end, text[loc[0]:loc[1]])
	}

	for _, loc := range bareMentionRe.FindAllStringIndex(text, -1) {
		start := utf8.RuneCountInString(text[:loc[0]])
		end := utf8.RuneCountInString(text[:loc[1]])
		if start > 0 && isWordRune(runes[start-1]) {
			continue
		}
		add(start, end, text[loc[0]:loc[1]])
	}
	return out
}

// isWordRune 判断字符是否属于「用户名/链接的一部分」。
func isWordRune(r rune) bool {
	return r == '_' || r == '/' || unicode.IsLetter(r) || unicode.IsDigit(r)
}
