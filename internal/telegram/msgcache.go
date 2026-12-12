package telegram

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// 消息缓存：列表翻页拿到的原始消息留一份，缩略图/清晰度解析就不用再走一次 RPC。
const (
	msgCacheTTL   = 10 * time.Minute
	msgCacheLimit = 4000
)

type msgEntry struct {
	msg *tg.Message
	at  time.Time
}

var (
	msgCacheMu sync.Mutex
	msgCache   = map[string]msgEntry{}
)

func msgKey(chatID int64, messageID int) string {
	return fmt.Sprintf("%d:%d", chatID, messageID)
}

// cacheMessage 记住一条已经取回来的消息（只在带媒体时才有缓存价值）。
func (c *Client) cacheMessage(chatID int64, m *tg.Message) {
	if m == nil || chatID == 0 {
		return
	}
	if _, ok := m.GetMedia(); !ok {
		return
	}
	msgCacheMu.Lock()
	if len(msgCache) > msgCacheLimit {
		msgCache = map[string]msgEntry{}
	}
	msgCache[msgKey(chatID, m.ID)] = msgEntry{msg: m, at: time.Now()}
	msgCacheMu.Unlock()
}

// cachedMessage 取一条缓存里的消息（过期或不存在返回 false）。
func (c *Client) cachedMessage(chatID int64, messageID int) (*tg.Message, bool) {
	msgCacheMu.Lock()
	entry, ok := msgCache[msgKey(chatID, messageID)]
	msgCacheMu.Unlock()
	if !ok || time.Since(entry.at) > msgCacheTTL {
		return nil, false
	}
	return entry.msg, true
}

// rawMessageAt 按会话 ID 取原始消息：先查缓存，未命中再走一次精确查询。
func (c *Client) rawMessageAt(ctx context.Context, chatID int64, messageID int) (*tg.Message, error) {
	if m, ok := c.cachedMessage(chatID, messageID); ok {
		return m, nil
	}
	manager := c.Peers(ctx)
	if manager == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	peer, err := resolvePeer(ctx, manager, chatID)
	if err != nil {
		return nil, err
	}
	msg, err := c.rawMessage(ctx, peer, messageID)
	if err != nil {
		return nil, err
	}
	c.cacheMessage(chatID, msg)
	return msg, nil
}