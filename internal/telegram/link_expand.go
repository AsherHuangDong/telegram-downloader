package telegram

// link_expand.go 把「文本清单线索」里的消息链接取回成真实资源。
//
// 为什么需要它：资源发现页的「线索」是被判定为文本清单/片单的消息，正文里是一串
// t.me 链接（点进去才是真正的文件）。这些链接此前只能看、只能复制——库里因此
// 「线索一大堆、剧集只有一个」，因为剧集只统计真实文件资源。
//
// 这里的做法与「在线搜索」完全同源：按链接定位会话 → 取那一条消息 → 用同一套
// pageEntryOf 转成 PageEntry → 同一套 IngestSearchPage 落库。所以线索展开出来的
// 剧集，与搜索/采集出来的剧集是同一份 resources/series，不另立一套。
//
// 边界（与红线对齐）：
//   - 取不回来的链接（不存在、无权限、不是频道消息、没有媒体）逐条记进 Failed，
//     绝不把它当成功，也不编一条假资源；
//   - 只收频道/超级群消息，与搜索口径一致（私聊/普通群不是资源来源）；
//   - 不写 access_hash 到库，peer 一律由 peers.Manager 现场解析。

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/searchindex"
)

// LinkFailure 是一条链接取不回来的原因（逐条上报，不吞）。
type LinkFailure struct {
	Link   string `json:"link"`
	Reason string `json:"reason"`
}

// LinkExpandResult 是一次「线索链接展开」的结果汇总。
type LinkExpandResult struct {
	// Links 参与处理的链接数（去重后）。
	Links int `json:"links"`
	// Fetched 成功取回消息条数。
	Fetched int `json:"fetched"`
	// Channels 涉及多少个频道。
	Channels int `json:"channels"`
	// Resources 落库后的资源行数（本批）。
	Resources int `json:"resources"`
	// Inserted 其中新增的资源行数（已在库里的是 0）。
	Inserted int `json:"inserted"`
	// Hints 其中判定为文本清单、写进 listing_hints 的条数。
	Hints int `json:"hints"`
	// Failed 取不回来的链接及原因。
	Failed []LinkFailure `json:"failed,omitempty"`
}

// Empty 表示一条都没取回来（界面据此提示，不能假装成功）。
func (r LinkExpandResult) Empty() bool { return r.Fetched == 0 }

// ExpandMessageLinks 按消息链接逐条取回并落库。
//
// logf 是过程日志出口（GUI 可传 nil）。
func (c *Client) ExpandMessageLinks(ctx context.Context, st *searchindex.Store,
	links []string, logf func(format string, args ...any)) (LinkExpandResult, error) {

	if st == nil {
		return LinkExpandResult{}, fmt.Errorf("索引库未打开")
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	manager := c.Peers(ctx)
	if manager == nil {
		return LinkExpandResult{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	out := LinkExpandResult{}
	entriesOf := map[int64][]searchindex.PageEntry{}
	titles := map[int64]string{}
	seen := make(map[string]bool, len(links))

	for _, raw := range links {
		raw = strings.TrimSpace(raw)
		if raw == "" || seen[raw] {
			continue
		}
		seen[raw] = true
		out.Links++

		fail := func(reason string) {
			out.Failed = append(out.Failed, LinkFailure{Link: raw, Reason: reason})
			logf("线索链接跳过 %s：%s", raw, reason)
		}

		link, err := ParseMessageLink(raw)
		if err != nil {
			fail("不是消息链接：" + err.Error())
			continue
		}
		peer, err := c.peerOfLink(ctx, manager, link)
		if err != nil {
			fail(err.Error())
			continue
		}
		inputPeer, err := resolvePeer(ctx, manager, peer.ID())
		if err != nil {
			fail("定位会话失败：" + err.Error())
			continue
		}
		msg, err := c.rawMessage(ctx, inputPeer, link.MessageID)
		if err != nil {
			fail("取消息失败：" + err.Error())
			continue
		}
		// 与搜索同一口径：只有 PeerChannel（频道/超级群）是资源来源。
		if _, ok := msg.PeerID.(*tg.PeerChannel); !ok {
			fail("不是频道消息（私聊/普通群不参与资源）")
			continue
		}

		entry := pageEntryOf(msg)
		entry.ChatID = PeerFullID(msg.PeerID)
		if entry.ChatID == 0 {
			entry.ChatID = peer.ID()
		}
		entriesOf[entry.ChatID] = append(entriesOf[entry.ChatID], entry)
		if name := peer.VisibleName(); name != "" {
			titles[entry.ChatID] = name
		}
		out.Fetched++
	}

	if out.Fetched == 0 {
		return out, nil
	}

	crawler := searchindex.NewCrawler(st, nil, nil)
	crawler.SetTaskID(fmt.Sprintf("hint-expand-%d", time.Now().UnixNano()))

	for chatID, entries := range entriesOf {
		ref := ""
		if chatID != 0 {
			ref = fmt.Sprintf("t.me/c/%d", -chatID-channelFullIDBase)
		}
		sourceID, _, uerr := st.UpsertSource(ctx, searchindex.SourceChannel{
			Kind:         searchindex.SourceSearch,
			Ref:          ref,
			ChatID:       chatID,
			Title:        titles[chatID],
			ChatKind:     "channel",
			Enabled:      true,
			AccessStatus: searchindex.AccessReadable,
			CrawlMode:    "head",
			CrawlPages:   5,
		})
		if uerr != nil {
			logf("登记频道 %d 失败：%v", chatID, uerr)
			for _, e := range entries {
				out.Failed = append(out.Failed, LinkFailure{
					Link: fmt.Sprintf("chat:%d/msg:%d", chatID, e.MessageID), Reason: "登记频道失败：" + uerr.Error(),
				})
			}
			continue
		}
		res, werr := crawler.IngestSearchPage(ctx, sourceID, entries)
		if werr != nil {
			logf("频道 %d 落库失败：%v", chatID, werr)
			for _, e := range entries {
				out.Failed = append(out.Failed, LinkFailure{
					Link: fmt.Sprintf("chat:%d/msg:%d", chatID, e.MessageID), Reason: "落库失败：" + werr.Error(),
				})
			}
			continue
		}
		out.Resources += res.Resources
		out.Inserted += res.Inserted
		out.Hints += res.Hints
		out.Channels++
	}
	return out, nil
}
