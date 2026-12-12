package telegram

import (
	"context"
	"math"

	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// thumbByteLimit 预览图的最大字节数，防止挑到超大尺寸把内存撑爆。
const thumbByteLimit = 2 * 1024 * 1024

// MediaThumbBytes 取一条消息的预览图字节（JPEG），供列表滚动时快速出图。
//
// 只取 Telegram 已经生成好的尺寸（照片的 m/s/x/y/w、文档的 thumbs），
// 不下载原始文件，所以几十 KB 就能出一屏；点击大图时才拉原图。
func (c *Client) MediaThumbBytes(ctx context.Context, chatID int64, messageID int, maxW int) ([]byte, error) {
	api := c.API()
	if api == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	if maxW <= 0 {
		maxW = 640
	}
	msg, err := c.rawMessageAt(ctx, chatID, messageID)
	if err != nil {
		return nil, err
	}
	loc, size, err := thumbLocationFor(msg, maxW)
	if err != nil {
		return nil, err
	}
	limit := int(size)
	if limit <= 0 || limit > thumbByteLimit {
		limit = 512 * 1024
	}
	data, err := fetchFileBytes(ctx, api, loc, limit, "获取预览图失败")
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, apperr.New(apperr.CodeNotFound, "这条消息没有可用预览图")
	}
	return data, nil
}

// thumbLocationFor 挑一个宽度最接近 maxW 的服务器尺寸。
func thumbLocationFor(m *tg.Message, maxW int) (tg.InputFileLocationClass, int, error) {
	raw, ok := m.GetMedia()
	if !ok {
		return nil, 0, apperr.New(apperr.CodeNotFound, "这条消息没有媒体")
	}

	switch v := raw.(type) {
	case *tg.MessageMediaPhoto:
		photo, ok := v.Photo.(*tg.Photo)
		if !ok {
			return nil, 0, apperr.New(apperr.CodeNotFound, "图片已被清理，没有预览")
		}
		size, nbytes, ok := pickSizeFor(photo.Sizes, maxW)
		if !ok {
			return nil, 0, apperr.New(apperr.CodeNotFound, "这条图片没有预览尺寸")
		}
		return &tg.InputPhotoFileLocation{
			ID:            photo.ID,
			AccessHash:    photo.AccessHash,
			FileReference: photo.FileReference,
			ThumbSize:     size.GetType(),
		}, nbytes, nil

	case *tg.MessageMediaDocument:
		doc, ok := v.Document.(*tg.Document)
		if !ok {
			return nil, 0, apperr.New(apperr.CodeNotFound, "文件已被清理，没有预览")
		}
		size, nbytes, ok := pickSizeFor(doc.Thumbs, maxW)
		if !ok {
			return nil, 0, apperr.New(apperr.CodeNotFound, "这个文件没有预览图")
		}
		return &tg.InputDocumentFileLocation{
			ID:            doc.ID,
			AccessHash:    doc.AccessHash,
			FileReference: doc.FileReference,
			ThumbSize:     size.GetType(),
		}, nbytes, nil

	default:
		return nil, 0, apperr.New(apperr.CodeNotFound, "这种媒体没有预览图")
	}
}

// pickSizeFor 选「不小于 maxW 里最小的一个」；都太小时取最大的。
func pickSizeFor(sizes []tg.PhotoSizeClass, maxW int) (tg.PhotoSizeClass, int, bool) {
	var best tg.PhotoSizeClass
	var bestW int
	var biggest tg.PhotoSizeClass
	var biggestW int
	var bytes int
	for _, s := range sizes {
		if s == nil {
			continue
		}
		// 只认真实可下载的尺寸；stripped/path/progressive 只是占位，取回来不是图片。
		ps, ok := s.(*tg.PhotoSize)
		if !ok || ps.Size <= 0 || ps.W <= 0 {
			continue
		}
		w := ps.W
		area := ps.W * ps.H
		if area > biggestW {
			biggest, biggestW = s, area
		}
		if w >= maxW && (best == nil || w < bestW || (w == bestW && area < bestW)) {
			best, bestW = s, w
		}
	}
	pick := best
	if pick == nil {
		pick = biggest
	}
	if pick == nil {
		return nil, 0, false
	}
	w, h, _ := sizeDims(pick)
	_ = h
	switch v := pick.(type) {
	case *tg.PhotoSize:
		bytes = v.Size
	}
	if bytes == 0 {
		// 拿不到精确大小时按像素估一个上限，够 fetchFileBytes 循环读取用。
		bytes = int(math.Min(float64(w*4*4*256), thumbByteLimit))
	}
	return pick, bytes, true
}