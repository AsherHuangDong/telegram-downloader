package telegram

import (
	"context"

	"github.com/gotd/td/tg"

	"github.com/iyear/tdl/core/tmedia"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// ResolveMedia 解析指定会话中某条消息的媒体信息。
//
// 供下载层使用：下载层只认 Resolver 接口，不直接依赖 Telegram 客户端。
//
// 实现方式：用 MessagesGetHistory 的单条查询接口按 ID 精确取消息，
// 而不是翻页——翻页会漏消息且浪费带宽。
func (c *Client) ResolveMedia(ctx context.Context, chatID int64, messageID int) (*tmedia.Media, error) {
	api := c.API()
	if api == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	manager := c.Peers(ctx)
	if manager == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	inputPeer, err := resolvePeer(ctx, manager, chatID)
	if err != nil {
		return nil, err
	}

	// 按消息 ID 精确取一条。
	//
	// 不能用 messages.getHistory 的 MaxID/OffsetID 组合：MTProto 的 MaxID 是
	// 排他上界（只返回 ID 小于 max_id 的消息），传 MaxID=messageID 恰好把目标
	// 消息本身排除掉，结果是永远查不到。这里改用按 ID 直接查询的接口：
	// 频道走 channels.getMessages，用户/普通群走 messages.getMessages。
	ids := []tg.InputMessageClass{&tg.InputMessageID{ID: messageID}}

	var messages tg.MessagesMessagesClass
	if channel, ok := inputPeer.(*tg.InputPeerChannel); ok {
		messages, err = api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: channel.ChannelID, AccessHash: channel.AccessHash},
			ID:      ids,
		})
	} else {
		messages, err = api.MessagesGetMessages(ctx, ids)
	}
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeNetwork, "获取消息内容失败", err)
	}

	var raw []tg.MessageClass
	switch r := messages.(type) {
	case *tg.MessagesMessages:
		raw = r.Messages
	case *tg.MessagesMessagesSlice:
		raw = r.Messages
	case *tg.MessagesChannelMessages:
		raw = r.Messages
	default:
		return nil, apperr.New(apperr.CodeNetwork, "服务器返回了未知的消息类型")
	}

	for _, msg := range raw {
		m, ok := msg.(*tg.Message)
		if !ok || m.ID != messageID {
			continue
		}
		media, ok := tmedia.GetMedia(m)
		if !ok {
			return nil, nil
		}
		// 和消息列表用同一套命名：有真实文件名就用真实的；没有时先用消息文案，
		// 连文案都没有才用 类型_消息ID。这样界面上看到的名字和实际落盘的文件名
		// 永远一致，也不会出现一串文档 ID 或只有日期的名字。
		if rawMedia, ok := m.GetMedia(); ok {
			media.Name = prettyName(media.Name, rawMedia, m.Message, m.ID, mimeOf(rawMedia))
		}
		return media, nil
	}

	return nil, apperr.New(apperr.CodeNotFound, "消息不存在或已被删除")
}
