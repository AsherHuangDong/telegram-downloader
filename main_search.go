package main

// main_search.go 把「在线搜索」接到资源发现页：界面点搜索 → 真发 Telegram 搜索请求
// → 结果写进同一份索引库（已加入频道与搜到的频道按 chat_id / DocumentID 归并）。
//
// 这里只做接线：打开可写索引库、调用 internal/telegram.ResourceSearch、把结果折成
// service 的摘要结构。搜索腿的实现与落库都在 telegram/searchindex 里，命令行
// （tgsearch -action search）调的是同一个函数，不会出现两套行为。

import (
	"context"
	"fmt"

	"github.com/pczx/telegram-downloader/internal/searchindex"
	"github.com/pczx/telegram-downloader/internal/service"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// newResourceSearcher 返回资源发现页「在线搜索」的实现。
//
// client 未登录/未连接时，ResourceSearch 会在第一次 RPC 上失败并把原因带回来，
// 界面按普通错误提示，不会留下半截数据。
func newResourceSearcher(client *telegram.Client) service.ResourceSearchFunc {
	return func(ctx context.Context, indexPath string, req service.ResourceSearchRequest) (service.ResourceSearchReport, error) {
		st, err := searchindex.Open(indexPath)
		if err != nil {
			return service.ResourceSearchReport{}, fmt.Errorf("打开索引库失败: %w", err)
		}
		defer func() { _ = st.Close() }()

		res, serr := client.ResourceSearch(ctx, st, telegram.ResourceSearchOptions{
			Query:  req.Query,
			Scope:  req.Scope,
			Pages:  req.Pages,
			Cursor: telegram.ParseSearchCursor(req.Cursor),
		}, nil)
		if serr != nil {
			return service.ResourceSearchReport{}, serr
		}
		return service.ResourceSearchReport{
			Query:      res.Query,
			Scope:      res.Scope,
			Pages:      res.Pages,
			Channels:   len(res.Channels),
			Scanned:    res.Scanned,
			Resources:  res.Resources,
			Hints:      res.Hints,
			NextCursor: res.NextCursor,
			HasMore:    res.HasMore,
			ElapsedMs:  res.ElapsedMs,
			// 一条消息都没拿到：基本都是频率限制或关键词太窄，界面提示稍后再试。
			Throttled: res.Scanned == 0,
		}, nil
	}
}
