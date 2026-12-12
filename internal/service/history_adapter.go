package service

import (
	"context"

	"github.com/pczx/telegram-downloader/internal/store"
)

// historyAdapter 把 store.History 适配成 download.HistoryWriter 接口。
//
// 这样 download 包不需要知道 SQLite 的存在，保持领域层与存储层解耦。
type historyAdapter struct {
	history *store.History
}

// Append 写入一条下载历史。
func (h *historyAdapter) Append(ctx context.Context, taskID string, chatID int64, chatName string,
	messageID int, fileName, savedAs, path string, size int64, status, errMsg string) error {
	_, err := h.history.Append(ctx, store.HistoryRecord{
		ChatID:    chatID,
		ChatName:  chatName,
		MessageID: messageID,
		FileName:  fileName,
		SavedAs:   savedAs,
		Path:      path,
		Size:      size,
		Status:    status,
		Error:     errMsg,
	})
	return err
}

// NewHistoryWriter 创建历史写入适配器。
func NewHistoryWriter(history *store.History) interface {
	Append(ctx context.Context, taskID string, chatID int64, chatName string,
		messageID int, fileName, savedAs, path string, size int64, status, errMsg string) error
} {
	return &historyAdapter{history: history}
}
