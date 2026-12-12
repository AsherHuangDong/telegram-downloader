package telegram

import (
	"context"
	"fmt"
	"sort"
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
	if !ok {
		return nil, nil
	}
	return collectAltDocs(mediaDoc.Document, mediaDoc.AltDocuments), nil
}

// collectAltDocs 把 alt_documents 整理成界面上能直接用的清晰度列表：
// 去掉原画自己、按「宽×高」去重、按像素数从大到小排。
func collectAltDocs(main tg.DocumentClass, alts []tg.DocumentClass) []AltDoc {
	if len(alts) == 0 {
		return nil
	}
	var mainID int64
	var mainW, mainH int
	if doc, ok := main.(*tg.Document); ok {
		mainID = doc.ID
		mainW, mainH = docDims(doc)
	}

	// Telegram 的 alt_documents 会把同一分辨率的不同封装/编码各列一条，
	// 界面上就会出现 1080p、1080p、720p、720p……所以按「宽×高」归并，
	// 同一分辨率只保留体积最小的那个（同等画质下更快出图）；和原画同分辨率
	// 的版本也没必要重复出现。
	type key struct{ w, h int }
	picked := make(map[key]*tg.Document)
	order := make([]key, 0, len(alts))
	for _, item := range alts {
		doc, ok := item.(*tg.Document)
		if !ok || doc.ID == mainID {
			continue
		}
		w, h := docDims(doc)
		if mainW > 0 && w == mainW && h == mainH {
			continue
		}
		k := key{w, h}
		cur, ok := picked[k]
		if !ok {
			picked[k] = doc
			order = append(order, k)
			continue
		}
		if doc.Size > 0 && (cur.Size == 0 || doc.Size < cur.Size) {
			picked[k] = doc
		}
	}

	out := make([]AltDoc, 0, len(order))
	for _, k := range order {
		doc := picked[k]
		out = append(out, AltDoc{
			ID:     doc.ID,
			Label:  qualityLabel(k.w, k.h, doc.Size),
			Size:   doc.Size,
			Width:  k.w,
			Height: k.h,
		})
	}
	// 分辨率从大到小排，原画之外的第一个通常就是最接近原画的。
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Width*out[i].Height > out[j].Width*out[j].Height
	})
	return out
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

// qualityLabel 给出「真实的」分辨率标签：有宽高就显示 1920×1080，
// 拿不到尺寸时退回体积，避免出现一堆没有信息量的「其它」。
func qualityLabel(w, h int, size int64) string {
	if w > 0 && h > 0 {
		return fmt.Sprintf("%d×%d", w, h)
	}
	if size > 0 {
		return fmt.Sprintf("%.1fMB", float64(size)/(1024*1024))
	}
	return "未知清晰度"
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