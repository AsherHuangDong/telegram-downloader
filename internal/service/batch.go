package service

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/download"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// 批量下载的规模上限，避免一次塞进上万条把任务列表和磁盘拖垮。
const (
	// BatchLimitRecent100 只取最近 100 条媒体。
	BatchLimitRecent100 = 100
	// BatchLimitRecent500 只取最近 500 条媒体。
	BatchLimitRecent500 = 500
	// BatchLimitAll 取会话里全部媒体（服务端另有 5000 条硬上限）。
	BatchLimitAll = 0
)

// BatchService 提供整会话批量下载能力。
type BatchService struct {
	client  *telegram.Client
	manager *download.Manager
}

// NewBatchService 创建批量下载服务。
func NewBatchService(client *telegram.Client, manager *download.Manager) *BatchService {
	return &BatchService{client: client, manager: manager}
}

// BatchPreview 是批量下载前的规模预览。
type BatchPreview struct {
	// Count 命中的媒体条数。
	Count int `json:"count"`
	// Bytes 预估总字节数。
	Bytes int64 `json:"bytes"`
	// Truncated 是否因为 limit 被截断。
	Truncated bool `json:"truncated"`
}

// BatchResult 是批量入队的结果。
type BatchResult struct {
	// TaskID 新任务 ID。
	TaskID string `json:"taskId"`
	// Count 入队的文件数。
	Count int `json:"count"`
	// Bytes 入队文件的总字节数。
	Bytes int64 `json:"bytes"`
}

// PreviewChat 只统计不落盘：先让用户看清要下多少。
func (s *BatchService) PreviewChat(chatID int64, kind string, limit int) (BatchPreview, *ErrorPayload) {
	if chatID == 0 {
		return BatchPreview{}, ptr(Failuref(apperr.CodeInvalidArgument, "会话 ID 不能为空"))
	}
	mediaKind, ok := parseBatchKind(kind)
	if !ok {
		return BatchPreview{}, ptr(Failuref(apperr.CodeInvalidArgument, "不支持的类型："+kind))
	}

	msgs, err := s.client.ListAllMedia(context.Background(), chatID, mediaKind, limit)
	if err != nil && len(msgs) == 0 {
		return BatchPreview{}, ptr(Failure(err))
	}

	preview := BatchPreview{Count: len(msgs), Truncated: limit > 0 && len(msgs) >= limit}
	for _, m := range msgs {
		if m.Media != nil {
			preview.Bytes += m.Media.Size
		}
	}
	return preview, nil
}

// StartChat 把整个会话的媒体消息批量加入下载队列。
//
// kind 取 "photo" / "document"，空表示不过滤类型；
// limit 为 0 表示全部（服务端硬上限 5000 条）。
func (s *BatchService) StartChat(chatID int64, chatName string, dir string, kind string, limit int) (BatchResult, *ErrorPayload) {
	if chatID == 0 {
		return BatchResult{}, ptr(Failuref(apperr.CodeInvalidArgument, "会话 ID 不能为空"))
	}
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return BatchResult{}, ptr(Failuref(apperr.CodeInvalidArgument, "请先选择下载目录"))
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return BatchResult{}, ptr(Failuref(apperr.CodeNotFound, "下载目录不存在："+dir))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return BatchResult{}, ptr(Failuref(apperr.CodeIO, "创建目录失败："+err.Error()))
	}

	mediaKind, ok := parseBatchKind(kind)
	if !ok {
		return BatchResult{}, ptr(Failuref(apperr.CodeInvalidArgument, "不支持的类型："+kind))
	}

	ctx := context.Background()
	msgs, err := s.client.ListAllMedia(ctx, chatID, mediaKind, limit)
	if err != nil && len(msgs) == 0 {
		return BatchResult{}, ptr(Failure(err))
	}

	items := make([]download.ItemSpec, 0, len(msgs))
	var totalBytes int64
	for _, m := range msgs {
		if m.Media == nil {
			continue
		}
		name := strings.TrimSpace(m.Media.Name)
		if name == "" {
			// 图片等没有服务端文件名，用消息 ID 兜底命名。
			ext := m.Media.Ext
			if ext == "" {
				ext = "bin"
			}
			name = "file_" + strconv.Itoa(m.ID) + "." + ext
		}
		name = filepath.Base(name)
		items = append(items, download.ItemSpec{
			ChatID:       chatID,
			ChatName:     chatName,
			MessageID:    m.ID,
			OriginalName: name,
			Caption:      m.Text,
		})
		totalBytes += m.Media.Size
	}

	if len(items) == 0 {
		return BatchResult{}, ptr(Failuref(apperr.CodeNotFound, "该会话没有符合条件的媒体"))
	}

	taskID, startErr := s.manager.Start(ctx, dir, items)
	if startErr != nil {
		return BatchResult{}, ptr(Failure(startErr))
	}

	return BatchResult{TaskID: taskID, Count: len(items), Bytes: totalBytes}, nil
}

// parseBatchKind 把前端传入的类型字符串转换成媒体种类。
func parseBatchKind(kind string) (telegram.MediaKind, bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "all":
		return "", true
	case "photo", "image":
		return telegram.MediaPhoto, true
	case "document", "file", "video":
		return telegram.MediaDocument, true
	default:
		return "", false
	}
}
