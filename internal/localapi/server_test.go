package localapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/pczx/telegram-downloader/internal/telegram"
)

// stubSearcher 只回固定结果，不碰网络：接口层的形状与鉴权由这里覆盖。
type stubSearcher struct{}

func (stubSearcher) ResolveChatRef(ctx context.Context, ref string) (telegram.Chat, error) {
	return telegram.Chat{ID: 42, Title: "stub 频道", Type: "channel"}, nil
}

func (stubSearcher) SearchMessages(ctx context.Context, q telegram.SearchQuery) (telegram.SearchPage, error) {
	msg := telegram.Message{ID: 7, Date: 1700000000, Text: "剧名 第1集", HasMedia: true,
		Media: &telegram.MessageMedia{Kind: "document", Name: "剧名-1.mp4", Ext: "mp4", Size: 1024}}
	return telegram.SearchPage{
		Hits:    []telegram.SearchHit{{ChatID: 42, ChatName: "stub 频道", Message: msg, Album: []telegram.Message{msg}}},
		Total:   1,
		Scanned: 3,
		HasMore: false,
	}, nil
}

func startTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	s := New(stubSearcher{}, dir, "test")
	st, err := s.Start()
	if err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	if !st.Running || st.Port <= 0 {
		t.Fatalf("状态不对: %+v", st)
	}
	t.Cleanup(s.Stop)
	return s, dir
}

func do(t *testing.T, method, url, token string, body any) (int, []byte) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("序列化请求失败: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("造请求失败: %v", err)
	}
	if token != "" {
		req.Header.Set(HeaderToken, token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.Bytes()
}

func TestPingNeedsToken(t *testing.T) {
	s, _ := startTestServer(t)
	port := s.Status().Port
	url := "http://127.0.0.1:" + itoa(port) + "/v1/ping"

	if code, _ := do(t, http.MethodGet, url, "", nil); code != http.StatusUnauthorized {
		t.Fatalf("没带 token 应该 401，实际 %d", code)
	}
	if code, _ := do(t, http.MethodGet, url, "wrong-token", nil); code != http.StatusUnauthorized {
		t.Fatalf("错 token 应该 401，实际 %d", code)
	}
	code, body := do(t, http.MethodGet, url, s.token, nil)
	if code != http.StatusOK {
		t.Fatalf("正确 token 应该 200，实际 %d: %s", code, body)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("返回不是 JSON: %v", err)
	}
	if payload["readOnly"] != true {
		t.Fatalf("应声明 readOnly: %s", body)
	}
}

func TestSearchPayloadShape(t *testing.T) {
	s, _ := startTestServer(t)
	url := "http://127.0.0.1:" + itoa(s.Status().Port) + "/v1/search"
	code, body := do(t, http.MethodPost, url, s.token, map[string]any{
		"chat": "t.me/stub", "q": "剧名", "kind": "media", "limit": 10,
	})
	if code != http.StatusOK {
		t.Fatalf("搜索应该 200，实际 %d: %s", code, body)
	}
	// 字段名必须与 tgsearch 的输出一致：追更脚本按这套键解析。
	var payload struct {
		ChatID    int64  `json:"chatId"`
		ChatTitle string `json:"chatTitle"`
		Query     string `json:"query"`
		Kind      string `json:"kind"`
		Total     int    `json:"total"`
		Scanned   int    `json:"scanned"`
		HasMore   bool   `json:"hasMore"`
		Hits      []struct {
			ID    int `json:"id"`
			Date  int `json:"date"`
			Text  string
			Album []struct {
				Kind string `json:"kind"`
				File string `json:"file"`
				Size int64  `json:"size"`
			} `json:"album"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("返回解析失败: %v", err)
	}
	if payload.ChatID != 42 || payload.ChatTitle != "stub 频道" || payload.Query != "剧名" || payload.Kind != "media" {
		t.Fatalf("字段不对: %s", body)
	}
	if len(payload.Hits) != 1 || payload.Hits[0].ID != 7 {
		t.Fatalf("命中不对: %s", body)
	}
	// 没有相册时要把命中自己放进 album（追更脚本靠它取文件名/体积）
	if len(payload.Hits[0].Album) != 1 || payload.Hits[0].Album[0].File != "剧名-1.mp4" {
		t.Fatalf("album 不对: %s", body)
	}
}

func TestBatchAndDescFile(t *testing.T) {
	s, dir := startTestServer(t)
	descPath := filepath.Join(dir, DescFileName)
	info, err := os.Stat(descPath)
	if err != nil {
		t.Fatalf("描述文件没写出来: %v", err)
	}
	// Windows 上 Go 只映射只读属性，不体现 0600，这条只在类 Unix 上断言。
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("描述文件权限应该是 0600，实际 %v", info.Mode().Perm())
	}
	port, token, err := ReadDesc(dir)
	if err != nil {
		t.Fatalf("读描述文件失败: %v", err)
	}
	if port != s.Status().Port || token != s.token {
		t.Fatalf("描述文件内容不对: port=%d token=%s", port, token)
	}

	url := "http://127.0.0.1:" + itoa(port) + "/v1/batch"
	code, body := do(t, http.MethodPost, url, token, []map[string]any{
		{"chat": "t.me/a", "q": "剧A", "kind": "media", "limit": 5},
		{"chat": "t.me/b", "q": "剧B", "kind": "all", "limit": 5},
	})
	if code != http.StatusOK {
		t.Fatalf("批量应该 200，实际 %d: %s", code, body)
	}
	var items []struct {
		Chat  string `json:"chat"`
		Query string `json:"query"`
		OK    bool   `json:"ok"`
		Page  map[string]any
	}
	if err := json.Unmarshal(body, &items); err != nil {
		t.Fatalf("批量结果解析失败: %v", err)
	}
	if len(items) != 2 || !items[0].OK || !items[1].OK {
		t.Fatalf("批量结果不对: %s", body)
	}

	// 关掉之后描述文件要删掉，避免 tgsearch 连一个空端口。
	s.Stop()
	if _, err := os.Stat(descPath); !os.IsNotExist(err) {
		t.Fatalf("Stop 之后描述文件应该被删除: %v", err)
	}
}

// countingSearcher 记一下有没有去解析频道：全局搜索不该解析任何具体会话。
type countingSearcher struct {
	stubSearcher
	resolveCalls int
}

func (c *countingSearcher) ResolveChatRef(ctx context.Context, ref string) (telegram.Chat, error) {
	c.resolveCalls++
	return c.stubSearcher.ResolveChatRef(ctx, ref)
}

// TestSearchGlobalWhenChatEmpty 覆盖「不指定频道」：chat 留空或给 "0" 时
// 走全局搜索，payload 顶层 chatId=0、chatTitle=全部会话，且每条命中自带会话。
func TestSearchGlobalWhenChatEmpty(t *testing.T) {
	dir := t.TempDir()
	searcher := &countingSearcher{}
	s := New(searcher, dir, "test")
	if _, err := s.Start(); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	t.Cleanup(s.Stop)
	url := "http://127.0.0.1:" + itoa(s.Status().Port) + "/v1/search"

	for _, chat := range []string{"", "  ", "0"} {
		code, body := do(t, http.MethodPost, url, s.token, map[string]any{
			"chat": chat, "q": "剧名", "kind": "media", "limit": 10,
		})
		if code != http.StatusOK {
			t.Fatalf("chat=%q 应该 200，实际 %d: %s", chat, code, body)
		}
		var payload struct {
			ChatID    int64  `json:"chatId"`
			ChatTitle string `json:"chatTitle"`
			Hits      []struct {
				ChatID       int64  `json:"chatId"`
				ChatTitle    string `json:"chatTitle"`
				ChatUsername string `json:"chatUsername"`
			} `json:"hits"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("返回解析失败: %v", err)
		}
		if payload.ChatID != 0 || payload.ChatTitle != "全部会话" {
			t.Fatalf("chat=%q 顶层应是全局：%s", chat, body)
		}
		if len(payload.Hits) != 1 || payload.Hits[0].ChatID != 42 ||
			payload.Hits[0].ChatTitle != "stub 频道" {
			t.Fatalf("chat=%q 每条命中应自带会话：%s", chat, body)
		}
	}
	if searcher.resolveCalls != 0 {
		t.Fatalf("全局搜索不该解析具体频道，实际解析 %d 次", searcher.resolveCalls)
	}

	// 填了频道仍要解析、仍要回该频道的 ID：老行为不能坏
	if code, body := do(t, http.MethodPost, url, s.token, map[string]any{
		"chat": "t.me/stub", "q": "剧名", "kind": "media", "limit": 10,
	}); code != http.StatusOK {
		t.Fatalf("单频道搜索应该 200，实际 %d: %s", code, body)
	}
	if searcher.resolveCalls != 1 {
		t.Fatalf("单频道搜索应解析一次频道，实际 %d 次", searcher.resolveCalls)
	}
}

// itoa 避开 strconv 只为让测试文件少一个 import。
func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	out := ""
	for v > 0 {
		out = string(rune('0'+v%10)) + out
		v /= 10
	}
	return out
}
