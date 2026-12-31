package main

// searchcmd.go 是 Phase E「真搜索」的命令行入口（-mode resources -action search）。
//
// 用户诉求原文：「已加入频道的搜索和搜索频道的搜索统一的资源，也就是要进行实际的搜索，
// 而且搜索频道还可以翻页」。此前 -action crawl 只有「按频道全量翻历史」，一个搜索请求
// 都没发过；这个文件补的就是那两条真搜索腿。
//
// 两条腿的实现（GlobalPage / PeerPage / JoinedChannels）与落库都在
// internal/telegram.ResourceSearch 里，GUI 的「在线搜索」按钮调用的是同一个函数——
// 命令行和界面走同一份代码，不会出现「命令行能搜、界面搜不到」的分叉。
//
// 分层纪律与 crawl 一致：本文件不写 INSERT/UPDATE，所有写库走 internal/searchindex。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pczx/telegram-downloader/internal/telegram"
)

// searchChannelOut 是本次搜索里一个频道的落库结果。
type searchChannelOut struct {
	ChatID    int64  `json:"chatId"`
	Title     string `json:"title"`
	Username  string `json:"username,omitempty"`
	SourceID  string `json:"sourceId"`
	Kind      string `json:"kind"`
	Scanned   int    `json:"scanned"`
	Resources int    `json:"resources"`
	Inserted  int    `json:"inserted"`
	Updated   int    `json:"updated"`
	Pages     int    `json:"pages"`
	HasMore   bool   `json:"hasMore"`
	Error     string `json:"error,omitempty"`
}

// searchOut 是 -action search 的输出。
type searchOut struct {
	Query     string             `json:"query"`
	Scope     string             `json:"scope"`
	Pages     int                `json:"pages"`
	Channels  []searchChannelOut `json:"channels"`
	Scanned   int                `json:"scanned"`
	Resources int                `json:"resources"`
	Hints     int                `json:"hints"`
	// NextCursor 是 channels 腿的下一页游标：把它原样传给下一次 -cursor 就能续翻。
	NextCursor string `json:"nextCursor,omitempty"`
	HasMore    bool   `json:"hasMore"`
	ElapsedMs  int64  `json:"elapsedMs"`
}

// runSearch 执行一次真搜索。
func runSearch(ctx context.Context, f resFlags) int {
	opts := telegram.ResourceSearchOptions{
		Query:      strings.TrimSpace(f.query),
		Scope:      f.scope,
		Pages:      f.pages,
		Limit:      f.limit,
		MaxChats:   f.maxChats,
		PerChannel: f.perChannel,
		Cursor:     telegram.ParseSearchCursor(f.cursor),
	}.Normalize()
	if err := opts.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch]", err)
		return exitFail
	}

	if strings.TrimSpace(f.dbPath) != "" && strings.TrimSpace(f.sessionDir) == "" {
		fmt.Fprintln(os.Stderr, "[tgsearch] 给了 -db 时必须同时给 -session-dir")
		return exitFail
	}

	st, _, err := openIndexStore(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch] 打开索引库失败:", err)
		return exitFail
	}
	defer st.Close()

	client, connCtx, cleanup, code := openSessionClient(ctx, f)
	if code != exitOK {
		return code
	}
	defer cleanup()

	started := time.Now()
	res, serr := client.ResourceSearch(connCtx, st, opts, func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "[tgsearch] "+format+"\n", args...)
	})
	if serr != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch] 搜索失败:", serr)
		return exitFail
	}

	out := searchOut{
		Query:      res.Query,
		Scope:      res.Scope,
		Pages:      res.Pages,
		Scanned:    res.Scanned,
		Resources:  res.Resources,
		Hints:      res.Hints,
		NextCursor: res.NextCursor,
		HasMore:    res.HasMore,
		ElapsedMs:  time.Since(started).Milliseconds(),
	}
	for _, ch := range res.Channels {
		out.Channels = append(out.Channels, searchChannelOut{
			ChatID:    ch.ChatID,
			Title:     ch.Title,
			Username:  ch.Username,
			SourceID:  ch.SourceID,
			Kind:      ch.Kind,
			Scanned:   ch.Scanned,
			Resources: ch.Resources,
			Inserted:  ch.Inserted,
			Updated:   ch.Updated,
			Pages:     ch.Pages,
			HasMore:   ch.HasMore,
			Error:     ch.Error,
		})
	}

	if err := emitJSON(out, f.out); err != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch] 写结果失败:", err)
		return exitFail
	}
	fmt.Fprintf(os.Stderr, "[tgsearch] 搜索「%s」：%d 个频道 / %d 条消息 / 新增资源 %d / 线索 %d / %d ms\n",
		out.Query, len(out.Channels), out.Scanned, out.Resources, out.Hints, out.ElapsedMs)
	if out.NextCursor != "" {
		fmt.Fprintf(os.Stderr, "[tgsearch] 还有下一页，续翻：-cursor '%s'\n", out.NextCursor)
	}
	return exitOK
}

// openSessionClient 做完会话库的三道校验后连上 Telegram。
//
// 三道校验（与 crawl 完全一致，缺一不可）：
//  1. -db 给了就必须同时给 -session-dir（否则会碰 %APPDATA%）；
//  2. kv.db 必须已经存在（bbolt 的 Open 会创建文件，路径写错会悄悄建出空库）；
//  3. 库内必须已有 auth key（没有就提示先登录，一次连接都不建）。
//
// 返回的 cleanup 必须由调用方 defer；code != exitOK 表示原因已打印，直接返回它。
func openSessionClient(ctx context.Context, f resFlags) (*telegram.Client, context.Context, func(), int) {
	noop := func() {}
	sessionDir := sessionDirOf(f)
	if sessionDir == "" {
		fmt.Fprintln(os.Stderr, "[tgsearch] 拿不到会话库目录（-session-dir 为空）")
		return nil, ctx, noop, exitFail
	}
	kvPath := filepath.Join(sessionDir, "kv.db")
	if _, statErr := os.Stat(kvPath); statErr != nil {
		if os.IsNotExist(statErr) {
			fmt.Fprintf(os.Stderr, "[tgsearch] 会话库不存在：%s\n", kvPath)
		} else {
			fmt.Fprintf(os.Stderr, "[tgsearch] 读会话库失败：%v\n", statErr)
		}
		return nil, ctx, noop, exitFail
	}

	kv, err := openKVWithRetry(kvPath, 3)
	if err != nil {
		if isLockTimeout(err) {
			fmt.Fprintln(os.Stderr, "[tgsearch] kv.db LOCKED（GUI 正在运行）")
			return nil, ctx, noop, exitKvLocked
		}
		fmt.Fprintln(os.Stderr, "[tgsearch] 打开会话库失败:", err)
		return nil, ctx, noop, exitFail
	}

	hasKey, keyErr := kvHasAuthKey(ctx, kv)
	if keyErr != nil || !hasKey {
		_ = kv.Close()
		if keyErr != nil {
			fmt.Fprintf(os.Stderr, "[tgsearch] 读取会话库 auth key 失败：%v\n", keyErr)
		} else {
			fmt.Fprintln(os.Stderr, "[tgsearch] 会话库内没有 auth key：请先用 GUI 登录")
		}
		return nil, ctx, noop, exitFail
	}

	cfg, err := resourcesConfig(f)
	if err != nil {
		_ = kv.Close()
		fmt.Fprintln(os.Stderr, "[tgsearch] 配置加载失败:", err)
		return nil, ctx, noop, exitFail
	}

	client := newCrawlClient(cfg, kv)
	timeout := f.timeout
	if timeout <= 0 {
		timeout = 150
	}
	connCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	if err := client.Connect(connCtx); err != nil {
		cancel()
		_ = kv.Close()
		fmt.Fprintln(os.Stderr, "[tgsearch] 连接 Telegram 失败:", err)
		return nil, ctx, noop, exitFail
	}
	cleanup := func() {
		client.Disconnect()
		_ = kv.Close()
		cancel()
	}
	return client, connCtx, cleanup, exitOK
}
