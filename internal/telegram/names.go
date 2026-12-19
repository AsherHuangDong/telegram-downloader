package telegram

import (
	"path"
	"strconv"
	"strings"
	"unicode"

	"github.com/gotd/td/tg"
)

// 缺文件名时，文案里可能带着整段推广词，截断到 60 个字符以免撑爆文件名。
const captionNameLimit = 60

// prettyName 把 tmedia 给的「原始文件名」修正成用户看得懂的名字。
//
// Telegram 的照片本身没有文件名，tdl 用照片 ID 顶替（5123099938165731331.jpg）；
// 一部分频道上传的视频/文档也没带 DocumentAttributeFilename，tdl 同样退回文档 ID。
// 这两种都是「机器名」，界面和下载目录里既认不出是什么、也没法排序，所以按下面的
// 优先级重新取名：
//
//  1. 有真实文件名（上传时带的那个）→ 原样使用，哪怕它本身带日期也只是原名；
//  2. 没有文件名 → 用消息文案（频道里短剧的视频常常只有文案写着哪一集，
//     如「#《琼明神女录》EP3」），取第一行、去掉开头的表情/符号、限长；
//  3. 文案也是空的 → 类型_消息ID，如 video_6193.mp4：稳定、可排序、能对应回原消息。
//
// 之前这里第 2、3 步是用「类型_上传时间」生成 video_2026-12-19_11-09-29.mp4，
// 用户看到的名字几乎只有日期，既认不出内容、又和同期文件重名，所以换掉。
func prettyName(raw string, media tg.MessageMediaClass, caption string, messageID int, mime string) string {
	raw = strings.TrimSpace(raw)
	if raw != "" && !looksGenerated(raw) {
		return raw
	}

	ext := strings.ToLower(path.Ext(raw))
	if ext == "" {
		ext = extFromMime(mime)
	}
	if ext == "" {
		ext = ".bin"
	}

	if stem := captionStem(caption); stem != "" {
		return stem + ext
	}

	return mediaKindName(media) + "_" + strconv.Itoa(messageID) + ext
}

// captionStem 从消息文案里抽出一个能当文件名的片段。
//
// 只取第一行（后面的多是推广链接），去掉开头的表情与装饰符号（「😀😀😀 #《剧名》」→
// 「《剧名》」），把文件名非法字符换成下划线，再按字符数截断。整行只有表情、
// 截完没有任何字母/数字时返回空串，交给「类型_消息ID」兜底。
func captionStem(caption string) string {
	line := caption
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line = line[:i]
	}
	line = strings.TrimSpace(line)

	// 去掉开头连续的表情/装饰字符，但保留开头的书名号、括号这类有意义的标点。
	runes := []rune(line)
	start := 0
	for start < len(runes) && !unicode.IsLetter(runes[start]) && !unicode.IsDigit(runes[start]) &&
		!strings.ContainsRune("《（(【[「『\"'", runes[start]) {
		start++
	}
	line = strings.TrimSpace(string(runes[start:]))

	line = sanitizeSegment(line)
	if len([]rune(line)) > captionNameLimit {
		line = string([]rune(line)[:captionNameLimit])
	}
	line = strings.Trim(line, " ._-")
	if line == "" || line == "." || line == ".." {
		return ""
	}

	// 只有符号/表情的名字没法用来识别文件，也算没有文案。
	hasContent := false
	for _, r := range line {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			hasContent = true
			break
		}
	}
	if !hasContent {
		return ""
	}
	return line
}

// sanitizeSegment 把文件名里不允许的字符换成下划线，并把换行压成空格。
func sanitizeSegment(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\\' || r == '/' || r == ':' || r == '*' ||
			r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			b.WriteRune('_')
		case r == '\r' || r == '\n' || r == '\t':
			b.WriteRune(' ')
		case r < 0x20 || r == 0x7f:
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// looksGenerated 判断 tdl 的名字是不是「拿 ID 顶替」生成的：
// 文件名主体全是数字（如 5123099938165731331.jpg）。
func looksGenerated(name string) bool {
	stem := strings.TrimSuffix(name, path.Ext(name))
	if stem == "" {
		return true
	}
	for _, r := range stem {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// mediaKindName 给出文件名前缀：photo / video / audio / voice / sticker / gif / file。
func mediaKindName(media tg.MessageMediaClass) string {
	switch m := media.(type) {
	case *tg.MessageMediaPhoto:
		return "photo"
	case *tg.MessageMediaDocument:
		doc, ok := m.Document.(*tg.Document)
		if !ok {
			return "file"
		}
		for _, attr := range doc.Attributes {
			switch attr.(type) {
			case *tg.DocumentAttributeVideo:
				return "video"
			case *tg.DocumentAttributeAnimated:
				return "gif"
			case *tg.DocumentAttributeSticker:
				return "sticker"
			case *tg.DocumentAttributeAudio:
				if a, ok := attr.(*tg.DocumentAttributeAudio); ok && a.Voice {
					return "voice"
				}
				return "audio"
			}
		}
		return "file"
	default:
		return "file"
	}
}

// extFromMime 在拿不到扩展名时按 MIME 猜一个，保证落盘文件能被系统识别。
func extFromMime(mime string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "video/mp4":
		return ".mp4"
	case "video/webm":
		return ".webm"
	case "video/quicktime":
		return ".mov"
	case "audio/mpeg":
		return ".mp3"
	case "audio/mp4", "audio/m4a":
		return ".m4a"
	case "audio/ogg", "audio/opus":
		return ".ogg"
	default:
		return ""
	}
}

// mimeOf 取出媒体自带的 MIME（照片统一按 Telegram 的压缩格式算 jpg）。
func mimeOf(media tg.MessageMediaClass) string {
	switch m := media.(type) {
	case *tg.MessageMediaPhoto:
		return "image/jpeg"
	case *tg.MessageMediaDocument:
		if doc, ok := m.Document.(*tg.Document); ok {
			return doc.MimeType
		}
	}
	return ""
}
