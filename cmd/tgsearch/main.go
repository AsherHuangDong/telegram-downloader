// tgsearch 在指定 Telegram 会话里按关键词搜索，把命中和整组相册（含视频）以 JSON 输出。
//
// 给外部脚本（如「视频追更管家」）用：直接走 messages.search，由服务端筛，
// 不必把频道几千条历史整段导出再本地过滤。
//
// 用法：
//
//	tgsearch -chat t.me/yuan89014z6lx1swcyf -q "剧名" -limit 100 -out result.json
//	tgsearch -chat t.me/xxx -kind media -limit 200          // 不限文本，只要媒体
//	tgsearch -chat 3925969589 -q "剧名"                     // 也可以直接给数字 ID
//
// 批量（追更清单一次问好几部时用，只打开一次会话库）：
//
//	tgsearch -batch reqs.json -jobs 2 -out result.json
//
// reqs.json 是 [{"chat":"t.me/xxx","q":"剧名","limit":100}, ...]，
// 结果是对应的数组：[{"chat":..,"q":..,"ok":true,"page":{...}} | {"ok":false,"error":".."}]。
// 会话库是 bbolt（独占文件锁），同时开两个进程会互相超时，所以并发只能放在进程内做。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/pczx/telegram-downloader/internal/appcfg"
	"github.com/pczx/telegram-downloader/internal/store"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// outMedia 是相册里的一条媒体。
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

// outHit 是一条搜索命中：它自己 + 同相册的全部消息。
type outHit struct {
	ID      int        `json:"id"`
	Text    string     `json:"text"`
	Date    int        `json:"date"`
	Grouped int        `json:"groupedId"`
	Album   []outMedia `json:"album"`
}

// batchReq 是批量模式下的一条请求。
type batchReq struct {
	Chat  string `json:"chat"`
	Query string `json:"q"`
	Kind  string `json:"kind"`
	Limit int    `json:"limit"`
}

// batchResult 是批量模式下的一条结果。
type batchResult struct {
	Chat  string         `json:"chat"`
	Query string         `json:"query"`
	OK    bool           `json:"ok"`
	Error string         `json:"error,omitempty"`
	Page  map[string]any `json:"page,omitempty"`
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

// openClient 拉开会话库并连上 Telegram。会话库只能被一个进程打开。
func openClient(seconds int) (*telegram.Client, context.Context, context.CancelFunc, func(), error) {
	cfg, err := appcfg.Load()
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("配置加载失败: %w", err)
	}
	if err := os.MkdirAll(cfg.SessionDir(), 0o755); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("建 session 目录失败: %w", err)
	}
	kv, err := store.OpenKV(cfg.SessionDir() + "/kv.db")
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("打开会话存储失败: %w", err)
	}
	client := telegram.New(cfg, kv)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	if err := client.Connect(ctx); err != nil {
		cancel()
		_ = kv.Close()
		return nil, nil, nil, nil, fmt.Errorf("连接 Telegram 失败: %w", err)
	}
	closeAll := func() {
		cancel()
		_ = kv.Close()
	}
	return client, ctx, cancel, closeAll, nil
}

func run(chatRef, query, kind string, limit, seconds int, outPath string) error {
	client, ctx, cancel, closeAll, err := openClient(seconds)
	if err != nil {
		return err
	}
	defer closeAll()
	defer cancel()

	ref, err := client.ResolveChatRef(ctx, chatRef)
	if err != nil {
		return fmt.Errorf("解析频道失败: %w", err)
	}

	page, err := client.SearchMessages(ctx, telegram.SearchQuery{
		ChatID: ref.ID,
		Query:  query,
		Kind:   kind,
		Limit:  limit,
	})
	if err != nil {
		return fmt.Errorf("搜索失败: %w", err)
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
			ID:      h.Message.ID,
			Text:    h.Message.Text,
			Date:    h.Message.Date,
			Grouped: h.Message.GroupedID,
			Album:   album,
		})
	}

	payload := map[string]any{
		"chatId":    ref.ID,
		"chatTitle": ref.Title,
		"query":     query,
		"kind":      kind,
		"total":     page.Total,
		"scanned":   page.Scanned,
		"hasMore":   page.HasMore,
		"hits":      hits,
	}
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化结果失败: %w", err)
	}
	if outPath == "" {
		fmt.Println(string(body))
		return nil
	}
	if err := os.WriteFile(outPath, body, 0o644); err != nil {
		return fmt.Errorf("写结果失败: %w", err)
	}
	fmt.Printf("[tgsearch] %s | 命中 %d 条 | -> %s\n", ref.Title, len(hits), outPath)
	return nil
}

// runBatch 一次打开会话库，进程内并发跑多条搜索（jobs 路）。
func runBatch(reqPath string, jobs, defaultLimit, seconds int, outPath string) error {
	raw, err := os.ReadFile(reqPath)
	if err != nil {
		return fmt.Errorf("读请求文件失败: %w", err)
	}
	var reqs []batchReq
	if err := json.Unmarshal(raw, &reqs); err != nil {
		return fmt.Errorf("请求文件格式不对: %w", err)
	}
	if len(reqs) == 0 {
		return fmt.Errorf("请求文件里没有要搜的东西")
	}
	if jobs < 1 {
		jobs = 1
	}
	if jobs > 5 {
		jobs = 5
	}

	client, ctx, cancel, closeAll, err := openClient(seconds*len(reqs)/jobs + 30)
	if err != nil {
		return err
	}
	defer closeAll()
	defer cancel()

	out := make([]batchResult, len(reqs))
	sem := make(chan struct{}, jobs)
	var wg sync.WaitGroup
	var mu sync.Mutex
	refs := map[string]struct {
		id    int64
		title string
	}{}

	for i, req := range reqs {
		wg.Add(1)
		go func(idx int, req batchReq) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			res := batchResult{Chat: req.Chat, Query: req.Query}
			kind := req.Kind
			if kind == "" {
				kind = "all"
			}
			limit := req.Limit
			if limit <= 0 {
				limit = defaultLimit
			}

			// 同一个频道只解析一次（解析要发请求，重复解析纯属浪费）
			mu.Lock()
			ref, ok := refs[req.Chat]
			mu.Unlock()
			if !ok {
				got, err := client.ResolveChatRef(ctx, req.Chat)
				if err != nil {
					res.Error = fmt.Sprintf("解析频道失败: %v", err)
					out[idx] = res
					return
				}
				ref = struct {
					id    int64
					title string
				}{id: got.ID, title: got.Title}
				mu.Lock()
				refs[req.Chat] = ref
				mu.Unlock()
			}

			page, err := client.SearchMessages(ctx, telegram.SearchQuery{
				ChatID: ref.id,
				Query:  req.Query,
				Kind:   kind,
				Limit:  limit,
			})
			if err != nil {
				res.Error = fmt.Sprintf("搜索失败: %v", err)
				out[idx] = res
				return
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
					ID:      h.Message.ID,
					Text:    h.Message.Text,
					Date:    h.Message.Date,
					Grouped: h.Message.GroupedID,
					Album:   album,
				})
			}

			res.OK = true
			res.Page = map[string]any{
				"chatId":    ref.id,
				"chatTitle": ref.title,
				"query":     req.Query,
				"kind":      kind,
				"total":     page.Total,
				"scanned":   page.Scanned,
				"hasMore":   page.HasMore,
				"hits":      hits,
			}
			out[idx] = res
		}(i, req)
	}
	wg.Wait()

	body, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化结果失败: %w", err)
	}
	if outPath == "" {
		fmt.Println(string(body))
		return nil
	}
	if err := os.WriteFile(outPath, body, 0o644); err != nil {
		return fmt.Errorf("写结果失败: %w", err)
	}
	okCount := 0
	for _, r := range out {
		if r.OK {
			okCount++
		}
	}
	fmt.Printf("[tgsearch] 批量 %d 条，成功 %d 条，%d 路并发 -> %s\n", len(reqs), okCount, jobs, outPath)
	return nil
}

func main() {
	chat := flag.String("chat", "", "会话：t.me/xxx、@name 或数字 ID")
	query := flag.String("q", "", "关键词（空表示不按文本过滤，配合 -kind media 用）")
	kind := flag.String("kind", "all", "范围：all / media / photo / document")
	limit := flag.Int("limit", 100, "最多命中条数（最大 100）")
	seconds := flag.Int("timeout", 150, "超时秒数")
	out := flag.String("out", "", "输出 JSON 路径；留空打到标准输出")
	batch := flag.String("batch", "", "批量请求 JSON 路径（[{\"chat\":..,\"q\":..}]），给了就走批量模式")
	jobs := flag.Int("jobs", 2, "批量模式下同时搜几条（1-5）")
	flag.Parse()

	if *batch != "" {
		if err := runBatch(*batch, *jobs, *limit, *seconds, *out); err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 失败:", err)
			os.Exit(1)
		}
		return
	}
	if *chat == "" {
		fmt.Fprintln(os.Stderr, "[tgsearch] 必须给 -chat（或用 -batch）")
		os.Exit(2)
	}
	if err := run(*chat, *query, *kind, *limit, *seconds, *out); err != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch] 失败:", err)
		os.Exit(1)
	}
}
