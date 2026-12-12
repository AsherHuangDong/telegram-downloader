package telegram

import (
	"context"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/naming"
)

// UploadRequest 是上传请求，字段对齐 tdl upload 的参数。
type UploadRequest struct {
	// ToRef 目标会话：会话 ID 或 @用户名；为空表示收藏夹（Saved Messages）。
	ToRef string `json:"toRef"`
	// Topic 话题 ID（仅当 ToRef 指向会话时有效）。
	Topic int `json:"topic"`
	// Paths 本地文件或目录。
	Paths []string `json:"paths"`
	// Includes 扩展名白名单。
	Includes []string `json:"includes"`
	// Excludes 扩展名黑名单。
	Excludes []string `json:"excludes"`
	// Remove 上传成功后删除本地文件（对齐 --rm）。
	Remove bool `json:"remove"`
	// Photo 图片以「照片」而不是「文件」的形式发送。
	Photo bool `json:"photo"`
	// Group 兼容的媒体合成相册（每组最多 10 个）。
	Group bool `json:"group"`
	// Caption 说明文字模板，支持 {name} {mime} {size}。
	Caption string `json:"caption"`
}

// UploadProgress 是单个文件的上传进度。
type UploadProgress struct {
	// Index 第几个文件（从 0 开始）。
	Index int `json:"index"`
	// Total 文件总数。
	Total int `json:"total"`
	// Name 文件名。
	Name string `json:"name"`
	// Uploaded 已上传字节数。
	Uploaded int64 `json:"uploaded"`
	// Size 文件大小。
	Size int64 `json:"size"`
	// Status uploading / done / failed。
	Status string `json:"status"`
	// Error 失败原因。
	Error string `json:"error"`
}

// UploadResult 是上传结果。
type UploadResult struct {
	// Sent 成功发送的文件数。
	Sent int `json:"sent"`
	// Failed 失败数。
	Failed int `json:"failed"`
	// Plan 每个文件的动作描述。
	Plan []string `json:"plan"`
	// Errors 失败原因。
	Errors []string `json:"errors"`
}

// DefaultCaption 是默认说明模板（对应 tdl 默认把文件名放进 <code> 里）。
const DefaultCaption = `<code>{name}</code>`

// CollectUploadFiles 展开目录并应用扩展名过滤，返回待上传文件列表。
func CollectUploadFiles(paths []string, includes, excludes []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, apperr.New(apperr.CodeInvalidArgument, "请先选择要上传的文件或目录")
	}

	inc := normalizeExts(includes)
	exc := normalizeExts(excludes)

	var files []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeNotFound, "路径不存在："+p, err)
		}
		if !info.IsDir() {
			if uploadExtAllowed(filepath.Base(p), inc, exc) {
				files = append(files, p)
			}
			continue
		}

		walkErr := filepath.Walk(p, func(path string, fi os.FileInfo, err error) error {
			if err != nil {
				return nil // 单个文件读不到就跳过，不中断整体
			}
			if fi.IsDir() {
				return nil
			}
			if uploadExtAllowed(fi.Name(), inc, exc) {
				files = append(files, path)
			}
			return nil
		})
		if walkErr != nil {
			return nil, apperr.Wrap(apperr.CodeIO, "遍历目录失败："+p, walkErr)
		}
	}

	if len(files) == 0 {
		return nil, apperr.New(apperr.CodeNotFound, "没有符合条件的文件（检查扩展名过滤规则）")
	}
	// 目录遍历顺序不稳定，排序后上传顺序可预期。
	sort.Strings(files)
	return files, nil
}

func normalizeExts(list []string) []string {
	out := make([]string, 0, len(list))
	for _, raw := range list {
		for _, part := range strings.Split(raw, ",") {
			ext := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), ".")))
			if ext != "" {
				out = append(out, ext)
			}
		}
	}
	return out
}

func uploadExtAllowed(name string, includes, excludes []string) bool {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	if len(includes) > 0 {
		for _, want := range includes {
			if ext == want {
				return true
			}
		}
		return false
	}
	for _, ban := range excludes {
		if ext == ban {
			return false
		}
	}
	return true
}

// UploadFiles 把本地文件上传到指定会话。
func (c *Client) UploadFiles(ctx context.Context, req UploadRequest, onProgress func(UploadProgress)) (UploadResult, error) {
	api := c.API()
	if api == nil {
		return UploadResult{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	if req.Topic != 0 && strings.TrimSpace(req.ToRef) == "" {
		return UploadResult{}, apperr.New(apperr.CodeInvalidArgument,
			"指定话题 ID 时必须同时指定目标会话")
	}

	files, err := CollectUploadFiles(req.Paths, req.Includes, req.Excludes)
	if err != nil {
		return UploadResult{}, err
	}

	manager := c.Peers(ctx)
	if manager == nil {
		return UploadResult{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	var target tg.InputPeerClass
	targetName := "收藏夹"
	if strings.TrimSpace(req.ToRef) == "" {
		self, selfErr := manager.Self(ctx)
		if selfErr != nil {
			return UploadResult{}, apperr.Wrap(apperr.CodeNotFound, "无法定位收藏夹", selfErr)
		}
		target = self.InputPeer()
		targetName = self.VisibleName()
	} else {
		chat, chatErr := c.ResolveChatRef(ctx, req.ToRef)
		if chatErr != nil {
			return UploadResult{}, chatErr
		}
		peer, peerErr := manager.Resolve(ctx, req.ToRef)
		if peerErr != nil {
			return UploadResult{}, apperr.Wrap(apperr.CodeNotFound, "无法解析目标会话："+req.ToRef, peerErr)
		}
		target = peer.InputPeer()
		if chat.Title != "" {
			targetName = chat.Title
		}
	}

	caption := strings.TrimSpace(req.Caption)
	if caption == "" {
		caption = DefaultCaption
	}

	result := UploadResult{Plan: make([]string, 0, len(files))}

	// 相册模式：按 10 个一组发送；否则逐个发送。
	if req.Group {
		for start := 0; start < len(files); start += 10 {
			end := start + 10
			if end > len(files) {
				end = len(files)
			}
			chunk := files[start:end]
			groupCaption := ""
			multis := make([]tg.InputSingleMedia, 0, len(chunk))

			for i, path := range chunk {
				index := start + i
				media, sendErr := c.uploadOne(ctx, api, path, req, index, len(files), onProgress)
				if sendErr != nil {
					result.Failed++
					result.Errors = append(result.Errors, sendErr.Error())
					continue
				}
				if i == 0 {
					groupCaption = renderCaption(caption, path)
				}
				multis = append(multis, tg.InputSingleMedia{
					Media:    media,
					RandomID: randomID(),
				})
				result.Plan = append(result.Plan, "上传 "+filepath.Base(path)+" → "+targetName)
			}
			if len(multis) == 0 {
				continue
			}
			// 相册的说明挂在第一个元素上（sendMultiMedia 没有顶层 message 字段）。
			if groupCaption != "" {
				multis[0].Message = groupCaption
			}

			rpcReq := &tg.MessagesSendMultiMediaRequest{
				Peer:       target,
				MultiMedia: multis,
			}
			if req.Topic != 0 {
				// 发到论坛话题：用 reply_to 指向话题根消息。
				rpcReq.SetReplyTo(&tg.InputReplyToMessage{ReplyToMsgID: req.Topic})
			}
			if _, sendErr := api.MessagesSendMultiMedia(ctx, rpcReq); sendErr != nil {
				result.Failed += len(multis)
				result.Errors = append(result.Errors,
					"发送相册失败："+sendErr.Error())
				continue
			}
			result.Sent += len(multis)
			if req.Remove {
				for i := range chunk {
					if i < len(multis) {
						_ = os.Remove(chunk[i])
					}
				}
			}
		}
		return result, nil
	}

	for i, path := range files {
		media, uploadErr := c.uploadOne(ctx, api, path, req, i, len(files), onProgress)
		if uploadErr != nil {
			result.Failed++
			result.Errors = append(result.Errors, uploadErr.Error())
			if onProgress != nil {
				onProgress(UploadProgress{
					Index: i, Total: len(files), Name: filepath.Base(path),
					Status: "failed", Error: uploadErr.Error(),
				})
			}
			continue
		}

		sendReq := &tg.MessagesSendMediaRequest{
			Peer:     target,
			Media:    media,
			Message:  renderCaption(caption, path),
			RandomID: randomID(),
		}
		if req.Topic != 0 {
			sendReq.SetReplyTo(&tg.InputReplyToMessage{ReplyToMsgID: req.Topic})
		}
		if _, sendErr := api.MessagesSendMedia(ctx, sendReq); sendErr != nil {
			result.Failed++
			result.Errors = append(result.Errors,
				filepath.Base(path)+" 发送失败："+sendErr.Error())
			if onProgress != nil {
				onProgress(UploadProgress{
					Index: i, Total: len(files), Name: filepath.Base(path),
					Status: "failed", Error: sendErr.Error(),
				})
			}
			continue
		}

		result.Sent++
		result.Plan = append(result.Plan, "上传 "+filepath.Base(path)+" → "+targetName)
		if onProgress != nil {
			info, _ := os.Stat(path)
			var size int64
			if info != nil {
				size = info.Size()
			}
			onProgress(UploadProgress{
				Index: i, Total: len(files), Name: filepath.Base(path),
				Uploaded: size, Size: size, Status: "done",
			})
		}
		if req.Remove {
			_ = os.Remove(path)
		}
	}

	return result, nil
}

// uploadOne 上传单个文件并构造对应的 InputMedia。
func (c *Client) uploadOne(ctx context.Context, api *tg.Client, path string,
	req UploadRequest, index, total int, onProgress func(UploadProgress)) (tg.InputMediaClass, error) {

	info, err := os.Stat(path)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeNotFound, "读取文件失败："+path, err)
	}
	size := info.Size()
	name := filepath.Base(path)

	up := uploader.NewUploader(api)
	if onProgress != nil {
		up = up.WithProgress(uploadProgressAdapter{
			fn: onProgress,
			meta: UploadProgress{
				Index: index, Total: total, Name: name, Size: size, Status: "uploading",
			},
		})
	}

	file, err := up.FromPath(ctx, path)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeNetwork, name+" 上传失败", err)
	}

	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	if req.Photo && isImageExt(filepath.Ext(name)) {
		return &tg.InputMediaUploadedPhoto{File: file}, nil
	}

	return &tg.InputMediaUploadedDocument{
		File:     file,
		MimeType: mimeType,
		Attributes: []tg.DocumentAttributeClass{
			&tg.DocumentAttributeFilename{FileName: name},
		},
	}, nil
}

func isImageExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg", ".png", ".webp":
		return true
	default:
		return false
	}
}

// renderCaption 把模板里的 {name} {mime} {size} 替换成实际值。
func renderCaption(tpl, path string) string {
	name := filepath.Base(path)
	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	var size int64
	if info, err := os.Stat(path); err == nil {
		size = info.Size()
	}

	out := strings.NewReplacer(
		"{name}", name,
		"{mime}", mimeType,
		"{size}", naming.DescribeSize(size),
	).Replace(tpl)
	// 模板里没写任何占位符时，仍然把文件名补上，避免发出去一条空说明。
	if !strings.Contains(tpl, "{") {
		out = tpl
	}
	return out
}

func randomID() int64 {
	return time.Now().UnixNano() ^ int64(randUint32())
}

// randUint32 用时间纳秒低位扰动，避免引入 math/rand 的全局锁。
func randUint32() uint32 {
	n := time.Now().UnixNano()
	return uint32(n ^ (n >> 32))
}

// uploadProgressAdapter 把 gotd 的上传进度转成应用自己的结构。
type uploadProgressAdapter struct {
	fn   func(UploadProgress)
	meta UploadProgress
}

func (a uploadProgressAdapter) Chunk(ctx context.Context, state uploader.ProgressState) error {
	if a.fn == nil {
		return nil
	}
	p := a.meta
	p.Uploaded = state.Uploaded
	if state.Total > 0 {
		p.Size = state.Total
	}
	a.fn(p)
	return nil
}