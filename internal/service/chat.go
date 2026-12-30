package service

import (
	"context"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/boot"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// ChatService 暴露会话与消息浏览能力。
type ChatService struct {
	client *telegram.Client
}

// NewChatService 创建会话服务。
func NewChatService(client *telegram.Client) *ChatService {
	return &ChatService{client: client}
}

// OpenLink 打开正文里的一条会话链接：解析出会话与目标消息，交给界面跳过去。
//
// 链接可以是 t.me/name、t.me/name/123、t.me/c/<id>/123、@name 或 tg://。
// 频道没加入 / 用户名不存在时返回明确的错误，界面据此提示「打不开」。
func (s *ChatService) OpenLink(ref string) (telegram.ChatTarget, *ErrorPayload) {
	target, err := s.client.ResolveChatLink(context.Background(), ref)
	if err != nil {
		return telegram.ChatTarget{}, ptr(Failure(err))
	}
	return target, nil
}

// ListChats 分页返回会话列表。
//
// 首屏那一次（无关键词、第一页）会顺手记一笔启动阶段：发布回归要证明「会话列表真的
// 出来了」而不是窗口空了 8 秒。失败也记，且把错误码写进去——首屏报错条被清空这类
// 问题，光看界面是看不出来的。
func (s *ChatService) ListChats(offset int, limit int, search string) ([]telegram.Chat, *ErrorPayload) {
	first := offset == 0 && search == ""
	chats, err := s.client.ListChats(context.Background(), telegram.ChatQuery{
		Offset: offset,
		Limit:  limit,
		Search: search,
	})
	if err != nil {
		if first {
			boot.Mark("chats-error", "code", string(apperr.CodeOf(err)), "err", apperr.MessageOf(err))
		}
		return nil, ptr(Failure(err))
	}
	if first {
		unread := 0
		for _, c := range chats {
			unread += c.UnreadCount
		}
		boot.Mark("chats-ready", "chats", len(chats), "unread", unread, "ids", telegram.ChatIDsDigest(chats))
	}
	return chats, nil
}

// MarkAllRead 把所有有未读的会话标记为已读；返回扫过 / 标成功 / 失败三个数。
func (s *ChatService) MarkAllRead() (telegram.ReadResult, *ErrorPayload) {
	res, err := s.client.MarkAllRead(context.Background(), 1000)
	if err != nil {
		return res, ptr(Failure(err))
	}
	return res, nil
}

// MarkRead 进入会话时把未读清零（服务端 readHistory，官方客户端同样口径）。
func (s *ChatService) MarkRead(chatID int64) *ErrorPayload {
	if err := s.client.MarkRead(context.Background(), chatID); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// SearchMessages 搜索消息：chatID 为 0 时在全部会话里搜，否则只搜该会话。
//
// kind 取值 all / media / photo / document；photo 与 document 交给服务端过滤器，
// 结果与官方客户端一致，media 由本地按页扫描后筛。
//
// offsetRate / offsetPeerID / offsetPeerKind / offsetID 是「全部会话」搜索的翻页游标，
// 首页全传零值；会话内搜索只用 offsetID。
//
// rounds 限制本次最多向服务端要几批（0 = 默认上限）。给个小值就能「先出第一页」：
// 少扫几批先把已经攒到的命中返回（hasMore 仍为 true），剩下的翻页补。
func (s *ChatService) SearchMessages(chatID int64, query string, kind string, limit int,
	offsetID int, offsetRate int, offsetPeerID int64, offsetPeerKind string, noAlbum bool,
	rounds int) (telegram.SearchPage, *ErrorPayload) {
	page, err := s.client.SearchMessages(context.Background(), telegram.SearchQuery{
		ChatID:         chatID,
		Query:          query,
		Kind:           kind,
		Limit:          limit,
		OffsetID:       offsetID,
		OffsetRate:     offsetRate,
		OffsetPeerID:   offsetPeerID,
		OffsetPeerKind: offsetPeerKind,
		NoAlbum:        noAlbum,
		Rounds:         rounds,
	})
	if err != nil {
		return telegram.SearchPage{}, ptr(Failure(err))
	}
	return page, nil
}

// Avatar 返回会话头像的 data URI（频道 / 群组 / 用户都支持）。
func (s *ChatService) Avatar(chatID int64) (string, *ErrorPayload) {
	data, err := s.client.ChatAvatar(context.Background(), chatID)
	if err != nil {
		return "", ptr(Failure(err))
	}
	return data, nil
}

// Thumb 返回一条消息媒体缩略图的 data URI，供列表里显示预览小图。
func (s *ChatService) Thumb(chatID int64, messageID int) (string, *ErrorPayload) {
	data, err := s.client.MediaThumb(context.Background(), chatID, messageID)
	if err != nil {
		return "", ptr(Failure(err))
	}
	return data, nil
}

// ListMessages 分页返回会话内的消息历史。
// anchorID 不为 0 时以该消息为起点向前翻页（搜索结果跳转）。
func (s *ChatService) ListMessages(chatID int64, offsetID int, limit int, kind string,
	anchorID int) (telegram.MessagePage, *ErrorPayload) {
	page, err := s.client.ListMessages(context.Background(), telegram.MessageQuery{
		ChatID:   chatID,
		OffsetID: offsetID,
		Limit:    limit,
		Kind:     kind,
		AnchorID: anchorID,
	})
	if err != nil {
		return telegram.MessagePage{}, ptr(Failure(err))
	}
	return page, nil
}
