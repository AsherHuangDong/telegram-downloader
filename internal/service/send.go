package service

import (
	"context"
	"strconv"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// SendEvent 是发送/上传进度事件名。
const SendEvent = "send:progress"

func init() {
	application.RegisterEvent[telegram.UploadProgress](SendEvent)
}

// SendService 提供转发与上传能力，对应 tdl forward 与 tdl upload。
type SendService struct {
	client *telegram.Client
	// Notify 是上传进度回调，由 main 在应用创建后注入。
	// 这里用导出字段而不是 Setter 方法：Wails 绑定不支持函数类型的方法参数。
	Notify func(telegram.UploadProgress)
}

// NewSendService 创建发送服务。
func NewSendService(client *telegram.Client) *SendService {
	return &SendService{client: client}
}

// progress 把进度转发给已注册的回调。
func (s *SendService) progress(p telegram.UploadProgress) {
	if s.Notify != nil {
		s.Notify(p)
	}
}

// TargetPreview 是转发来源的解析结果。
type TargetPreview struct {
	// Refs 解析出的消息定位。
	Refs []telegram.MsgRef `json:"refs"`
	// Items 每条消息的可读信息。
	Items []telegram.LinkItem `json:"items"`
	// Missing 解析失败的输入。
	Missing []string `json:"missing"`
}

// ParseTargets 解析「消息链接 / chatID:messageID」文本，得到待转发的消息。
//
// 支持三种写法，混在一起也行：
//
//	https://t.me/name/123
//	-1001234567890:456
//	-1001234567890/456
func (s *SendService) ParseTargets(raw string) (TargetPreview, *ErrorPayload) {
	preview := TargetPreview{
		Refs:  make([]telegram.MsgRef, 0, 8),
		Items: make([]telegram.LinkItem, 0, 8),
	}

	ctx := context.Background()
	for _, link := range SplitLinks(raw) {
		item, err := s.client.PreviewLink(ctx, link)
		if err != nil {
			preview.Missing = append(preview.Missing, link+"："+apperr.MessageOf(err))
			continue
		}
		preview.Items = append(preview.Items, item)
		preview.Refs = append(preview.Refs, telegram.MsgRef{
			ChatID: item.ChatID, MessageID: item.MessageID,
		})
	}

	// 再扫一遍手工写的 chatID:messageID。
	for _, line := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ',' || r == '，' || r == ' '
	}) {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(strings.ToLower(line), "t.me/") {
			continue
		}
		sep := ":"
		if !strings.Contains(line, sep) {
			sep = "/"
		}
		parts := strings.Split(line, sep)
		if len(parts) != 2 {
			continue
		}
		chatID, err1 := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
		msgID, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil || msgID <= 0 {
			continue
		}
		preview.Refs = append(preview.Refs, telegram.MsgRef{ChatID: chatID, MessageID: msgID})
	}

	if len(preview.Refs) == 0 {
		msg := "没有解析到要转发的消息，请粘贴消息链接或 chatID:messageID"
		if len(preview.Missing) > 0 {
			msg = preview.Missing[0]
		}
		return preview, ptr(Failuref(apperr.CodeNotFound, msg))
	}
	return preview, nil
}

// Forward 执行转发/复制。
func (s *SendService) Forward(req telegram.ForwardRequest) (telegram.ForwardResult, *ErrorPayload) {
	result, err := s.client.ForwardMessages(context.Background(), req)
	if err != nil {
		return telegram.ForwardResult{}, ptr(Failure(err))
	}
	return result, nil
}

// Upload 上传本地文件到会话（ToRef 为空表示收藏夹）。
func (s *SendService) Upload(req telegram.UploadRequest) (telegram.UploadResult, *ErrorPayload) {
	result, err := s.client.UploadFiles(context.Background(), req, s.progress)
	if err != nil {
		return telegram.UploadResult{}, ptr(Failure(err))
	}
	return result, nil
}

// CollectFiles 只展开待上传文件列表，让用户在真正上传前看清范围。
func (s *SendService) CollectFiles(paths []string, includes []string, excludes []string) ([]string, *ErrorPayload) {
	files, err := telegram.CollectUploadFiles(paths, includes, excludes)
	if err != nil {
		return nil, ptr(Failure(err))
	}
	return files, nil
}

// ResolveTarget 校验目标会话是否可用，并返回会话信息。
func (s *SendService) ResolveTarget(ref string) (telegram.Chat, *ErrorPayload) {
	chat, err := s.client.ResolveChatRef(context.Background(), ref)
	if err != nil {
		return telegram.Chat{}, ptr(Failure(err))
	}
	return chat, nil
}

// SendText 在会话里发一条文本消息（对应界面里的输入框）。
func (s *SendService) SendText(req telegram.SendTextRequest) (telegram.SendTextResult, *ErrorPayload) {
	result, err := s.client.SendText(context.Background(), req)
	if err != nil {
		return telegram.SendTextResult{}, ptr(Failure(err))
	}
	return result, nil
}

// DeleteMessages 删除会话里的消息，返回实际提交的条数。
func (s *SendService) DeleteMessages(req telegram.DeleteRequest) (int, *ErrorPayload) {
	count, err := s.client.DeleteMessages(context.Background(), req)
	if err != nil {
		return 0, ptr(Failure(err))
	}
	return count, nil
}