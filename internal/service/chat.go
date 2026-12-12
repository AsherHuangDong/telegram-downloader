package service

import (
	"context"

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

// ListChats 分页返回会话列表。
func (s *ChatService) ListChats(offset int, limit int, search string) ([]telegram.Chat, *ErrorPayload) {
	chats, err := s.client.ListChats(context.Background(), telegram.ChatQuery{
		Offset: offset,
		Limit:  limit,
		Search: search,
	})
	if err != nil {
		return nil, ptr(Failure(err))
	}
	return chats, nil
}

// SearchMessages 搜索消息：chatID 为 0 时在全部会话里搜，否则只搜该会话。
//
// offsetRate / offsetPeerID / offsetID 是「全部会话」搜索的翻页游标，
// 首页全传 0；会话内搜索只用 offsetID。
func (s *ChatService) SearchMessages(chatID int64, query string, onlyMedia bool, limit int,
	offsetID int, offsetRate int, offsetPeerID int64) (telegram.SearchPage, *ErrorPayload) {
	page, err := s.client.SearchMessages(context.Background(), telegram.SearchQuery{
		ChatID:       chatID,
		Query:        query,
		OnlyMedia:    onlyMedia,
		Limit:        limit,
		OffsetID:     offsetID,
		OffsetRate:   offsetRate,
		OffsetPeerID: offsetPeerID,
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
func (s *ChatService) ListMessages(chatID int64, offsetID int, limit int, onlyMedia bool,
	anchorID int) (telegram.MessagePage, *ErrorPayload) {
	page, err := s.client.ListMessages(context.Background(), telegram.MessageQuery{
		ChatID:    chatID,
		OffsetID:  offsetID,
		Limit:     limit,
		OnlyMedia: onlyMedia,
		AnchorID:  anchorID,
	})
	if err != nil {
		return telegram.MessagePage{}, ptr(Failure(err))
	}
	return page, nil
}
