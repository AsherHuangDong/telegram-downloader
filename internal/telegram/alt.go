package telegram

import (
	"context"
	"fmt"
	"strings"

	"github.com/gotd/td/tg"

	"github.com/iyear/tdl/core/tmedia"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// AltDoc 是一条视频的另一个清晰度版本（Telegram 的 alt_documents）。
type AltDoc struct {
	ID     int64  `json:"id"`
	Label  string `json:"label"`
	Size   int64  `json:"size"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// AltDocs 列出某条视频消息的其它清晰度（没有就返回空）。
func (c *Client) AltDocs(ctx context.Context, chatID int64, messageID int) ([]AltDoc, error) {
	api := c.API()
	if api == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	manager := c.Peers(ctx)
	if manager == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	peer, err := resolvePeer(ctx, manager, chatID)
	if err != nil {
		return nil, err
	}
	_ = peer
	msg, err := c.rawMessageAt(ctx, chatID, messageID)
	if err != nil {
		return nil, err
	}
	raw, ok := msg.GetMedia()
	if !ok {
		return nil, nil
	}
	mediaDoc, ok := raw.(*tg.MessageMediaDocument)
	if !ok || len(mediaDoc.AltDocuments) == 0 {
		return nil, nil
	}
	out := make([]AltDoc, 0, len(mediaDoc.AltDocuments))
	for _, item := range mediaDoc.AltDocuments {
		doc, ok := item.(*tg.Document)
		if !ok {
			continue
		}
		w, h := docDims(doc)
		out = append(out, AltDoc{
			ID:     doc.ID,
			Label:  qualityLabel(w, h),
			Size:   doc.Size,
			Width:  w,
			Height: h,
		})
	}
	return out, nil
}

// ResolveAltMedia 把某个清晰度版本解析成可下载的媒体位置。
func (c *Client) ResolveAltMedia(ctx context.Context, chatID int64, messageID int, docID int64) (*tmedia.Media, error) {
	api := c.API()
	if api == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	manager := c.Peers(ctx)
	if manager == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	peer, err := resolvePeer(ctx, manager, chatID)
	if err != nil {
		return nil, err
	}
	_ = peer
	msg, err := c.rawMessageAt(ctx, chatID, messageID)
	if err != nil {
		return nil, err
	}
	raw, ok := msg.GetMedia()
	if !ok {
		return nil, apperr.New(apperr.CodeNotFound, "这条消息没有媒体")
	}
	mediaDoc, ok := raw.(*tg.MessageMediaDocument)
	if !ok {
		return nil, apperr.New(apperr.CodeNotFound, "这条消息不是文件")
	}
	for _, item := range mediaDoc.AltDocuments {
		doc, ok := item.(*tg.Document)
		if !ok || doc.ID != docID {
			continue
		}
		name := docFileName(doc)
		if name == "" {
			name = fmt.Sprintf("video_%d.mp4", doc.ID)
		}
		return &tmedia.Media{
			InputFileLoc: &tg.InputDocumentFileLocation{
				ID:            doc.ID,
				AccessHash:    doc.AccessHash,
				FileReference: doc.FileReference,
			},
			Name: name,
			Size: doc.Size,
			DC:   doc.DCID,
			Date: int64(doc.Date),
		}, nil
	}
	return nil, apperr.New(apperr.CodeNotFound, "这个清晰度已经不存在了")
}

// docDims 从视频属性里取宽高。
func docDims(doc *tg.Document) (int, int) {
	for _, attr := range doc.Attributes {
		if v, ok := attr.(*tg.DocumentAttributeVideo); ok {
			return v.W, v.H
		}
	}
	for _, attr := range doc.Attributes {
		if v, ok := attr.(*tg.DocumentAttributeImageSize); ok {
			return v.W, v.H
		}
	}
	return 0, 0
}

// qualityLabel 按短边给一个习惯的清晰度标签（360p / 720p / 1080p…）。
func qualityLabel(w, h int) string {
	short := w
	if h < w {
		short = h
	}
	if short <= 0 {
		return "其它"
	}
	return fmt.Sprintf("%dp", short)
}

// docFileName 取文档属性里的原始文件名。
func docFileName(doc *tg.Document) string {
	for _, attr := range doc.Attributes {
		if v, ok := attr.(*tg.DocumentAttributeFilename); ok {
			return strings.TrimSpace(v.FileName)
		}
	}
	return ""
}