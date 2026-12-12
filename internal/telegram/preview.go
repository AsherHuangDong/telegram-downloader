package telegram

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// thumbMaxBytes 是一个缩略图上限定，超过就不再追加（缩略图通常几十 KB）。
const thumbMaxBytes = 512 * 1024

// thumbChunk 是单次 upload.getFile 请求的字节数。
const thumbChunk = 64 * 1024

// thumbEntry 是缩略图缓存条目，成功与失败都缓存，避免反复请求坏消息。
type thumbEntry struct {
	data string
	err  error
}

// MediaThumb 返回一条消息媒体缩略图的 data URI（image/jpeg;base64,...）。
//
// 只取服务器已经生成的缩略图（photo 的某个尺寸 / document 的 thumbs），
// 不下载原始文件，所以调用代价很小；结果按 会话:消息 缓存在内存里。
func (c *Client) MediaThumb(ctx context.Context, chatID int64, messageID int) (string, error) {
	if chatID == 0 || messageID <= 0 {
		return "", apperr.New(apperr.CodeInvalidArgument, "会话或消息 ID 无效")
	}
	key := fmt.Sprintf("%d:%d", chatID, messageID)

	c.thumbMu.Lock()
	if c.thumbCache != nil {
		if hit, ok := c.thumbCache[key]; ok {
			c.thumbMu.Unlock()
			return hit.data, hit.err
		}
	}
	c.thumbMu.Unlock()

	data, err := c.fetchThumb(ctx, chatID, messageID)

	c.thumbMu.Lock()
	if c.thumbCache == nil {
		c.thumbCache = make(map[string]thumbEntry, 64)
	}
	// 简单上限：缓存过多时整体丢弃重来，比维护 LRU 省事且够用。
	if len(c.thumbCache) > 600 {
		c.thumbCache = make(map[string]thumbEntry, 64)
	}
	c.thumbCache[key] = thumbEntry{data: data, err: err}
	c.thumbMu.Unlock()

	return data, err
}

// fetchThumb 真正去取缩略图字节。
func (c *Client) fetchThumb(ctx context.Context, chatID int64, messageID int) (string, error) {
	api := c.API()
	if api == nil {
		return "", apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	manager := c.Peers(ctx)
	if manager == nil {
		return "", apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	peer, err := resolvePeer(ctx, manager, chatID)
	if err != nil {
		return "", err
	}
	msg, err := c.rawMessage(ctx, peer, messageID)
	if err != nil {
		return "", err
	}

	loc, err := thumbLocation(msg)
	if err != nil {
		return "", err
	}

	raw, err := fetchFileBytes(ctx, api, loc, thumbMaxBytes, "获取预览图失败")
	if err != nil {
		return "", err
	}
	if len(raw) == 0 {
		return "", apperr.New(apperr.CodeNotFound, "这条消息没有可用预览图")
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(raw), nil
}

// fetchFileBytes 按分片把一个文件位置读到内存里，最多 max 字节。
//
// 缩略图与头像共用：两者都是「小图、一次取完」，没必要走下载器的落盘链路。
func fetchFileBytes(ctx context.Context, api *tg.Client, loc tg.InputFileLocationClass, max int, what string) ([]byte, error) {
	var buf bytes.Buffer
	offset := int64(0)
	for buf.Len() < max {
		result, err := api.UploadGetFile(ctx, &tg.UploadGetFileRequest{
			Location: loc,
			Offset:   offset,
			Limit:    thumbChunk,
		})
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeNetwork, what, err)
		}
		file, ok := result.(*tg.UploadFile)
		if !ok {
			return nil, apperr.New(apperr.CodeNetwork, "服务器返回了不支持的文件类型")
		}
		buf.Write(file.Bytes)
		offset += int64(len(file.Bytes))
		// 返回不足一个分片说明已经读完。
		if len(file.Bytes) < thumbChunk {
			break
		}
	}
	return buf.Bytes(), nil
}

// thumbLocation 从消息里挑一个缩略图尺寸，组装成 upload.getFile 的位置参数。
func thumbLocation(m *tg.Message) (tg.InputFileLocationClass, error) {
	raw, ok := m.GetMedia()
	if !ok {
		return nil, apperr.New(apperr.CodeNotFound, "这条消息没有媒体")
	}

	switch v := raw.(type) {
	case *tg.MessageMediaPhoto:
		photo, ok := v.Photo.(*tg.Photo)
		if !ok {
			return nil, apperr.New(apperr.CodeNotFound, "图片已被清理，没有预览")
		}
		size, ok := pickThumb(photo.Sizes)
		if !ok {
			return nil, apperr.New(apperr.CodeNotFound, "这条图片没有预览尺寸")
		}
		return &tg.InputPhotoFileLocation{
			ID:            photo.ID,
			AccessHash:    photo.AccessHash,
			FileReference: photo.FileReference,
			ThumbSize:     size,
		}, nil

	case *tg.MessageMediaDocument:
		doc, ok := v.Document.(*tg.Document)
		if !ok {
			return nil, apperr.New(apperr.CodeNotFound, "文件已被清理，没有预览")
		}
		size, ok := pickThumb(doc.Thumbs)
		if !ok {
			return nil, apperr.New(apperr.CodeNotFound, "这个文件没有预览图")
		}
		return &tg.InputDocumentFileLocation{
			ID:            doc.ID,
			AccessHash:    doc.AccessHash,
			FileReference: doc.FileReference,
			ThumbSize:     size,
		}, nil

	default:
		return nil, apperr.New(apperr.CodeNotFound, "这种媒体没有预览图")
	}
}

// pickThumb 在尺寸列表里挑一个「看得清又不大」的：
// 优先 m（320px），其次 s、x，再退到最大的一个。
func pickThumb(sizes []tg.PhotoSizeClass) (string, bool) {
	byType := make(map[string]tg.PhotoSizeClass, len(sizes))
	var best tg.PhotoSizeClass
	var bestArea int
	for _, s := range sizes {
		if s == nil {
			continue
		}
		byType[s.GetType()] = s
		if w, h, ok := sizeDims(s); ok {
			if area := w * h; area > bestArea {
				bestArea = area
				best = s
			}
		}
	}
	for _, want := range []string{"m", "s", "x"} {
		if s, ok := byType[want]; ok {
			return s.GetType(), true
		}
	}
	if best != nil {
		return best.GetType(), true
	}
	return "", false
}

// sizeDims 读取一个尺寸对象的宽高（空尺寸返回 false）。
func sizeDims(s tg.PhotoSizeClass) (width int, height int, ok bool) {
	switch v := s.(type) {
	case *tg.PhotoSize:
		return v.W, v.H, true
	case *tg.PhotoCachedSize:
		return v.W, v.H, true
	default:
		return 0, 0, false
	}
}

// mediaDims 提取媒体的宽、高与时长（视频秒数），取不到时返回 0。
//
// 图片从 Photo.sizes 的最大尺寸拿，文档从属性里拿：
// DocumentAttributeVideo 带 W/H/Duration，DocumentAttributeImageSize 只有 W/H。
func mediaDims(raw tg.MessageMediaClass) (width int, height int, duration int) {
	switch v := raw.(type) {
	case *tg.MessageMediaPhoto:
		photo, ok := v.Photo.(*tg.Photo)
		if !ok {
			return 0, 0, 0
		}
		for _, s := range photo.Sizes {
			w, h, ok := sizeDims(s)
			if !ok {
				continue
			}
			if w*h >= width*height {
				width, height = w, h
			}
		}
		return width, height, 0

	case *tg.MessageMediaDocument:
		doc, ok := v.Document.(*tg.Document)
		if !ok {
			return 0, 0, 0
		}
		for _, attr := range doc.Attributes {
			switch a := attr.(type) {
			case *tg.DocumentAttributeVideo:
				width, height = a.W, a.H
				duration = int(a.Duration)
			case *tg.DocumentAttributeImageSize:
				if width == 0 || a.W*a.H > width*height {
					width, height = a.W, a.H
				}
			case *tg.DocumentAttributeAudio:
				duration = int(a.Duration)
			}
		}
		return width, height, duration

	default:
		return 0, 0, 0
	}
}

// hasThumb 判断消息里的媒体是否带服务器缩略图。
func hasThumb(raw tg.MessageMediaClass) bool {
	switch v := raw.(type) {
	case *tg.MessageMediaPhoto:
		photo, ok := v.Photo.(*tg.Photo)
		if !ok {
			return false
		}
		_, ok = pickThumb(photo.Sizes)
		return ok
	case *tg.MessageMediaDocument:
		doc, ok := v.Document.(*tg.Document)
		if !ok {
			return false
		}
		_, ok = pickThumb(doc.Thumbs)
		return ok
	default:
		return false
	}
}

// Hashtags 从消息文本里抽出 #标签（去重，保留 #）。
//
// 只做展示与点击用，不参与搜索：搜索走 Telegram 自己的 hashtag 索引，
// 直接拿 "#标签" 当关键词查即可。
func Hashtags(text string) []string {
	fields := strings.Fields(text)
	seen := make(map[string]bool, len(fields))
	out := make([]string, 0, 4)
	for _, f := range fields {
		if !strings.HasPrefix(f, "#") || len([]rune(f)) < 2 {
			continue
		}
		// 去掉标点尾巴，保留 # 与标签本体。
		tag := strings.TrimRight(f, ".,;:!?)]}，。；：！？）】、")
		if !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
		}
	}
	return out
}