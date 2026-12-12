package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// ExportService 提供消息导出能力，对应 tdl chat export。
type ExportService struct {
	client *telegram.Client
}

// NewExportService 创建导出服务。
func NewExportService(client *telegram.Client) *ExportService {
	return &ExportService{client: client}
}

// FilterFields 返回导出过滤表达式支持的字段（tdl 的 `-f -` 等价能力）。
func (s *ExportService) FilterFields() []string {
	return telegram.FilterFields()
}

// MessageExportRequest 是导出请求。
type MessageExportRequest struct {
	// ChatID 会话 ID；0 表示收藏夹。
	ChatID int64 `json:"chatId"`
	// ChatRef 会话用户名（当 ChatID 为 0 但想导出某个公开会话时使用）。
	ChatRef string `json:"chatRef"`
	// Type 区间类型：time / id / last。
	Type string `json:"type"`
	// Input 区间参数。
	Input []int `json:"input"`
	// Thread 话题 ID / 频道帖 ID。
	Thread int `json:"thread"`
	// Filter 过滤表达式。
	Filter string `json:"filter"`
	// WithContent 是否导出文本与时间。
	WithContent bool `json:"withContent"`
	// Raw 是否导出原始 MTProto 结构。
	Raw bool `json:"raw"`
	// All 是否包含非媒体消息。
	All bool `json:"all"`
	// OutputDir 导出目录，为空时落到系统下载目录。
	OutputDir string `json:"outputDir"`
}

// Export 导出消息为 JSON，返回文件路径与条数。
func (s *ExportService) Export(req MessageExportRequest) (telegram.ExportResult, *ErrorPayload) {
	ctx := context.Background()

	chatID := req.ChatID
	if chatID == 0 && strings.TrimSpace(req.ChatRef) != "" {
		chat, err := s.client.ResolveChatRef(ctx, req.ChatRef)
		if err != nil {
			return telegram.ExportResult{}, ptr(Failure(err))
		}
		chatID = chat.ID
	}

	output := strings.TrimSpace(req.OutputDir)
	if output == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			home = os.TempDir()
		}
		output = filepath.Join(home, "Downloads")
	}
	// 传进来的是目录时自动补文件名，传的是 .json 文件时原样使用。
	if !strings.HasSuffix(strings.ToLower(output), ".json") {
		output = filepath.Join(output, "tdl-export-"+time.Now().Format("20060102-150405")+".json")
	}

	result, err := s.client.ExportMessages(ctx, telegram.ExportOptions{
		Type:        req.Type,
		ChatID:      chatID,
		Thread:      req.Thread,
		Input:       req.Input,
		Filter:      req.Filter,
		Output:      output,
		WithContent: req.WithContent,
		Raw:         req.Raw,
		All:         req.All,
	})
	if err != nil {
		return telegram.ExportResult{}, ptr(Failure(err))
	}
	return result, nil
}

// ChooseJSONFiles 弹出多选文件对话框，供「从 JSON 下载」使用。
func (s *DialogService) ChooseJSONFiles(title string) ([]string, *ErrorPayload) {
	if s.app == nil {
		return nil, ptr(Failuref(apperr.CodeUnknown, "应用尚未就绪"))
	}
	if strings.TrimSpace(title) == "" {
		title = "选择 Telegram 导出的 JSON 文件"
	}
	paths, err := s.app.Dialog.OpenFile().
		CanChooseDirectories(false).
		CanChooseFiles(true).
		AddFilter("Telegram 导出文件", "*.json").
		SetTitle(title).
		PromptForMultipleSelection()
	if err != nil {
		return nil, nil
	}
	return paths, nil
}

// ChooseFiles 弹出多选文件对话框，供上传使用。
func (s *DialogService) ChooseFiles(title string) ([]string, *ErrorPayload) {
	if s.app == nil {
		return nil, ptr(Failuref(apperr.CodeUnknown, "应用尚未就绪"))
	}
	if strings.TrimSpace(title) == "" {
		title = "选择要上传的文件"
	}
	paths, err := s.app.Dialog.OpenFile().
		CanChooseDirectories(false).
		CanChooseFiles(true).
		SetTitle(title).
		PromptForMultipleSelection()
	if err != nil {
		return nil, nil
	}
	return paths, nil
}