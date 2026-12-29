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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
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
	// 命中所属会话。`-global`（跨会话）搜索时调用方要靠它决定从哪个会话下载；
	// 单会话搜索也照填，形状保持一致。
	ChatID       int64  `json:"chatId,omitempty"`
	ChatTitle    string `json:"chatTitle,omitempty"`
	ChatUsername string `json:"chatUsername,omitempty"`
	ChatKind     string `json:"chatKind,omitempty"`
}

// isGlobalChat 判断这次是不是「不指定会话，跨全部会话搜」。
// 空串与 "0" 都算；追更清单里没填频道的条目就是这么问的。
func isGlobalChat(ref string) bool {
	s := strings.TrimSpace(ref)
	return s == "" || s == "0"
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

// isLockTimeout 判断是不是"会话库被别的进程独占"。
// bbolt 打开失败时只会给出 "open bolt: timeout"，这里按文案识别，
// 避免把真正的「文件损坏/无权限」也当成占用去做快照。
func isLockTimeout(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "open bolt") && strings.Contains(s, "timeout")
}

// copyFile 复制一份文件（会话库被占用时用它的快照）。
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// fileHash 算文件 SHA-256，用来判断「两次复制拿到的是不是同一个字节快照」。
func fileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// verifySnapshot 打开副本并真的遍历一遍全部 key。
//
// bbolt 抓半截文件有时仍能打开，但读某个 key 会报错甚至 panic，
// 所以必须真读一遍才算可用。panic 也在这里接住，当成「这份快照不能用」。
func verifySnapshot(dst string) (*store.KV, int, error) {
	kv, err := store.OpenKV(dst)
	if err != nil {
		return nil, 0, err
	}
	count := 0
	verifyPanic := ""
	func() {
		defer func() {
			if r := recover(); r != nil {
				verifyPanic = fmt.Sprint(r)
			}
		}()
		count, err = kv.Verify()
	}()
	if verifyPanic != "" {
		_ = kv.Close()
		return nil, 0, fmt.Errorf("快照读取 panic: %s", verifyPanic)
	}
	if err != nil {
		_ = kv.Close()
		return nil, count, err
	}
	return kv, count, nil
}

// snapshotKV 复制一份会话库再打开。
//
// 背景：session/kv.db 是 bbolt，独占文件锁。下载器（GUI）开着的时候，
// tgsearch 这个进程无论只读还是读写都会卡在 bolt.Open 上直到超时，
// 于是追更整批报「打开会话存储失败: open bolt: timeout」。
// 文件本身是可以读的，所以这里复制一份到临时目录单独打开：
// 原库一个字节都不动，下载器不受影响，追更也能继续跑。
//
// 一致性：直接拷 bbolt 文件不是事务级快照，理论上有两种残缺：
//  1. 拷到一半原库正在提交，meta 页指向还没落盘的页 → 打开就报错；
//  2. 文件结构完整但读某些 key 时才炸 → 打开能过，用的时候才崩。
//
// 所以这里做两道校验，任何一道不过就重拷：
//
//	· 间隔 120ms 连拷两次，两次 SHA-256 必须完全一致（说明这一瞬间库没在写）；
//	· 打开副本后遍历全部 key（`KV.Verify`），真要读不出来就判不合格。
//
// 最多试 4 轮，仍拿不到就照实报错，绝不把坏副本当成功。
func snapshotKV(path string) (*store.KV, func(), error) {
	var lastErr error
	for attempt := 1; attempt <= 4; attempt++ {
		dir, err := os.MkdirTemp("", "tgsearch-kv-")
		if err != nil {
			return nil, nil, fmt.Errorf("建临时目录失败: %w", err)
		}
		dst := filepath.Join(dir, "kv.db")

		// 第一道：连拷两次，字节一致才算抓稳
		stable := false
		for hop := 0; hop < 3 && !stable; hop++ {
			if err = copyFile(path, dst); err != nil {
				break
			}
			first, herr := fileHash(dst)
			if herr != nil {
				err = herr
				break
			}
			time.Sleep(120 * time.Millisecond)
			if err = copyFile(path, dst); err != nil {
				break
			}
			second, herr := fileHash(dst)
			if herr != nil {
				err = herr
				break
			}
			stable = first == second
		}
		if err != nil {
			os.RemoveAll(dir)
			return nil, nil, fmt.Errorf("复制会话库失败: %w", err)
		}
		if !stable {
			os.RemoveAll(dir)
			lastErr = fmt.Errorf("会话库一直在写，两次复制对不上")
			time.Sleep(time.Duration(attempt) * 150 * time.Millisecond)
			continue
		}

		// 第二道：真的打开并遍历一遍
		kv, keys, verr := verifySnapshot(dst)
		if verr != nil {
			os.RemoveAll(dir)
			lastErr = verr
			time.Sleep(time.Duration(attempt) * 150 * time.Millisecond)
			continue
		}
		fmt.Fprintf(os.Stderr, "[tgsearch] 会话库被其它进程占用，改用只读快照继续（%d 个键，无需关闭下载器）\n", keys)
		return kv, func() { os.RemoveAll(dir) }, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("原因未知")
	}
	return nil, nil, fmt.Errorf("拿不到可用的会话库快照（最后一次: %v）", lastErr)
}

// openKV 打开会话库；被别的进程占着就退化成快照。
func openKV(path string) (*store.KV, func(), error) {
	// 先用短超时试锁：被占用时立刻知道，不用先干等 5 秒
	kv, err := store.OpenKVWithTimeout(path, 250*time.Millisecond)
	if err == nil {
		return kv, nil, nil
	}
	if !isLockTimeout(err) {
		return nil, nil, err
	}
	return snapshotKV(path)
}

// openClient 拉开会话库并连上 Telegram。
func openClient(seconds int) (*telegram.Client, context.Context, context.CancelFunc, func(), error) {
	cfg, err := appcfg.Load()
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("配置加载失败: %w", err)
	}
	if err := os.MkdirAll(cfg.SessionDir(), 0o755); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("建 session 目录失败: %w", err)
	}
	kv, cleanSnapshot, err := openKV(cfg.SessionDir() + "/kv.db")
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("打开会话存储失败: %w", err)
	}
	client := telegram.New(cfg, kv)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	if err := client.Connect(ctx); err != nil {
		cancel()
		_ = kv.Close()
		if cleanSnapshot != nil {
			cleanSnapshot()
		}
		return nil, nil, nil, nil, fmt.Errorf("连接 Telegram 失败: %w", err)
	}
	closeAll := func() {
		cancel()
		_ = kv.Close()
		if cleanSnapshot != nil {
			cleanSnapshot()
		}
	}
	return client, ctx, cancel, closeAll, nil
}

func run(chatRef, query, kind string, limit, seconds int, outPath string) error {
	// 优先直连下载器进程内的只读接口：不碰会话库，也没有快照窗口期。
	if dc, derr := newDirect(directMode); derr == nil {
		start := time.Now()
		body, err := dc.search(context.Background(), searchReq{Chat: chatRef, Query: query, Kind: kind, Limit: limit})
		if err == nil {
			var brief struct {
				ChatTitle string            `json:"chatTitle"`
				Hits      []json.RawMessage `json:"hits"`
			}
			_ = json.Unmarshal(body, &brief)
			if err := writeResult(body, outPath); err != nil {
				return err
			}
			where := outPath
			if where == "" {
				where = "标准输出"
			}
			fmt.Printf("[tgsearch] 直连 %s | 命中 %d 条 | -> %s（%s）\n",
				brief.ChatTitle, len(brief.Hits), where, time.Since(start).Round(time.Millisecond))
			return nil
		}
		if strings.EqualFold(directMode, "on") {
			return fmt.Errorf("直连失败: %w", err)
		}
		fmt.Fprintln(os.Stderr, "[tgsearch] 直连失败，回落本地会话库:", err)
	} else if strings.EqualFold(directMode, "on") {
		return derr
	} else if strings.EqualFold(directMode, "auto") && !silentDirectMiss(derr) {
		fmt.Fprintln(os.Stderr, "[tgsearch] 未直连，走本地会话库:", derr)
	}

	client, ctx, cancel, closeAll, err := openClient(seconds)
	if err != nil {
		return err
	}
	defer closeAll()
	defer cancel()

	global := isGlobalChat(chatRef)
	chatID, chatTitle := int64(0), "全部会话"
	if !global {
		ref, err := client.ResolveChatRef(ctx, chatRef)
		if err != nil {
			return fmt.Errorf("解析频道失败: %w", err)
		}
		chatID, chatTitle = ref.ID, ref.Title
	}

	page, err := client.SearchMessages(ctx, telegram.SearchQuery{
		ChatID: chatID,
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

	payload := map[string]any{
		"chatId":    chatID,
		"chatTitle": chatTitle,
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
	fmt.Printf("[tgsearch] %s | 命中 %d 条 | -> %s\n", chatTitle, len(hits), outPath)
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

	// 优先直连：一次批量就是一次 HTTP 往返，不用复制会话库。
	if dc, derr := newDirect(directMode); derr == nil {
		start := time.Now()
		raw, err := dc.batch(context.Background(), reqs)
		if err == nil {
			if err := writeResult(raw, outPath); err != nil {
				return err
			}
			var items []struct {
				OK bool `json:"ok"`
			}
			_ = json.Unmarshal(raw, &items)
			okCount := 0
			for _, item := range items {
				if item.OK {
					okCount++
				}
			}
			where := outPath
			if where == "" {
				where = "标准输出"
			}
			fmt.Printf("[tgsearch] 直连 批量 %d 条，成功 %d 条 -> %s（%s）\n",
				len(reqs), okCount, where, time.Since(start).Round(time.Millisecond))
			return nil
		}
		if strings.EqualFold(directMode, "on") {
			return fmt.Errorf("直连失败: %w", err)
		}
		fmt.Fprintln(os.Stderr, "[tgsearch] 直连失败，回落本地会话库:", err)
	} else if strings.EqualFold(directMode, "on") {
		return derr
	} else if strings.EqualFold(directMode, "auto") && !silentDirectMiss(derr) {
		fmt.Fprintln(os.Stderr, "[tgsearch] 未直连，走本地会话库:", derr)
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

			// 同一个频道只解析一次（解析要发请求，重复解析纯属浪费）；
			// chat 留空 = 跨全部会话搜，不需要解析。
			mu.Lock()
			ref, ok := refs[req.Chat]
			mu.Unlock()
			if !ok {
				if isGlobalChat(req.Chat) {
					ref = struct {
						id    int64
						title string
					}{id: 0, title: "全部会话"}
				} else {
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
				}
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
	direct := flag.String("direct", "auto", "直连下载器的只读接口：auto（能连就连，失败回落本地）/ on（必须直连）/ off（始终本地）")
	global := flag.Bool("global", false, "不指定会话：在账号能访问的全部会话里搜（messages.searchGlobal），每条命中自带 chatId/chatTitle")
	flag.Parse()
	directMode = *direct

	if *batch != "" {
		if err := runBatch(*batch, *jobs, *limit, *seconds, *out); err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 失败:", err)
			os.Exit(1)
		}
		return
	}
	if *chat == "" && !*global {
		// 没给 -chat 也没给 -global：以前直接报错退出。现在改成跨会话搜，
		// 因为追更清单允许「不填频道」，但必须提示一句，免得用户以为是单频道结果。
		fmt.Fprintln(os.Stderr, "[tgsearch] 没给 -chat，按 -global 处理：在全部会话里搜")
	}
	if err := run(*chat, *query, *kind, *limit, *seconds, *out); err != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch] 失败:", err)
		os.Exit(1)
	}
}
