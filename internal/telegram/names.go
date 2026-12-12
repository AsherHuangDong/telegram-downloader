package telegram

import (
	"path"
	"strings"
	"time"

	"github.com/gotd/td/tg"
)

// prettyName 把 tmedia 给的「原始文件名」修正成用户看得懂的名字。
//
// Telegram 的照片本身没有文件名，tdl 用照片 ID 顶替（5123099938165731331.jpg）；
// 一部分频道上传的文档也没带 DocumentAttributeFilename，tdl 同样退回文档 ID。
// 这两种在界面和下载目录里都像是「随机串」，所以这里统一换成
// photo_2026-03-26_13-16-20.jpg / video_2026-03-26_13-16-20.mp4 这类按类型 + 时间
// 生成的名字：可读、可排序、同一条消息多次取到的一致（不会每次变）。
//
// 真正的原始文件名（DocumentAttributeFilename）原样保留，不做任何改写。
func prettyName(raw string, media tg.MessageMediaClass, date int64, mime string) string {
	raw = strings.TrimSpace(raw)
	if !looksGenerated(raw) && raw != "" {
		return raw
	}

	ext := strings.ToLower(path.Ext(raw))
	if ext == "" {
		ext = extFromMime(mime)
	}
	if ext == "" {
		ext = ".bin"
	}

	kind := mediaKindName(media)
	stamp := time.Unix(date, 0).Local().Format("2006-01-02_15-04-05")
	return kind + "_" + stamp + ext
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