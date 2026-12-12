package telegram

import (
	"context"
	"strconv"
	"strings"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// SearchQuery 是搜索参数。
//
// ChatID 为 0 表示「在当前账号能访问的全部会话里搜」（走 messages.searchGlobal），
// 否则只搜这个会话（走 messages.search）。
type SearchQuery struct {
	// ChatID 目标会话 ID；0 表示全局搜索。
	ChatID int64 `json:"chatId"`
	// Query 关键词；空字符串表示不限文本（只按媒体过滤时用）。
	Query string `json:"query"`
	// OnlyMedia 只返回带媒体的消息。
	OnlyMedia bool `json:"onlyMedia"`
	// Limit 返回条数上限，<=0 时使用默认值 50，最大 100。
	Limit int `json:"limit"`
	// OffsetID 会话内翻页游标：上一页最旧一条消息的 ID。
	OffsetID int `json:"offsetId"`
	// OffsetRate 全局搜索的翻页游标：上一次返回的 nextRate。
	OffsetRate int `json:"offsetRate"`
	// OffsetPeerID 全局搜索的翻页游标：上一次最后一条命中的会话 ID。
	OffsetPeerID int64 `json:"offsetPeerId"`
}

// SearchHit 是一条搜索命中。
type SearchHit struct {
	// ChatID 命中所属会话 ID。
	ChatID int64 `json:"chatId"`
	// ChatName 会话显示名。
	ChatName string `json:"chatName"`
	// Message 命中的消息。
	Message Message `json:"message"`
}

// SearchPage 是一页搜索结果。
type SearchPage struct {
	// Hits 命中列表（服务端顺序，新的在前）。
	Hits []SearchHit `json:"hits"`
	// HasMore 是否还有下一页。
	HasMore bool `json:"hasMore"`
	// OldestID 会话内搜索的下一页游标。
	OldestID int `json:"oldestId"`
	// NextRate 全局搜索的下一页游标。
	NextRate int `json:"nextRate"`
	// NextPeerID 全局搜索的下一页游标。
	NextPeerID int64 `json:"nextPeerId"`
	// NextOffsetID 全局搜索的下一页游标。
	NextOffsetID int `json:"nextOffsetId"`
	// Scanned 服务端本页实际返回的原始条数（用于解释过滤后变少）。
	Scanned int `json:"scanned"`
}

// fillRounds 是「过滤后一页为空就继续往后翻」的最大次数。
// 关键词命中很多纯文本、而用户勾了「仅看媒体」时，需要多翻几页才有内容。
const fillRounds = 4

// SearchMessages 搜索消息。ChatID 为 0 时全局搜索，否则只搜指定会话。
func (c *Client) SearchMessages(ctx context.Context, q SearchQuery) (SearchPage, error) {
	api := c.API()
	if api == nil {
		return SearchPage{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	manager := c.Peers(ctx)
	if manager == nil {
		return SearchPage{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}

	keyword := strings.TrimSpace(q.Query)
	if keyword == "" && !q.OnlyMedia {
		return SearchPage{}, apperr.New(apperr.CodeInvalidArgument,
			"请输入搜索关键词，或勾选「仅看媒体」按类型搜索")
	}

	var page SearchPage
	var err error
	if q.ChatID == 0 {
		page, err = c.searchGlobal(ctx, manager, keyword, q, limit)
	} else {
		page, err = c.searchInChat(ctx, manager, keyword, q, limit)
	}
	if err != nil {
		return page, err
	}

	// 兜底：查询形如「#标签」但一条都没命中时，去掉 # 再搜一次。
	// 服务端对带 # 的查询偶有只按纯文本匹配的情况，这一步让点标签一定能出结果。
	if len(page.Hits) == 0 && strings.HasPrefix(keyword, "#") {
		alt := strings.TrimPrefix(keyword, "#")
		if alt != "" {
			altQuery := q
			altQuery.Query = alt
			var altPage SearchPage
			var altErr error
			if q.ChatID == 0 {
				altPage, altErr = c.searchGlobal(ctx, manager, alt, altQuery, limit)
			} else {
				altPage, altErr = c.searchInChat(ctx, manager, alt, altQuery, limit)
			}
			if altErr == nil {
				return altPage, nil
			}
		}
	}
	return page, nil
}

// searchInChat 在单个会话里搜索。
func (c *Client) searchInChat(ctx context.Context, manager *peers.Manager,
	keyword string, q SearchQuery, limit int) (SearchPage, error) {

	api := c.API()
	inputPeer, err := resolvePeer(ctx, manager, q.ChatID)
	if err != nil {
		return SearchPage{}, err
	}

	chatName := "会话 " + strconv.FormatInt(q.ChatID, 10)
	if p, perr := manager.FromInputPeer(ctx, inputPeer); perr == nil {
		if name := p.VisibleName(); name != "" {
			chatName = name
		}
	}

	page := SearchPage{Hits: make([]SearchHit, 0, limit)}
	cursor := q.OffsetID
	hasMore := false

	for round := 0; round < fillRounds; round++ {
		result, err := api.MessagesSearch(ctx, &tg.MessagesSearchRequest{
			Peer:     inputPeer,
			Q:        keyword,
			Filter:   &tg.InputMessagesFilterEmpty{},
			OffsetID: cursor,
			Limit:    limit,
		})
		if err != nil {
			return SearchPage{}, apperr.Wrap(apperr.CodeNetwork, "搜索消息失败", err)
		}

		raw, _, _ := splitMessages(result)
		page.Scanned += len(raw)

		lastID := 0
		for _, item := range raw {
			msg, ok := item.(*tg.Message)
			if !ok {
				continue
			}
			lastID = msg.ID
			view, ok := messageView(msg)
			if !ok {
				continue
			}
			if q.OnlyMedia && !view.HasMedia {
				continue
			}
			page.Hits = append(page.Hits, SearchHit{ChatID: q.ChatID, ChatName: chatName, Message: view})
		}

		hasMore = len(raw) >= limit && lastID > 0
		if lastID > 0 {
			cursor = lastID
		}
		if len(page.Hits) > 0 || !hasMore {
			break
		}
	}

	page.OldestID = cursor
	page.HasMore = hasMore
	return page, nil
}

// searchGlobal 在全部会话里搜索。
func (c *Client) searchGlobal(ctx context.Context, manager *peers.Manager,
	keyword string, q SearchQuery, limit int) (SearchPage, error) {

	api := c.API()

	page := SearchPage{Hits: make([]SearchHit, 0, limit)}
	offsetRate := q.OffsetRate
	offsetPeer := tg.InputPeerClass(&tg.InputPeerEmpty{})
	if q.OffsetPeerID != 0 {
		if peer, err := resolvePeer(ctx, manager, q.OffsetPeerID); err == nil {
			offsetPeer = peer
		}
	}
	offsetID := q.OffsetID

	nextRate := 0
	nextPeerID := int64(0)
	nextOffsetID := 0
	hasMore := false

	for round := 0; round < fillRounds; round++ {
		result, err := api.MessagesSearchGlobal(ctx, &tg.MessagesSearchGlobalRequest{
			Q:          keyword,
			Filter:     &tg.InputMessagesFilterEmpty{},
			OffsetRate: offsetRate,
			OffsetPeer: offsetPeer,
			OffsetID:   offsetID,
			Limit:      limit,
		})
		if err != nil {
			return SearchPage{}, apperr.Wrap(apperr.CodeNetwork, "全局搜索消息失败", err)
		}

		raw, chats, users := splitMessages(result)
		page.Scanned += len(raw)
		titles := chatTitles(chats, users)

		sliceNextRate := 0
		if slice, ok := result.(*tg.MessagesMessagesSlice); ok {
			sliceNextRate = slice.NextRate
		}

		lastPeerID := int64(0)
		lastID := 0
		for _, item := range raw {
			msg, ok := item.(*tg.Message)
			if !ok {
				continue
			}
			lastID = msg.ID
			lastPeerID = inputPeerID(msg.PeerID)
			view, ok := messageView(msg)
			if !ok {
				continue
			}
			if q.OnlyMedia && !view.HasMedia {
				continue
			}
			name := titles[lastPeerID]
			if name == "" {
				name = "会话 " + strconv.FormatInt(lastPeerID, 10)
			}
			page.Hits = append(page.Hits, SearchHit{ChatID: lastPeerID, ChatName: name, Message: view})
		}

		hasMore = sliceNextRate != 0 || len(raw) >= limit
		if lastPeerID == 0 || lastID == 0 {
			hasMore = false
		}
		nextRate = sliceNextRate
		nextPeerID = lastPeerID
		nextOffsetID = lastID

		if len(page.Hits) > 0 || !hasMore {
			break
		}
		if lastPeerID != 0 {
			peer, err := resolvePeer(ctx, manager, lastPeerID)
			if err != nil {
				break
			}
			offsetPeer = peer
		}
		offsetID = lastID
		offsetRate = sliceNextRate
	}

	page.HasMore = hasMore
	page.NextRate = nextRate
	page.NextPeerID = nextPeerID
	page.NextOffsetID = nextOffsetID
	return page, nil
}

// chatTitles 汇总搜索结果里带回来的会话/用户名字，key 为 ID。
func chatTitles(chats []tg.ChatClass, users []tg.UserClass) map[int64]string {
	titles := make(map[int64]string, len(chats)+len(users))
	for _, item := range chats {
		switch ch := item.(type) {
		case *tg.Channel:
			titles[ch.ID] = ch.Title
		case *tg.Chat:
			titles[ch.ID] = ch.Title
		case *tg.ChannelForbidden:
			titles[ch.ID] = ch.Title
		}
	}
	for _, item := range users {
		u, ok := item.(*tg.User)
		if !ok {
			continue
		}
		name := visibleName(u.FirstName, u.LastName)
		if name == "" {
			name = u.Username
		}
		titles[u.ID] = name
	}
	return titles
}

// splitMessages 把 messages.Messages 各变体拆成消息、会话、用户三段。
func splitMessages(result tg.MessagesMessagesClass) ([]tg.MessageClass, []tg.ChatClass, []tg.UserClass) {
	switch r := result.(type) {
	case *tg.MessagesMessages:
		return r.Messages, r.Chats, r.Users
	case *tg.MessagesMessagesSlice:
		return r.Messages, r.Chats, r.Users
	case *tg.MessagesChannelMessages:
		return r.Messages, r.Chats, r.Users
	default:
		return nil, nil, nil
	}
}