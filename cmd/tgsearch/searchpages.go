package main

// searchpages.go：旧模式搜索的「多页合并」内核。
//
// 为什么单独成文件：翻页去重、跨页软失败、游标推进这三件事原来写死在 run()
// 的循环里，要测就得有真的 *telegram.Client（api 为 nil 时 SearchMessages 只会
// 返回 NOT_LOGGED_IN），等于测不了。抽成纯函数后，run() 只管开客户端与落盘，
// 测试用假 fetch 就能把口径钉住，全程不触网。
//
// 口径（改之前先读这段）：
//   - 跨页按「会话 + 消息 ID」去重：服务端在页边界会重复吐同一条。
//   - 第 1 页失败 → 整单失败（没有数据可返回）；第 2 页起失败 → 已拿到的照常返回，
//     失败只写 stderr（追更那种「先看第一页」的用法不能被后续页拖死）。
//   - hasMore=false 时 nextCursor 一律给空串：给一个能用的游标，调用方会以为还能翻。
//   - hasMore=true 但服务端没给游标（peer/offset 全 0、oldestId=0）时，按「翻不下去了」
//     处理：hasMore 置 false、游标置空。留着 true 只会让调用方反复拿同一个空游标。

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/pczx/telegram-downloader/internal/telegram"
)

// maxOldModePages 是旧模式一次最多翻几页：再大就变成「偷偷全量扫一遍」。
const maxOldModePages = 10

// clampOldModePages 把 -pages 收敛到 [1, maxOldModePages]；0（默认）表示一页。
func clampOldModePages(pages int) int {
	if pages <= 0 {
		return 1
	}
	if pages > maxOldModePages {
		return maxOldModePages
	}
	return pages
}

// formatChatCursor 是会话内搜索的游标：四段格式与全局游标一致，空游标给空串。
//
// 之所以复用四段：同一个 -cursor flag 两种模式共收，调用方不必判断格式。
// 会话内只用得到最后一段（offsetId），前三段填 0|chatId|chat。
func formatChatCursor(chatID int64, offsetID int) string {
	if chatID == 0 || offsetID <= 0 {
		return ""
	}
	return fmt.Sprintf("0|%d|chat|%d", chatID, offsetID)
}

// parseChatCursor 解析会话内游标，返回 offsetId。
//
// ok=false 表示「这串不是本会话的会话内游标」（拿全局游标或别的会话的游标来翻，
// 会把锚点带到不相干的消息 ID 上），调用方据此告警并忽略，从最新开始。
func parseChatCursor(s string, chatID int64) (int, bool) {
	cur := telegram.ParseSearchCursor(s)
	if cur.PeerKind != "chat" || cur.Rate != 0 || cur.PeerID != chatID || cur.OffsetID <= 0 {
		return 0, false
	}
	return cur.OffsetID, true
}

// pageFetch 取一页搜索结果；run() 传 client.SearchMessages，测试传假实现。
type pageFetch func(q telegram.SearchQuery) (telegram.SearchPage, error)

// pagedSearch 是多页合并后的结果。
type pagedSearch struct {
	hits    []outHit
	scanned int
	total   int
	pages   int
	more    bool
	next    string
	// softErr 是第 2 页及以后某页的失败：结果照常返回，失败写 stderr。
	softErr error
}

// searchPages 反复调 fetch，最多 maxPages 页，把结果合并成一份。
// 返回 error 只发生在第 1 页（以及游标自洽检查）上；其余失败见 softErr。
func searchPages(q telegram.SearchQuery, global bool, maxPages int, fetch pageFetch) (pagedSearch, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	res := pagedSearch{hits: make([]outHit, 0, limit)}
	seen := make(map[string]bool, limit)
	for p, n := 0, clampOldModePages(maxPages); p < n; p++ {
		page, err := fetch(q)
		if err != nil {
			if p == 0 {
				return res, fmt.Errorf("搜索失败: %w", err)
			}
			res.softErr = err
			return res, nil
		}
		res.pages++
		res.scanned += page.Scanned
		if page.Total > res.total {
			res.total = page.Total
		}
		res.more = page.HasMore
		for _, h := range page.Hits {
			key := strconv.FormatInt(h.ChatID, 10) + "|" + strconv.Itoa(h.Message.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			res.hits = append(res.hits, outHit{
				ID:           h.Message.ID,
				Text:         h.Message.Text,
				Date:         h.Message.Date,
				Grouped:      h.Message.GroupedID,
				Album:        albumOf(h),
				ChatID:       h.ChatID,
				ChatTitle:    h.ChatName,
				ChatUsername: h.ChatUsername,
				ChatKind:     h.ChatKind,
			})
		}
		if global {
			// 全局搜索的游标由服务端的 searchGlobal 状态给出：rate|peerId|peerKind|offsetId。
			if page.NextPeerID == 0 && page.NextOffsetID == 0 {
				res.more, res.next = false, ""
				return res, nil
			}
			q.OffsetRate, q.OffsetPeerID, q.OffsetPeerKind, q.OffsetID =
				page.NextRate, page.NextPeerID, page.NextPeerKind, page.NextOffsetID
			if !page.HasMore {
				res.next = ""
				return res, nil
			}
			res.next = telegram.FormatSearchCursor(telegram.SearchCursor{
				Rate: page.NextRate, PeerID: page.NextPeerID, PeerKind: page.NextPeerKind, OffsetID: page.NextOffsetID,
			})
			continue
		}
		// 会话内搜索：游标就是上一页最后一条命中的消息 ID。
		if page.OldestID == 0 {
			res.more, res.next = false, ""
			return res, nil
		}
		q.OffsetID = page.OldestID
		if !page.HasMore {
			res.next = ""
			return res, nil
		}
		res.next = formatChatCursor(q.ChatID, page.OldestID)
	}
	return res, nil
}

// albumOf 把命中自带相册展开成媒体列表；服务端没补相册时退回消息自身。
func albumOf(h telegram.SearchHit) []outMedia {
	album := make([]outMedia, 0, len(h.Album))
	for _, m := range h.Album {
		album = append(album, mediaOf(m))
	}
	if len(album) == 0 {
		album = append(album, mediaOf(h.Message))
	}
	return album
}

// parseCursorForOldMode 决定这次用什么起点：
//   - 全局模式：整串交给 ParseSearchCursor（rate/peer/offset 一起回填）；
//   - 会话内：只认本会话的会话内游标，其余忽略并回一句原因。
//
// 返回 warn 非空表示「游标没用上」，由调用方写 stderr。
func parseCursorForOldMode(cursor string, global bool, chatID int64) (q telegram.SearchQuery, warn string) {
	if strings.TrimSpace(cursor) == "" {
		return q, ""
	}
	if global {
		cur := telegram.ParseSearchCursor(cursor)
		if cur.Rate == 0 && cur.PeerID == 0 && cur.OffsetID == 0 {
			return q, fmt.Sprintf("游标 %q 解析不出全局翻页状态（应为 rate|peerId|peerKind|offsetId），忽略、从最新开始", cursor)
		}
		q.OffsetRate, q.OffsetPeerID, q.OffsetPeerKind, q.OffsetID = cur.Rate, cur.PeerID, cur.PeerKind, cur.OffsetID
		return q, ""
	}
	off, ok := parseChatCursor(cursor, chatID)
	if !ok {
		return q, fmt.Sprintf("游标 %q 不是本会话的会话内游标（应为 0|%d|chat|<offsetId>），忽略、从最新开始", cursor, chatID)
	}
	q.OffsetID = off
	return q, ""
}
