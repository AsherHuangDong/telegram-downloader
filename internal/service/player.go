package service

import (
	"context"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/iyear/tdl/core/dcpool"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/serve"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// PlayerService 给应用内的图片放大 / 视频播放 / 消息里的原图预览提供地址。
//
// 做法：整个进程共用一个本地 HTTP 服务（端口由系统分配一次），地址按
// 「会话 + 消息 + 文件名」拼出来，前端直接把它交给 <img>/<video>。好处是：
//   - 视频走 Range 边下边播，不用先落盘，进度条可以拖；
//   - 图片拿的是原图，不是 Telegram 的压缩缩略图，放大后依然清晰；
//   - 服务只需要起一次，列表里几十张图同时预览也不会反复抢端口；
//   - 不把几 MB 的字节 base64 塞进 JS 状态里。
type PlayerService struct {
	client *telegram.Client
	server *serve.Server
	mu     sync.Mutex
}

// NewPlayerService 创建预览/播放服务。
func NewPlayerService(client *telegram.Client) *PlayerService {
	p := &PlayerService{client: client}
	p.server = serve.New(mediaResolver{client: client}, func() dcpool.Pool {
		return client.Pool(context.Background())
	})
	p.server.SetThumbs(func(ctx context.Context, chatID int64, messageID, maxW int) ([]byte, error) {
		return client.MediaThumbBytes(ctx, chatID, messageID, maxW)
	})
	return p
}

// Variant 是一个可切换的清晰度版本。
type Variant struct {
	// Label 展示用标签，如 720p。
	Label string `json:"label"`
	// URL 该清晰度的播放地址。
	URL string `json:"url"`
	// Size 字节数。
	Size int64 `json:"size"`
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
	// Variants 视频的其它清晰度（没有多版本时为空）。
	Variants []Variant `json:"variants,omitempty"`
}

// ensure 确保本地服务在跑，返回根地址（形如 http://127.0.0.1:51234）。
func (p *PlayerService) ensure() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	status, err := p.server.StartIdle(0)
	if err != nil {
		return "", err
	}
	if status.BaseURL == "" {
		return "", apperr.New(apperr.CodeUnknown, "本地预览服务没有给出地址")
	}
	return status.BaseURL, nil
}

// URL 返回一条媒体的原图/原视频地址（列表预览用，不解析媒体本身）。
//
// 名字只影响 Content-Type（按扩展名给）与 <img> 的 alt，因此传界面上的
// 文件名即可；真正解析媒体发生在浏览器发请求时。
func (p *PlayerService) URL(chatID int64, messageID int, name string) (string, *ErrorPayload) {
	base, err := p.ensure()
	if err != nil {
		return "", ptr(Failure(err))
	}
	if strings.TrimSpace(name) == "" {
		name = "file_" + itoa(messageID) + ".bin"
	}
	return serve.URLFor(base, chatID, messageID, name) + "?inline=1", nil
}

// Thumb 返回一条消息的预览图地址（列表滚动用，只取服务器生成的尺寸）。
func (p *PlayerService) Thumb(chatID int64, messageID int, maxW int) (string, *ErrorPayload) {
	base, err := p.ensure()
	if err != nil {
		return "", ptr(Failure(err))
	}
	if maxW <= 0 {
		maxW = 640
	}
	return serve.ThumbURL(base, chatID, messageID, maxW), nil
}

// Open 为一条消息解析媒体并返回可播放地址（预览窗口用，需要精确的名字与大小）。
func (p *PlayerService) Open(chatID int64, messageID int) (ViewInfo, *ErrorPayload) {
	ctx := context.Background()
	media, err := p.client.ResolveMedia(ctx, chatID, messageID)
	if err != nil {
		return ViewInfo{}, ptr(Failure(err))
	}
	if media == nil {
		return ViewInfo{}, ptr(Failuref(apperr.CodeNotFound, "这条消息没有可预览的媒体"))
	}

	base, uerr := p.ensure()
	if uerr != nil {
		return ViewInfo{}, ptr(Failure(uerr))
	}

	name := strings.TrimSpace(media.Name)
	if name == "" {
		name = "file_" + itoa(messageID)
	}

	kind := mediaKind(name)
	info := ViewInfo{
		URL:  serve.URLFor(base, chatID, messageID, name) + "?inline=1",
		Name: name,
		Size: media.Size,
		Kind: kind,
	}
	if kind == "video" {
		if alts, aerr := p.client.AltDocs(ctx, chatID, messageID); aerr == nil {
			for _, alt := range alts {
				info.Variants = append(info.Variants, Variant{
					Label: alt.Label,
					URL: serve.URLFor(base, chatID, messageID, name) +
						"?inline=1&alt=" + strconv.FormatInt(alt.ID, 10),
					Size: alt.Size,
				})
			}
		}
	}
	return info, nil
}

// Stop 关闭本地预览服务（退出应用时调用，释放端口）。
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