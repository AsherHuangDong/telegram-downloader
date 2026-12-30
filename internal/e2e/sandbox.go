package e2e

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/iyear/tdl/core/tmedia"
	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/download"
)

// sandbox 是本地 HTTP 分片源 + 假解析器。
//
// 它只替换两件事：分片从哪来（HTTP Range）、消息元数据从哪来（假消息 JSON）。
// 其余的并发取片、断点记录、.tmp 落盘与改名、大小校验都是仓库里的真实代码。
type sandbox struct {
	mu    sync.Mutex
	cases map[string]Case
	src   map[string]string
	// cut 记录该用例已经掐断过一次（断网只发生 1 次）。
	cut map[string]bool
	// outageUntil 掐断之后的静默期：这段时间内所有请求 503。
	outageUntil map[string]time.Time
	// hits 记录每个用例被请求了多少次（证据里能看到「断网后确实重连了」）。
	hits map[string]int

	ln   net.Listener
	srv  *http.Server
	base string
}

// NewSandbox 起一个只听 127.0.0.1 的沙箱源。
func NewSandbox(cases []Case, src map[string]string) (*sandbox, error) {
	s := &sandbox{
		cases:       make(map[string]Case, len(cases)),
		src:         src,
		cut:         make(map[string]bool, len(cases)),
		outageUntil: make(map[string]time.Time, len(cases)),
		hits:        make(map[string]int, len(cases)),
	}
	for _, c := range cases {
		s.cases[c.ID] = c
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s.ln = ln
	s.base = "http://" + ln.Addr().String()
	mux := http.NewServeMux()
	mux.HandleFunc("/f/", s.serveFile)
	s.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

// Base 返回沙箱源根地址。
func (s *sandbox) Base() string { return s.base }

// URLFor 返回某用例的源地址。
func (s *sandbox) URLFor(id string) string { return s.base + "/f/" + id }

// Close 关掉沙箱源。
func (s *sandbox) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = s.srv.Shutdown(ctx)
}

// Hits 返回某用例被请求的次数。
func (s *sandbox) Hits(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[id]
}

func (s *sandbox) serveFile(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/f/")
	c, ok := s.cases[id]
	if !ok {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(s.src[id])
	if err != nil {
		http.Error(w, "source missing", http.StatusInternalServerError)
		return
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "source stat failed", http.StatusInternalServerError)
		return
	}
	size := st.Size()

	s.mu.Lock()
	s.hits[id]++
	until := s.outageUntil[id]
	alreadyCut := s.cut[id]
	s.mu.Unlock()

	// 断网窗口：模拟「网线被拔掉」——所有分片请求直接 503。
	if !until.IsZero() && time.Now().Before(until) {
		http.Error(w, "sandbox: network down", http.StatusServiceUnavailable)
		return
	}

	start, end, ok := parseRange(r.Header.Get("Range"), size)
	if !ok {
		http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	length := end - start + 1

	// 声明完整分片长度……
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
	w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	w.WriteHeader(http.StatusPartialContent)

	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return
	}

	// ……但断网用例只掐一次，而且掐在 BreakAfter 那一整片的中途：
	// 前面那一片已经完整落盘，客户端手里就有一段「连续前缀」可续，续传才是真的从断点接。
	if c.BreakAfter > 0 && !alreadyCut && start == c.BreakAfter {
		// 先卡住 800ms 再吐一半就断：模拟「网卡了一下然后掉线」。
		// 这段停顿也让前面那一片（1MB）有时间完整落盘，断点位置因此是确定的。
		time.Sleep(800 * time.Millisecond)
		partial := length / 2
		if partial <= 0 {
			partial = length
		}
		_, _ = io.CopyN(w, f, partial)
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
		s.mu.Lock()
		s.cut[id] = true
		window := c.OutageMS
		if window <= 0 {
			window = 2000
		}
		s.outageUntil[id] = time.Now().Add(time.Duration(window) * time.Millisecond)
		s.mu.Unlock()
		return
	}

	_, _ = io.CopyN(w, f, length)
}

// parseRange 解析单区间 Range 头，缺省返回整段。
func parseRange(raw string, size int64) (int64, int64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, size - 1, true
	}
	if !strings.HasPrefix(raw, "bytes=") {
		return 0, 0, false
	}
	spec := strings.TrimPrefix(raw, "bytes=")
	if strings.Contains(spec, ",") {
		spec = strings.SplitN(spec, ",", 2)[0]
	}
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	var start, end int64
	if parts[0] == "" {
		// bytes=-N 表示最后 N 字节。
		n, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || n <= 0 {
			return 0, 0, false
		}
		start = size - n
		if start < 0 {
			start = 0
		}
		end = size - 1
		return start, end, true
	}
	start, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	if parts[1] == "" {
		end = size - 1
	} else if end, err = strconv.ParseInt(parts[1], 10, 64); err != nil {
		return 0, 0, false
	}
	if start < 0 || start >= size || end < start {
		return 0, 0, false
	}
	if end >= size {
		end = size - 1
	}
	return start, end, true
}

// httpSource 是把本地 HTTP Range 当分片来源的实现。
//
// 网络类失败一律标成 apperr.CodeNetwork：这与真实链路里「断网」的分类一致，
// 任务会以 network 码失败并把 .tmp + 断点记录留下，好让续传真的从断点接着跑。
type httpSource struct {
	url    string
	client *http.Client
}

// Chunk 取 [offset, offset+limit) 这一段。
func (h *httpSource) Chunk(ctx context.Context, offset int64, limit int64) ([]byte, error) {
	if limit <= 0 {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.url, nil)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeNetwork, "沙箱请求构造失败", err)
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+limit-1))
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeNetwork, "沙箱下载连接失败（模拟断网）", err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusPartialContent, http.StatusOK:
	default:
		return nil, apperr.New(apperr.CodeNetwork,
			fmt.Sprintf("沙箱源返回 HTTP %d（模拟断网）", resp.StatusCode))
	}

	// 服务端按文件真实剩余长度截断（最后一片通常不足 ChunkSize），
	// 所以期望长度以 Content-Length 为准，不能一律按 limit 读。
	want := limit
	if resp.ContentLength > 0 && resp.ContentLength < want {
		want = resp.ContentLength
	}
	buf := make([]byte, want)
	n, err := io.ReadFull(resp.Body, buf)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeNetwork,
			fmt.Sprintf("沙箱分片只读到 %d/%d 字节就被掐断", n, want), err)
	}
	return buf[:n], nil
}

// fakeResolver 用假消息 JSON 回答「这条消息对应什么媒体」。
type fakeResolver struct {
	media map[int64]*tmedia.Media
	order []int64
}

// NewFakeResolver 按用例建一个假解析器，键是 chatID<<32|messageID。
func NewFakeResolver(cases []Case) *fakeResolver {
	r := &fakeResolver{media: make(map[int64]*tmedia.Media, len(cases))}
	for _, c := range cases {
		key := c.ChatID<<32 | int64(c.MessageID)
		r.media[key] = &tmedia.Media{
			Name: c.FileName,
			Size: c.Bytes,
			DC:   2,
			Date: time.Now().Unix(),
		}
		r.order = append(r.order, key)
	}
	return r
}

// ResolveMedia 对应 telegram.Client.ResolveMedia 的签名。
func (r *fakeResolver) ResolveMedia(_ context.Context, chatID int64, messageID int) (*tmedia.Media, error) {
	key := chatID<<32 | int64(messageID)
	if m, ok := r.media[key]; ok {
		cp := *m
		return &cp, nil
	}
	return nil, apperr.New(apperr.CodeNotFound, "沙箱里没有这条消息")
}

// SandboxDownloader 装配一个「分片走本地 HTTP」的下载管理器。
func SandboxDownloader(s *sandbox, cases []Case, threads, limit int, partials *MemPartials) *download.Manager {
	byKey := make(map[int64]string, len(cases))
	for _, c := range cases {
		byKey[c.ChatID<<32|int64(c.MessageID)] = c.ID
	}
	client := &http.Client{Transport: &http.Transport{
		MaxIdleConnsPerHost: 16,
		DisableCompression:  true,
	}}
	return download.NewManager(download.Options{
		Resolver: NewFakeResolver(cases),
		Partial:  partials,
		Threads:  threads,
		Limit:    limit,
		ChunkSource: func(e *download.Elem) download.ChunkSource {
			id := byKey[e.ChatID<<32|int64(e.MessageID)]
			return &httpSource{url: s.URLFor(id), client: client}
		},
	})
}

// MakeItem 把用例转成入队条目。
func MakeItem(c Case) download.ItemSpec {
	return download.ItemSpec{
		ChatID:       c.ChatID,
		ChatName:     c.ChatName,
		MessageID:    c.MessageID,
		OriginalName: c.FileName,
		Caption:      c.Note,
	}
}

// TmpBytes 返回下载目录里 .tmp 文件的总字节数（断点续传的真实起点）。
func TmpBytes(root string) int64 {
	var sum int64
	for _, p := range Leftovers(root) {
		if strings.EqualFold(filepath.Ext(p), ".tmp") {
			if st, err := os.Stat(p); err == nil {
				sum += st.Size()
			}
		}
	}
	return sum
}

// SavedPathOf 从任务快照里取落盘路径（优先用真实完成的那条文件记录）。
func SavedPathOf(t download.Task, dir string) string {
	fp, ok := FirstFile(t)
	if ok && fp.Path != "" {
		return fp.Path
	}
	// 快照里没有路径时，按任务目录 + 文件名兜底拼一个，交给 Verify 去证伪。
	if ok && fp.Name != "" {
		return filepath.Join(dir, fp.Name)
	}
	return ""
}
