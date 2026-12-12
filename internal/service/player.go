package service

import (
	"context"
	"path"
	"strings"

	"github.com/iyear/tdl/core/dcpool"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/serve"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// PlayerService 给应用内的图片放大 / 视频播放提供地址。
//
// 做法：起一个只暴露「当前这一条」的本地 HTTP 服务（端口由系统分配），
// 前端把返回的地址直接交给 <img> / <video>。好处是：
//   - 视频走 Range 边下边播，不用先落盘，进度条可以拖；
//   - 图片拿的是原图，不是缩略图，放大后依然清晰；
//   - 不把几 MB 的字节 base64 塞进 JS 状态里。
type PlayerService struct {
	client *telegram.Client
	server *serve.Server
}

// NewPlayerService 创建预览/播放服务。
func NewPlayerService(client *telegram.Client) *PlayerService {
	p := &PlayerService{client: client}
	p.server = serve.New(mediaResolver{client: client}, func() dcpool.Pool {
		return client.Pool(context.Background())
	})
	return p
}

// ViewInfo 是一次预览/播放的地址信息。
type ViewInfo struct {
	// URL 可直接给 <img src> / <video src> 的地址。
	URL string `json:"url"`
	// Name 文件名。
	Name string `json:"name"`
	// Size 字节数。
	Size int64 `json:"size"`
	// Kind photo / video / audio / other，前端据此决定用哪个标签渲染。
	Kind string `json:"kind"`
}

// Open 为一条消息的媒体启动（或重启）本地服务，返回可播放地址。
func (p *PlayerService) Open(chatID int64, messageID int) (ViewInfo, *ErrorPayload) {
	ctx := context.Background()
	media, err := p.client.ResolveMedia(ctx, chatID, messageID)
	if err != nil {
		return ViewInfo{}, ptr(Failure(err))
	}
	if media == nil {
		return ViewInfo{}, ptr(Failuref(apperr.CodeNotFound, "这条消息没有可预览的媒体"))
	}

	name := strings.TrimSpace(media.Name)
	if name == "" {
		name = "file_" + itoa(messageID)
	}

	status, serr := p.server.Start(0, []serve.Entry{{
		ChatID: chatID, MessageID: messageID, Name: name, Size: media.Size,
	}})
	if serr != nil {
		return ViewInfo{}, ptr(Failure(serr))
	}
	if len(status.URLs) == 0 {
		return ViewInfo{}, ptr(Failuref(apperr.CodeUnknown, "本地预览服务没有给出地址"))
	}

	return ViewInfo{
		URL:  status.URLs[0] + "?inline=1",
		Name: name,
		Size: media.Size,
		Kind: mediaKind(name),
	}, nil
}

// Stop 关闭本地预览服务（预览窗口关闭时调用，释放端口）。
func (p *PlayerService) Stop() {
	_ = p.server.Stop()
}

// mediaKind 按扩展名猜类型，前端据此选 <img> 还是 <video>。
func mediaKind(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif":
		return "photo"
	case ".mp4", ".m4v", ".webm", ".mov", ".mkv", ".avi", ".ts":
		return "video"
	case ".mp3", ".m4a", ".ogg", ".opus", ".flac", ".wav":
		return "audio"
	default:
		return "other"
	}
}