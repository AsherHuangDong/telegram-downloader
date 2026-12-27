package telegram

import (
	"context"

	"github.com/gotd/td/tg"
)

// ResolveDocID 返回一条消息的内容标识：文档取 Document.ID，图片取 Photo.ID，其它为 0。
//
// 与片库索引里的 document_id 是同一个口径。它在 Telegram 里是文件内容的标识，
// 转发多少次都不变，所以下载层能用它判断「这份文件本地已经有了」。
// 消息本身走 rawMessageAt，命中消息缓存时不产生额外 RPC。
func (c *Client) ResolveDocID(ctx context.Context, chatID int64, messageID int) (int64, error) {
	m, err := c.rawMessageAt(ctx, chatID, messageID)
	if err != nil {
		return 0, err
	}
	return docIDOfMessage(m), nil
}

// docIDOfMessage 从原始消息里取内容标识；没有媒体或无 ID 时返回 0。
func docIDOfMessage(m *tg.Message) int64 {
	if m == nil {
		return 0
	}
	raw, ok := m.GetMedia()
	if !ok {
		return 0
	}
	switch media := raw.(type) {
	case *tg.MessageMediaPhoto:
		if photo, pok := media.Photo.(*tg.Photo); pok {
			return photo.ID
		}
	case *tg.MessageMediaDocument:
		if doc, dok := media.Document.(*tg.Document); dok {
			return doc.ID
		}
	}
	return 0
}
