// Package serve 把消息媒体暴露成本地 HTTP 服务，对应 tdl 的 --serve。
//
// 用途：不想让本应用占着带宽下载时，可以把文件 URL 丢给 aria2 / IDM / 迅雷，
// 由外部下载器来拉。服务只做「按 Range 读 Telegram」这一件事：
// 支持 Range 请求（断点续传、多线程分段下载），不带落盘缓存。
package serve

import (
	"context"
	"encoding/json"
	"log"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/tg"

	"github.com/iyear/tdl/core/dcpool"
	"github.com/iyear/tdl/core/tmedia"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/download"
)

// Resolver 解析消息媒体，由 telegram 层注入。
type Resolver interface {
	ResolveMedia(ctx context.Context, chatID int64, messageID int) (*tmedia.Media, error)
}

// AltResolver 可选能力：解析一条消息的指定清晰度版本（视频的 alt_documents）。
type AltResolver interface {
	ResolveAltMedia(ctx context.Context, chatID int64, messageID int, docID int64) (*tmedia.Media, error)
}

// Entry 是一条对外暴露的媒体。
type Entry struct {
	// ChatID 会话 ID。
	ChatID int64 `json:"chatId"`
	// MessageID 消息 ID。
	MessageID int `json:"messageId"`
	// Name 文件名。
	Name string `json:"name"`
	// Size 字节数。
	Size int64 `json:"size"`
}

// Status 是服务状态。
type Status struct {
	// Running 是否在监听。
	Running bool `json:"running"`
	// Port 端口。
	Port int `json:"port"`
	// BaseURL 形如 http://127.0.0.1:8080。
	BaseURL string `json:"baseUrl"`
	// Count 暴露的媒体条数。
	Count int `json:"count"`
	// URLs 每条媒体的下载地址。
	URLs []string `json:"urls"`
}

// Server 是 HTTP 媒体服务。
type Server struct {
	mu       sync.Mutex
	srv      *http.Server
	listener net.Listener
	port     int
	baseURL  string
	entries  []Entry
	byKey    map[string]Entry
	resolver Resolver
	pool     func() dcpool.Pool
	thumbs   func(ctx context.Context, chatID int64, messageID, maxW int) ([]byte, error)

	thumbMu    sync.Mutex
	thumbCache map[string][]byte
}

// New 创建服务（尚未监听）。
func New(resolver Resolver, pool func() dcpool.Pool) *Server {
	return &Server{resolver: resolver, pool: pool, byKey: map[string]Entry{}}
}

// SetThumbs 注入缩略图取数函数（列表滚动出图用）。
func (s *Server) SetThumbs(fn func(ctx context.Context, chatID int64, messageID, maxW int) ([]byte, error)) {
	s.mu.Lock()
	s.thumbs = fn
	s.mu.Unlock()
}

// ThumbURL 拼一条缩略图地址（maxW 为期望宽度，服务端挑最接近的尺寸）。
func ThumbURL(baseURL string, chatID int64, messageID, maxW int) string {
	return fmt.Sprintf("%s/thumb/%d/%d?w=%d", baseURL, chatID, messageID, maxW)
}

// StartIdle 起一个空清单的服务，供应用内预览/播放长期使用。
//
// 与 Start 的区别：不要求预先给 entries（应用内预览的地址是按需拼出来的，
// 每条媒体都不需要登记），重复调用会复用已在跑的实例。
func (s *Server) StartIdle(port int) (Status, error) {
	if s.resolver == nil {
		return Status{}, apperr.New(apperr.CodeUnknown, "媒体解析器未配置")
	}
	if port < 0 || port > 65535 {
		return Status{}, apperr.New(apperr.CodeInvalidArgument, "端口需在 0~65535 之间")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv != nil && s.baseURL != "" {
		return s.statusLocked(), nil
	}
	return s.startLocked(port, nil)
}

// Start 在指定端口启动服务并注册媒体列表。
func (s *Server) Start(port int, entries []Entry) (Status, error) {
	if s.resolver == nil {
		return Status{}, apperr.New(apperr.CodeUnknown, "媒体解析器未配置")
	}
	// port 为 0 表示由系统分配空闲端口，供应用内预览/播放临时使用。
	if port < 0 || port > 65535 {
		return Status{}, apperr.New(apperr.CodeInvalidArgument, "端口需在 0~65535 之间")
	}
	if len(entries) == 0 {
		return Status{}, apperr.New(apperr.CodeInvalidArgument, "没有可暴露的媒体")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	return s.startLocked(port, entries)
}

// startLocked 启动监听并登记媒体清单（调用方需持有 s.mu）。
func (s *Server) startLocked(port int, entries []Entry) (Status, error) {
	// 重复启动时先停掉旧服务，避免端口占用。
	s.stopLocked()

	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return Status{}, apperr.Wrap(apperr.CodeIO,
			fmt.Sprintf("端口 %d 无法监听（可能已被占用）", port), err)
	}
	if addr, ok := listener.Addr().(*net.TCPAddr); ok {
		port = addr.Port
	}

	s.entries = append([]Entry(nil), entries...)
	s.byKey = make(map[string]Entry, len(entries))
	for _, e := range entries {
		s.byKey[entryKey(e.ChatID, e.MessageID)] = e
	}
	s.port = port
	s.baseURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	s.listener = listener

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/dl/", s.handleFile)
	mux.HandleFunc("/thumb/", s.handleThumb)

	s.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func(srv *http.Server, ln net.Listener) {
		_ = srv.Serve(ln)
	}(s.srv, listener)

	return s.statusLocked(), nil
}

// Stop 停止服务。
func (s *Server) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
	return nil
}

func (s *Server) stopLocked() {
	if s.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = s.srv.Shutdown(ctx)
		cancel()
		s.srv = nil
	}
	if s.listener != nil {
		_ = s.listener.Close()
		s.listener = nil
	}
	s.port = 0
	s.baseURL = ""
	s.entries = nil
	s.byKey = map[string]Entry{}
}

// Status 返回当前状态。
func (s *Server) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusLocked()
}

func (s *Server) statusLocked() Status {
	st := Status{Running: s.srv != nil, Port: s.port, BaseURL: s.baseURL, Count: len(s.entries)}
	if !st.Running {
		return st
	}
	st.URLs = make([]string, 0, len(s.entries))
	for _, e := range s.entries {
		st.URLs = append(st.URLs, s.urlOf(e))
	}
	return st
}

func (s *Server) urlOf(e Entry) string {
	return URLFor(s.baseURL, e.ChatID, e.MessageID, e.Name)
}

// URLFor 按「本地服务根地址 + 会话 + 消息 + 文件名」拼一条媒体地址。
//
// 应用内预览不预先登记清单，直接用它拼地址即可：handleFile 是按 URL 里的
// 会话/消息现场解析媒体的，不依赖登记表。
func URLFor(baseURL string, chatID int64, messageID int, name string) string {
	if name == "" {
		name = "file"
	}
	return fmt.Sprintf("%s/dl/%d/%d/%s", baseURL, chatID, messageID, escapePath(name))
}

// handleIndex 返回媒体清单（JSON），方便用户复制链接。
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	s.mu.Lock()
	urls := make([]map[string]any, 0, len(s.entries))
	for _, e := range s.entries {
		urls = append(urls, map[string]any{
			"name": e.Name, "size": e.Size, "url": s.urlOf(e),
		})
	}
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{
		"count": len(urls),
		"items": urls,
	})
}

// handleFile 流式返回一条媒体，支持 Range。
func (s *Server) handleFile(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/dl/"), "/")
	if len(parts) < 3 {
		http.Error(w, "路径格式应为 /dl/<chatId>/<messageId>/<name>", http.StatusBadRequest)
		return
	}
	chatID, err1 := strconv.ParseInt(parts[0], 10, 64)
	messageID, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		http.Error(w, "会话 ID 或消息 ID 无效", http.StatusBadRequest)
		return
	}
	name := strings.Join(parts[2:], "/")

	s.mu.Lock()
	poolFn := s.pool
	s.mu.Unlock()

	pool := poolFn()
	if pool == nil {
		http.Error(w, "Telegram 连接未就绪", http.StatusServiceUnavailable)
		return
	}

	ctx := r.Context()
	// 先看有没有指定清晰度：指定了就只解析那一版，不要再解析原文件。
	var media *tmedia.Media
	var rerr error
	if altRaw := r.URL.Query().Get("alt"); altRaw != "" {
		docID, perr := strconv.ParseInt(altRaw, 10, 64)
		if perr != nil {
			http.Error(w, "清晰度参数无效", http.StatusBadRequest)
			return
		}
		ar, ok := s.resolver.(AltResolver)
		if !ok {
			http.Error(w, "当前服务不支持清晰度切换", http.StatusNotImplemented)
			return
		}
		alt, aerr := ar.ResolveAltMedia(ctx, chatID, messageID, docID)
		if aerr != nil || alt == nil {
			http.Error(w, "无法解析该清晰度（可能已失效）", http.StatusNotFound)
			return
		}
		media = alt
		// 用这一版自己的文件名：不同清晰度可能连容器都不同（mp4/mkv），
		// Content-Type 必须跟着实际文件走，否则 <video> 会拒绝播放。
		name = media.Name
	} else {
		media, rerr = s.resolver.ResolveMedia(ctx, chatID, messageID)
	}
	if rerr != nil || media == nil {
		http.Error(w, "无法解析该消息的媒体（可能已失效或无权限）", http.StatusNotFound)
		return
	}

	if name == "" {
		name = media.Name
	}
	// inline=1 供应用内预览/播放：给浏览器可识别的 Content-Type 且不触发下载，
	// <img> / <video> 才能直接渲染；下载链接仍走默认的 attachment。
	if r.URL.Query().Get("inline") == "1" {
		w.Header().Set("Content-Type", inlineContentType(name))
		w.Header().Set("Content-Disposition", "inline; filename*=UTF-8''"+escapePath(name))
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+escapePath(name))
	}
	w.Header().Set("Accept-Ranges", "bytes")

	src := download.NewChunkSource(pool, media.DC, media.InputFileLoc)
	reader := &rangeReader{ctx: ctx, src: src, size: media.Size}
	modTime := time.Unix(media.Date, 0)
	http.ServeContent(w, r, name, modTime, reader)
}

// rangeReader 把「按分片取数」包装成 io.ReadSeeker，交给 http.ServeContent
// 处理 Range / If-Range 等细节（标准库已经写得比我们自己写更严谨）。
type rangeReader struct {
	ctx  context.Context
	src  download.ChunkSource
	size int64
	off  int64
	// cur 是已取到的一段数据（分片），curStart 是它在文件里的起点。
	cur      []byte
	curStart int64
}

func (r *rangeReader) Read(p []byte) (int, error) {
	if r.off >= r.size {
		return 0, io.EOF
	}

	// 当前分片没有覆盖 off 时重新取一片。
	if r.cur == nil || r.off < r.curStart || r.off >= r.curStart+int64(len(r.cur)) {
		start := (r.off / download.ChunkSize) * download.ChunkSize
		data, err := r.src.Chunk(r.ctx, start, download.ChunkSize)
		if err != nil {
			return 0, err
		}
		if len(data) == 0 {
			return 0, io.EOF
		}
		r.cur = data
		r.curStart = start
	}

	begin := r.off - r.curStart
	if begin >= int64(len(r.cur)) {
		return 0, io.EOF
	}
	n := copy(p, r.cur[begin:])
	r.off += int64(n)
	return n, nil
}

func (r *rangeReader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		r.off = offset
	case io.SeekCurrent:
		r.off += offset
	case io.SeekEnd:
		r.off = r.size + offset
	default:
		return 0, fmt.Errorf("不支持的 seek 模式：%d", whence)
	}
	if r.off < 0 {
		r.off = 0
	}
	if r.off > r.size {
		r.off = r.size
	}
	return r.off, nil
}

// ---- 工具 ----

func entryKey(chatID int64, messageID int) string {
	return strconv.FormatInt(chatID, 10) + ":" + strconv.Itoa(messageID)
}

// inlineContentType 按扩展名给出浏览器能直接渲染的 MIME，认不出就退回通用类型。
// thumbParallel 限制同时向 Telegram 取预览图的数量：
// 列表一屏几十张，全部并发会把 MTProto 连接打满，反而更慢。
const thumbParallel = 6

var thumbSem = make(chan struct{}, thumbParallel)

// handleThumb 输出一条消息的预览图（浏览器直接当 <img src> 用）。
func (s *Server) handleThumb(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/thumb/"), "/")
	if len(parts) < 2 {
		http.Error(w, "路径格式应为 /thumb/<chatId>/<messageId>", http.StatusBadRequest)
		return
	}
	chatID, err1 := strconv.ParseInt(parts[0], 10, 64)
	messageID, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		http.Error(w, "会话 ID 或消息 ID 无效", http.StatusBadRequest)
		return
	}
	maxW := 640
	if raw := r.URL.Query().Get("w"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			maxW = v
		}
	}
	if maxW < 96 {
		maxW = 96
	}
	if maxW > 1600 {
		maxW = 1600
	}

	key := fmt.Sprintf("%d:%d:%d", chatID, messageID, maxW)

	s.thumbMu.Lock()
	cached, hit := s.thumbCache[key]
	s.thumbMu.Unlock()
	if hit && len(cached) > 0 {
		writeThumb(w, cached)
		return
	}

	s.mu.Lock()
	fn := s.thumbs
	s.mu.Unlock()
	if fn == nil {
		http.Error(w, "预览图服务未就绪", http.StatusServiceUnavailable)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	select {
	case thumbSem <- struct{}{}:
		defer func() { <-thumbSem }()
	case <-ctx.Done():
		http.Error(w, "取预览图超时", http.StatusGatewayTimeout)
		return
	}

	data, terr := fn(ctx, chatID, messageID, maxW)
	if terr != nil || len(data) == 0 {
		log.Printf("thumb %d/%d w=%d failed: %v", chatID, messageID, maxW, terr)
		http.Error(w, "无法获取预览图", http.StatusNotFound)
		return
	}

	s.thumbMu.Lock()
	if s.thumbCache == nil {
		s.thumbCache = make(map[string][]byte, 128)
	}
	if len(s.thumbCache) > 800 {
		s.thumbCache = make(map[string][]byte, 128)
	}
	s.thumbCache[key] = data
	s.thumbMu.Unlock()

	writeThumb(w, data)
}

// writeThumb 输出预览图，允许浏览器缓存一周。
func writeThumb(w http.ResponseWriter, data []byte) {
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=604800")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

// inlineContentType 按扩展名给出浏览器能直接渲染的 MIME，认不出就退回通用类型。
func inlineContentType(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mov":
		return "video/quicktime"
	case ".mp3":
		return "audio/mpeg"
	case ".m4a":
		return "audio/mp4"
	case ".ogg", ".opus":
		return "audio/ogg"
	default:
		return "application/octet-stream"
	}
}

// escapePath 对路径片段做百分号编码（只保留 URL 安全字符）。
func escapePath(name string) string {
	var b strings.Builder
	for _, c := range []byte(name) {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteString("%")
		b.WriteString(strings.ToUpper(fmt.Sprintf("%02x", c)))
	}
	return b.String()
}

// SortEntries 按会话与消息 ID 排序，方便清单阅读。
func SortEntries(entries []Entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].ChatID != entries[j].ChatID {
			return entries[i].ChatID < entries[j].ChatID
		}
		return entries[i].MessageID < entries[j].MessageID
	})
}

// 编译期断言：确保 tg 依赖仍在（serve 用到了 InputFileLocation 类型）。
var _ tg.InputFileLocationClass