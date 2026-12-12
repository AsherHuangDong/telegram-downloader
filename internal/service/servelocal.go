package service

import (
	"context"
	"strings"

	"github.com/iyear/tdl/core/dcpool"
	"github.com/iyear/tdl/core/tmedia"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/serve"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// ServeService 把媒体暴露成本地 HTTP 服务，对应 tdl 的 --serve。
type ServeService struct {
	client *telegram.Client
	server *serve.Server
}

// NewServeService 创建本地 HTTP 服务。
func NewServeService(client *telegram.Client) *ServeService {
	s := &ServeService{client: client}
	s.server = serve.New(mediaResolver{client: client}, func() dcpool.Pool {
		return client.Pool(context.Background())
	})
	return s
}

// mediaResolver 把 telegram.Client 适配成 serve.Resolver。
type mediaResolver struct {
	client *telegram.Client
}

// 编译期断言：清晰度切换依赖这个接口，缺方法就会退化成永远返回原文件。
var _ serve.AltResolver = mediaResolver{}

func (r mediaResolver) ResolveMedia(ctx context.Context, chatID int64, messageID int) (*tmedia.Media, error) {
	return r.client.ResolveMedia(ctx, chatID, messageID)
}

// ResolveAltMedia 让 mediaResolver 同时满足 serve.AltResolver。
// 少了这个方法，播放器传 ?alt= 时类型断言会失败、静默回落到原文件，
// 表现就是「切换清晰度画质没变化」。
func (r mediaResolver) ResolveAltMedia(ctx context.Context, chatID int64, messageID int, docID int64) (*tmedia.Media, error) {
	return r.client.ResolveAltMedia(ctx, chatID, messageID, docID)
}

// ServeRequest 是启动服务的参数：既可以直接给链接，也可以给会话 + 消息 ID。
type ServeRequest struct {
	// Port 监听端口，0 表示用 8080。
	Port int `json:"port"`
	// ChatID 会话 ID（配合 MessageIDs 使用）。
	ChatID int64 `json:"chatId"`
	// MessageIDs 消息 ID 列表。
	MessageIDs []int `json:"messageIds"`
	// Raw 直接粘贴的消息链接（与 ChatID 二选一）。
	Raw string `json:"raw"`
}

// Start 启动本地 HTTP 服务。
func (s *ServeService) Start(req ServeRequest) (serve.Status, *ErrorPayload) {
	port := req.Port
	if port == 0 {
		port = 8080
	}

	ctx := context.Background()
	type target struct {
		chatID int64
		msgID  int
	}
	targets := make([]target, 0, len(req.MessageIDs))

	for _, link := range SplitLinks(req.Raw) {
		item, err := s.client.PreviewLink(ctx, link)
		if err != nil {
			continue
		}
		targets = append(targets, target{chatID: item.ChatID, msgID: item.MessageID})
	}
	if req.ChatID != 0 {
		for _, id := range req.MessageIDs {
			if id > 0 {
				targets = append(targets, target{chatID: req.ChatID, msgID: id})
			}
		}
	}

	if len(targets) == 0 {
		return serve.Status{}, ptr(Failuref(apperr.CodeInvalidArgument,
			"请粘贴消息链接，或指定会话与消息 ID"))
	}

	entries := make([]serve.Entry, 0, len(targets))
	for _, t := range targets {
		media, err := s.client.ResolveMedia(ctx, t.chatID, t.msgID)
		if err != nil || media == nil {
			continue
		}
		name := strings.TrimSpace(media.Name)
		if name == "" {
			name = "file_" + itoa(t.msgID)
		}
		entries = append(entries, serve.Entry{
			ChatID: t.chatID, MessageID: t.msgID, Name: name, Size: media.Size,
		})
	}
	if len(entries) == 0 {
		return serve.Status{}, ptr(Failuref(apperr.CodeNotFound, "这些消息里没有可暴露的媒体"))
	}

	serve.SortEntries(entries)
	status, err := s.server.Start(port, entries)
	if err != nil {
		return serve.Status{}, ptr(Failure(err))
	}
	return status, nil
}

// Stop 停止本地 HTTP 服务。
func (s *ServeService) Stop() serve.Status {
	_ = s.server.Stop()
	return s.server.Status()
}

// Status 返回服务状态。
func (s *ServeService) Status() serve.Status {
	return s.server.Status()
}

// itoa 是小整数转字符串的局部工具，避免为一次转换引入 fmt。
func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}