package service

import (
	"context"

	"github.com/pczx/telegram-downloader/internal/store"
)

// historyAdapter 把 store.History 适配成 download.HistoryWriter 接口。
//
// 这样 download 包不需要知道 SQLite 的存在，保持领域层与存储层解耦。
// 同时实现 download.ExistingLookup：秒传要靠历史里的 doc_id 找到本地已有的同一份文件。
type historyAdapter struct {
	history *store.History
}

// Append 写入一条下载历史。
func (h *historyAdapter) Append(ctx context.Context, taskID string, chatID int64, chatName string,
	messageID int, docID int64, fileName, savedAs, path string, size int64, status, errMsg string) error {
	_, err := h.history.Append(ctx, store.HistoryRecord{
		ChatID:    chatID,
		ChatName:  chatName,
		MessageID: messageID,
		DocID:     docID,
		FileName:  fileName,
		SavedAs:   savedAs,
		Path:      path,
		Size:      size,
		Status:    status,
		Error:     errMsg,
	})
	return err
}

// PathsByDoc 返回同一文档 ID + 同大小、已成功下载过的本地路径（秒传查找用）。
func (h *historyAdapter) PathsByDoc(ctx context.Context, docID int64, size int64, limit int) ([]string, error) {
	return h.history.PathsByDoc(ctx, docID, size, limit)
}

// NewHistoryWriter 创建历史写入适配器。
func NewHistoryWriter(history *store.History) *historyAdapter {
	return &historyAdapter{history: history}
}
