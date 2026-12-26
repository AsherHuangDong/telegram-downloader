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
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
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

func run(chatRef, query, kind string, limit, seconds int, outPath string) error {
	cfg, err := appcfg.Load()
	if err != nil {
		return fmt.Errorf("配置加载失败: %w", err)
	}
	if err := os.MkdirAll(cfg.SessionDir(), 0o755); err != nil {
		return fmt.Errorf("建 session 目录失败: %w", err)
	}
	kv, err := store.OpenKV(cfg.SessionDir() + "/kv.db")
	if err != nil {
		return fmt.Errorf("打开会话存储失败: %w", err)
	}
	defer func() { _ = kv.Close() }()

	client := telegram.New(cfg, kv)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	defer cancel()

	if err := client.Connect(ctx); err != nil {
		return fmt.Errorf("连接 Telegram 失败: %w", err)
	}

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

func main() {
	chat := flag.String("chat", "", "会话：t.me/xxx、@name 或数字 ID")
	query := flag.String("q", "", "关键词（空表示不按文本过滤，配合 -kind media 用）")
	kind := flag.String("kind", "all", "范围：all / media / photo / document")
	limit := flag.Int("limit", 100, "最多命中条数（最大 100）")
	seconds := flag.Int("timeout", 150, "超时秒数")
	out := flag.String("out", "", "输出 JSON 路径；留空打到标准输出")
	flag.Parse()

	if *chat == "" {
		fmt.Fprintln(os.Stderr, "[tgsearch] 必须给 -chat")
		os.Exit(2)
	}
	if err := run(*chat, *query, *kind, *limit, *seconds, *out); err != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch] 失败:", err)
		os.Exit(1)
	}
}
