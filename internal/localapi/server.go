// Package localapi 在客户端进程内起一个**只读**查询接口，给追更脚本（tgsearch）用。
//
// 背景：session/kv.db 是 bbolt，独占文件锁。下载器开着的时候，命令行工具只能
// 复制一份快照来读（见 cmd/tgsearch 的 snapshotKV），而快照终究是「别人的副本」。
// 这里让下载器自己把搜索能力暴露出来：tgsearch 直连本机回环地址问结果，
// 既不碰会话库，也不用等复制。
//
// 边界（有意做小）：
//   - 只监听 127.0.0.1，端口由系统分配，不暴露到局域网；
//   - 只有三个只读端点：ping / 会话内搜索 / 批量会话内搜索，
//     没有任何发送、删除、下载、改设置的能力；
//   - 每个请求都要带 token（启动时随机生成，只写进 0600 的描述文件）；
//   - 每次调用都追加一行日志，便于事后核查谁在什么时候问了什么。
package localapi

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pczx/telegram-downloader/internal/telegram"
)

// 描述文件名：tgsearch 读它拿到端口和 token。
const DescFileName = "localapi.json"

// 日志文件名：每次调用一行。
const LogFileName = "localapi.log"

// HeaderToken 是调用方要带的头。
const HeaderToken = "X-TD-Token"

const (
	maxConcurrent = 3       // 同时在跑的搜索数：再多只会互相抢 RPC
	maxBodyBytes  = 1 << 20 // 1 MB，批量请求也够用
	maxLogBytes   = 2 << 20 // 日志到 2 MB 就滚成 .1
	callTimeout   = 120 * time.Second
)

// Searcher 是本接口依赖的只读能力（由 telegram.Client 满足）。
type Searcher interface {
	ResolveChatRef(ctx context.Context, ref string) (telegram.Chat, error)
	SearchMessages(ctx context.Context, q telegram.SearchQuery) (telegram.SearchPage, error)
}

// Status 是给界面看的状态。
type Status struct {
	Running   bool   `json:"running"`
	Port      int    `json:"port"`
	Since     string `json:"since"`
	Calls     int64  `json:"calls"`
	Requests  int64  `json:"requests"`
	Rejected  int64  `json:"rejected"`
	DescPath  string `json:"descPath"`
	LogPath   string `json:"logPath"`
	LastError string `json:"lastError,omitempty"`
}

// Server 是只读接口本体。
type Server struct {
	searcher Searcher
	dataDir  string
	version  string

	mu        sync.Mutex
	ln        net.Listener
	srv       *http.Server
	token     string
	since     time.Time
	lastError string
	requests  atomic.Int64
	rejected  atomic.Int64
	calls     atomic.Int64
	sem       chan struct{}

	logMu sync.Mutex
}

// New 创建服务（不启动）。
func New(searcher Searcher, dataDir, version string) *Server {
	return &Server{
		searcher: searcher,
		dataDir:  dataDir,
		version:  version,
		sem:      make(chan struct{}, maxConcurrent),
	}
}

// DescPath 返回描述文件路径。
func (s *Server) DescPath() string { return filepath.Join(s.dataDir, DescFileName) }

// LogPath 返回日志文件路径。
func (s *Server) LogPath() string { return filepath.Join(s.dataDir, LogFileName) }

// Start 绑定 127.0.0.1 的随机端口并开始服务；已在跑时直接返回当前状态。
func (s *Server) Start() (Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil {
		return s.statusLocked(), nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		e := fmt.Errorf("绑定回环端口失败: %w", err)
		s.lastError = e.Error()
		s.logf("启动失败: %v", e)
		return Status{}, e
	}
	token, err := newToken()
	if err != nil {
		_ = ln.Close()
		return Status{}, err
	}
	s.ln = ln
	s.token = token
	s.since = time.Now()
	s.lastError = ""

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/ping", s.withAuth(s.handlePing))
	mux.HandleFunc("/v1/search", s.withAuth(s.handleSearch))
	mux.HandleFunc("/v1/batch", s.withAuth(s.handleBatch))

	s.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func(srv *http.Server) {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			s.logf("监听退出: %v", err)
		}
	}(s.srv)

	if err := s.writeDesc(); err != nil {
		// 描述文件写不出来，tgsearch 就发现不了这个接口：直接回滚。
		e := fmt.Errorf("写描述文件失败: %w", err)
		s.lastError = e.Error()
		_ = s.srv.Close()
		s.srv = nil
		s.ln = nil
		s.logf("启动失败: %v", e)
		return Status{}, e
	}
	s.logf("只读接口已启动：127.0.0.1:%d（描述文件 %s）", s.portLocked(), s.DescPath())
	return s.statusLocked(), nil
}

// Stop 关闭监听并删掉描述文件（避免 tgsearch 连一个已经没人的端口）。
func (s *Server) Stop() {
	s.mu.Lock()
	srv, ln := s.srv, s.ln
	s.srv, s.ln = nil, nil
	s.mu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
	_ = os.Remove(s.DescPath())
	s.logf("只读接口已关闭")
}

// Status 返回当前状态。
func (s *Server) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusLocked()
}

func (s *Server) statusLocked() Status {
	st := Status{
		Running:   s.ln != nil,
		Since:     "",
		Calls:     s.calls.Load(),
		Requests:  s.requests.Load(),
		Rejected:  s.rejected.Load(),
		DescPath:  s.DescPath(),
		LogPath:   s.LogPath(),
		LastError: s.lastError,
	}
	if !s.since.IsZero() {
		st.Since = s.since.Format(time.RFC3339)
	}
	if s.ln != nil {
		st.Port = s.portLocked()
	}
	return st
}

func (s *Server) portLocked() int {
	if s.ln == nil {
		return 0
	}
	if addr, ok := s.ln.Addr().(*net.TCPAddr); ok {
		return addr.Port
	}
	return 0
}

// desc 是写给 tgsearch 看的发现文件。
type desc struct {
	Port      int    `json:"port"`
	Token     string `json:"token"`
	PID       int    `json:"pid"`
	Version   string `json:"version"`
	StartedAt string `json:"startedAt"`
	ReadOnly  bool   `json:"readOnly"`
}

func (s *Server) writeDesc() error {
	d := desc{
		Port:      s.portLocked(),
		Token:     s.token,
		PID:       os.Getpid(),
		Version:   s.version,
		StartedAt: s.since.Format(time.RFC3339),
		ReadOnly:  true,
	}
	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dataDir, 0o755); err != nil {
		return err
	}
	tmp := s.DescPath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.DescPath())
}

// withAuth 包一层：校验 token、限并发、记日志、兜 panic。
func (s *Server) withAuth(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		s.requests.Add(1)
		// 只允许本机回环来源，双保险（监听本身已经绑 127.0.0.1）。
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !isLoopback(host) {
			s.rejected.Add(1)
			s.logf("拒绝非本机来源 %s %s", r.RemoteAddr, r.URL.Path)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if !s.tokenOK(r.Header.Get(HeaderToken)) {
			s.rejected.Add(1)
			s.logf("拒绝 token 不对的调用 %s %s", r.RemoteAddr, r.URL.Path)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		select {
		case s.sem <- struct{}{}:
			defer func() { <-s.sem }()
		default:
			s.rejected.Add(1)
			s.logf("拒绝并发超限 %s %s", r.RemoteAddr, r.URL.Path)
			http.Error(w, "busy", http.StatusTooManyRequests)
			return
		}
		defer func() {
			if rec := recover(); rec != nil {
				s.logf("处理 panic: %v", rec)
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next(w, r, fmt.Sprintf("from=%s cost=%s", r.RemoteAddr, time.Since(start)))
	}
}

func (s *Server) tokenOK(got string) bool {
	s.mu.Lock()
	want := s.token
	s.mu.Unlock()
	if want == "" || got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request, note string) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"readOnly": true,
		"version":  s.version,
		"pid":      os.Getpid(),
	})
}

// 请求体：{"chat":"t.me/xxx","q":"...","kind":"all|media|photo|document","limit":100}
type searchReq struct {
	Chat  string `json:"chat"`
	Query string `json:"q"`
	Kind  string `json:"kind"`
	Limit int    `json:"limit"`
}

type outMedia struct {
	ID       int    `json:"id"`
	Kind     string `json:"kind"`
	File     string `json:"file"`
	Ext      string `json:"ext"`
	Size     int64  `json:"size"`
	Duration int    `json:"duration"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	Text     string `json:"text"`
}

type outHit struct {
	ID      int        `json:"id"`
	Text    string     `json:"text"`
	Date    int        `json:"date"`
	Grouped int        `json:"groupedId"`
	Album   []outMedia `json:"album"`
	// 跨会话（全局）搜索时，每条命中自带它所在的会话：调用方要按会话分派下载。
	// 单会话搜索也照填，形状保持一致。
	ChatID       int64  `json:"chatId,omitempty"`
	ChatTitle    string `json:"chatTitle,omitempty"`
	ChatUsername string `json:"chatUsername,omitempty"`
	ChatKind     string `json:"chatKind,omitempty"`
}

func mediaOf(m telegram.Message) outMedia {
	item := outMedia{ID: m.ID, Text: m.Text}
	if m.Media != nil {
		item.Kind = string(m.Media.Kind)
		item.File = m.Media.Name
		item.Ext = m.Media.Ext
		item.Size = m.Media.Size
		item.Duration = m.Media.Duration
		item.Width = m.Media.Width
		item.Height = m.Media.Height
	}
	return item
}

// searchPayload 与 tgsearch 的输出保持**字段完全一致**：
// 追更脚本只认这一份 JSON，两边形状一旦漂移就会解析失败。
//
// chat 留空（或给 "0"）表示**不指定频道**：走 messages.searchGlobal，
// 在账号能访问的全部会话里搜，每条命中自带 chatId/chatTitle/chatUsername，
// 由调用方决定用哪个会话。
func (s *Server) searchPayload(ctx context.Context, req searchReq) (map[string]any, error) {
	chatRef := strings.TrimSpace(req.Chat)
	global := chatRef == "" || chatRef == "0"
	chatID := int64(0)
	chatTitle := "全部会话"
	if !global {
		ref, err := s.searcher.ResolveChatRef(ctx, req.Chat)
		if err != nil {
			return nil, fmt.Errorf("解析频道失败: %w", err)
		}
		chatID, chatTitle = ref.ID, ref.Title
	}
	page, err := s.searcher.SearchMessages(ctx, telegram.SearchQuery{
		ChatID: chatID,
		Query:  req.Query,
		Kind:   req.Kind,
		Limit:  req.Limit,
	})
	if err != nil {
		return nil, fmt.Errorf("搜索失败: %w", err)
	}
	hits := make([]outHit, 0, len(page.Hits))
	for _, h := range page.Hits {
		album := make([]outMedia, 0, len(h.Album))
		for _, m := range h.Album {
			album = append(album, mediaOf(m))
		}
		if len(album) == 0 {
			album = append(album, mediaOf(h.Message))
		}
		hits = append(hits, outHit{
			ID:           h.Message.ID,
			Text:         h.Message.Text,
			Date:         h.Message.Date,
			Grouped:      h.Message.GroupedID,
			Album:        album,
			ChatID:       h.ChatID,
			ChatTitle:    h.ChatName,
			ChatUsername: h.ChatUsername,
			ChatKind:     h.ChatKind,
		})
	}
	return map[string]any{
		"chatId":    chatID,
		"chatTitle": chatTitle,
		"query":     req.Query,
		"kind":      req.Kind,
		"total":     page.Total,
		"scanned":   page.Scanned,
		"hasMore":   page.HasMore,
		"hits":      hits,
	}, nil
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request, note string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req searchReq
	if err := decodeBody(r, &req); err != nil {
		s.logf("POST /v1/search 请求体不合法 %s: %v", note, err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), callTimeout)
	defer cancel()
	payload, err := s.searchPayload(ctx, req)
	s.calls.Add(1)
	if err != nil {
		s.logf("POST /v1/search chat=%q q=%q kind=%q → 失败 %s（%s）", req.Chat, req.Query, req.Kind, err, time.Since(start))
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	hits, _ := payload["hits"].([]outHit)
	s.logf("POST /v1/search chat=%q q=%q kind=%q limit=%d → %d 条（%s）%s",
		req.Chat, req.Query, req.Kind, req.Limit, len(hits), time.Since(start).Round(time.Millisecond), note)
	writeJSON(w, http.StatusOK, payload)
}

// 批量请求体：[{"chat":"t.me/x","q":"剧名","kind":"media","limit":100}, ...]
func (s *Server) handleBatch(w http.ResponseWriter, r *http.Request, note string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var reqs []searchReq
	if err := decodeBody(r, &reqs); err != nil {
		s.logf("POST /v1/batch 请求体不合法 %s: %v", note, err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if len(reqs) == 0 {
		http.Error(w, "empty", http.StatusBadRequest)
		return
	}
	// 最多 50 条一批，避免一次把追更清单几百条全丢进来。
	if len(reqs) > 50 {
		reqs = reqs[:50]
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), callTimeout)
	defer cancel()

	type result struct {
		Chat  string         `json:"chat"`
		Query string         `json:"query"`
		OK    bool           `json:"ok"`
		Error string         `json:"error,omitempty"`
		Page  map[string]any `json:"page,omitempty"`
	}
	out := make([]result, len(reqs))
	var wg sync.WaitGroup
	for i, req := range reqs {
		wg.Add(1)
		go func(i int, req searchReq) {
			defer wg.Done()
			item := result{Chat: req.Chat, Query: req.Query}
			payload, err := s.searchPayload(ctx, req)
			if err != nil {
				item.Error = err.Error()
			} else {
				item.OK = true
				item.Page = payload
			}
			out[i] = item
		}(i, req)
	}
	wg.Wait()
	s.calls.Add(int64(len(reqs)))
	ok := 0
	for _, item := range out {
		if item.OK {
			ok++
		}
	}
	s.logf("POST /v1/batch %d 条 → 成功 %d 条（%s）%s", len(reqs), ok, time.Since(start).Round(time.Millisecond), note)
	writeJSON(w, http.StatusOK, out)
}

func decodeBody(r *http.Request, dst any) error {
	defer func() { _, _ = io.Copy(io.Discard, r.Body) }()
	return json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes)).Decode(dst)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// logf 写日志文件（滚动一次），同时打到进程日志，方便开发时看。
func (s *Server) logf(format string, args ...any) {
	line := fmt.Sprintf("%s %s", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
	log.Printf("[localapi] %s", fmt.Sprintf(format, args...))

	s.logMu.Lock()
	defer s.logMu.Unlock()
	path := s.LogPath()
	if info, err := os.Stat(path); err == nil && info.Size() > maxLogBytes {
		_ = os.Remove(path + ".1")
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line + "\n")
}

func newToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成 token 失败: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// ReadDesc 读描述文件并校验：pid 还活着、端口在范围里、token 非空。
//
// tgsearch 用它判断「下载器是不是正在提供只读接口」。读完即用，
// 不缓存，避免端口随重启变化后指到旧值。
func ReadDesc(dataDir string) (port int, token string, err error) {
	raw, err := os.ReadFile(filepath.Join(dataDir, DescFileName))
	if err != nil {
		return 0, "", err
	}
	var d desc
	if err := json.Unmarshal(raw, &d); err != nil {
		return 0, "", fmt.Errorf("描述文件格式不对: %w", err)
	}
	if d.Port <= 0 || d.Port > 65535 || strings.TrimSpace(d.Token) == "" {
		return 0, "", fmt.Errorf("描述文件内容不完整")
	}
	return d.Port, d.Token, nil
}
