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
			Inserted:   res.Inserted,
			Hints:      res.Hints,
			NextCursor: res.NextCursor,
			HasMore:    res.HasMore,
			ElapsedMs:  res.ElapsedMs,
			// 一条消息都没拿到：基本都是频率限制或关键词太窄，界面提示稍后再试。
			Throttled: res.Scanned == 0,
		}, nil
	}
}

// newHintExpander 返回「把线索里的消息链接取回并落库」的实现。
//
// 与在线搜索同一套落库路径（internal/telegram.ExpandMessageLinks →
// searchindex.IngestSearchPage），所以线索展开出来的剧集与搜索出来的同源。
func newHintExpander(client *telegram.Client) service.HintExpandFunc {
	return func(ctx context.Context, indexPath string, links []string) (service.HintExpandReport, error) {
		st, err := searchindex.Open(indexPath)
		if err != nil {
			return service.HintExpandReport{}, fmt.Errorf("打开索引库失败: %w", err)
		}
		defer func() { _ = st.Close() }()

		res, serr := client.ExpandMessageLinks(ctx, st, links, nil)
		if serr != nil {
			return service.HintExpandReport{}, serr
		}
		out := service.HintExpandReport{
			Links:     res.Links,
			Fetched:   res.Fetched,
			Channels:  res.Channels,
			Resources: res.Resources,
			Inserted:  res.Inserted,
			Hints:     res.Hints,
		}
		for _, f := range res.Failed {
			out.Failed = append(out.Failed, service.HintLinkFailure{Link: f.Link, Reason: f.Reason})
		}
		return out, nil
	}
}
