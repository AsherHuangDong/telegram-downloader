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

// ListMessages 分页返回会话内的消息历史。
func (s *ChatService) ListMessages(chatID int64, offsetID int, limit int, onlyMedia bool) (telegram.MessagePage, *ErrorPayload) {
	page, err := s.client.ListMessages(context.Background(), telegram.MessageQuery{
		ChatID:    chatID,
		OffsetID:  offsetID,
		Limit:     limit,
		OnlyMedia: onlyMedia,
	})
	if err != nil {
		return telegram.MessagePage{}, ptr(Failure(err))
	}
	return page, nil
}
