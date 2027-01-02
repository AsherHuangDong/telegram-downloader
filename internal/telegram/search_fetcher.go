package telegram

// search_fetcher.go 是「关键词搜索 → 可落库的一页」的真实现（Phase E）。
//
// 为什么要有它（用户诉求）：资源发现页此前只有「按来源全量扫历史」这一条路，
// 采集链路里**一个搜索请求都没有发过**。用户要的是「已加入频道的搜索 + 搜索频道的
// 搜索，合成一份资源」，也就是真的按关键词去问服务端，而不是把历史全量翻一遍再本地筛。
//
// 两条腿对应的 API（都用官方的分页游标，不是本地截断）：
//
//	① 搜索频道   messages.searchGlobal(broadcasts_only=true, q, offset_rate/peer/id)
//	              —— 官方客户端「频道」搜索标签页背后就是它，能一页页往后翻；
//	              —— 返回体自带 chats（含 access_hash），顺手 Apply 进 peers 缓存，
//	                 后面下载/预览就能按裸 ID 直接定位到这些频道。
//	② 已加入频道 messages.search(peer, q, offset_id) 逐频道翻页
//	              —— 会话里的频道全扫，不受「全局搜索只覆盖可访问会话」的限制。
//
// 落库边界：这里只负责「把消息转成 PageEntry 并把真实频道 ID 写进每条」，
// 分类、资源身份、剧集归一化全部留给 internal/searchindex（C2/C3/D1 的既定分层）。
// 绝不读 source_channels.access_hash：peer 一律由 peers.Manager 现场解析/缓存。

import (
	"context"
	"fmt"
	"strings"

	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/searchindex"
)

// SearchCursor 是全局频道搜索的分页游标（服务端要求 rate + peer + id 三件套一起给）。
type SearchCursor struct {
	// Rate 上一页最后一条消息的时间戳（服务端用它做粗定位）。
	Rate int `json:"rate"`
	// PeerID 上一页最后一条消息所在会话（裸 ID）。
	PeerID int64 `json:"peerId"`
	// PeerKind channel / chat / user：同一数字 ID 在三种实体里都可能成立，必须带上。
	PeerKind string `json:"peerKind"`
	// OffsetID 上一页最后一条消息的消息 ID。
	OffsetID int `json:"offsetId"`
}

// SearchedChannel 是一次搜索里出现过的一个频道。
type SearchedChannel struct {
	// ChatID 全 ID（-100…），与库和界面流通的形态一致。
	ChatID int64 `json:"chatId"`
	// Username 公开用户名（私有频道为空）。
	Username string `json:"username"`
	// Title 频道标题。
	Title string `json:"title"`
	// Kind 实体类型，目前只会是 channel（broadcasts_only）。
	Kind string `json:"kind"`
}

// SearchChunk 是一页搜索结果。
type SearchChunk struct {
	// Entries 命中消息（新的在前），每条都带 ChatID。
	Entries []searchindex.PageEntry
	// Channels 本页出现过的频道（access_hash 已写进 peer 缓存）。
	Channels []SearchedChannel
	// Next 下一页游标。
	Next SearchCursor
	// HasMore 服务端是否还有下一页。
	HasMore bool
	// Scanned 本页服务端实际返回的原始条数。
	Scanned int
	// Total 服务端报告的总命中数（拿不到是 0）。
	Total int
}

// SearchFetcher 把关键词搜索变成一页 PageEntry。
type SearchFetcher struct {
	client *Client
}

// NewSearchFetcher 组装真 fetcher。
func NewSearchFetcher(client *Client) *SearchFetcher {
	return &SearchFetcher{client: client}
}

// GlobalPage 搜「频道」这一腿：messages.searchGlobal + broadcasts_only，可翻页。
func (f *SearchFetcher) GlobalPage(ctx context.Context, keyword string,
	cur SearchCursor, limit int) (SearchChunk, error) {

	return f.globalPage(ctx, keyword, cur, limit, true)
}

// GlobalPageAll 搜「全部会话」这一腿：messages.searchGlobal **不带** broadcasts_only。
//
// 为什么用它代替「逐个已加入频道 messages.search」（2026-12-31 实测的教训）：
// 逐频道是一频道一请求，53 个频道 × 2 页 = 106 次串行 RPC，真机 87 秒；
// searchGlobal 一次请求就能返回跨频道命中的消息，页数固定，秒级。
//
// 覆盖面：频道 + 超级群 + 普通群 + 私聊（私聊命中只当翻页锚点，不作为资源来源，
// 见 globalPage 里 chatID < 0 的过滤）。所以它天然是「频道搜索」的超集。
func (f *SearchFetcher) GlobalPageAll(ctx context.Context, keyword string,
	cur SearchCursor, limit int) (SearchChunk, error) {

	return f.globalPage(ctx, keyword, cur, limit, false)
}

// globalPage 是两条 searchGlobal 腿的共同实现，只有 broadcasts_only 一位差别。
func (f *SearchFetcher) globalPage(ctx context.Context, keyword string,
	cur SearchCursor, limit int, broadcastsOnly bool) (SearchChunk, error) {

	var out SearchChunk
	if f == nil || f.client == nil {
		return out, fmt.Errorf("%w: 搜索器未初始化", searchindex.ErrChannelInvalid)
	}
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return out, fmt.Errorf("%w: 搜索关键词不能为空", searchindex.ErrInvalid)
	}
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	manager := f.client.Peers(ctx)
	if manager == nil {
		return out, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	offsetPeer := tg.InputPeerClass(&tg.InputPeerEmpty{})
	if cur.PeerID != 0 {
		// 必须按上一页那条消息的实体类型解析：只按数字猜会把「频道 123」当成
		// 「用户 123」，服务端从错误位置继续翻，后面的结果整段丢失。
		if peer, perr := resolvePeerKind(ctx, manager, cur.PeerID, cur.PeerKind); perr == nil {
			offsetPeer = peer
		}
	}

	req := &tg.MessagesSearchGlobalRequest{
		Q:          keyword,
		Filter:     &tg.InputMessagesFilterEmpty{},
		OffsetRate: cur.Rate,
		OffsetPeer: offsetPeer,
		OffsetID:   cur.OffsetID,
		Limit:      limit,
	}
	if broadcastsOnly {
		// gotd 的 SetFlags 会按字段值设 flag 位；显式赋值才发 1<<1。
		req.BroadcastsOnly = true
	}

	res, err := f.client.API().MessagesSearchGlobal(ctx, req)
	if err != nil {
		return out, mapFetchError(err)
	}

	raw, chats, users := splitMessages(res)
	out.Scanned = len(raw)
	out.Total = messagesTotal(res)

	// 关键：搜索结果里的实体自带 access_hash，写进 peers 缓存后，
	// 后续下载/预览/缩略图才能按裸 ID 定位到「没打开过」的频道。
	if len(chats) > 0 || len(users) > 0 {
		if applyErr := manager.Apply(ctx, users, chats); applyErr != nil {
			return out, apperr.Wrap(apperr.CodeNetwork, "登记搜索到的频道失败", applyErr)
		}
	}
	out.Channels = searchedChannels(chats, users)

	out.Entries = make([]searchindex.PageEntry, 0, len(raw))
	lastID := 0
	lastPeerID := int64(0)
	lastPeerKind := ""
	for _, item := range raw {
		msg, ok := item.(*tg.Message)
		if !ok {
			// MessageService / MessageEmpty 不是内容消息。
			continue
		}
		// 游标一律用原始返回的最后一条（含私聊），否则下一页会错位。
		lastID = msg.ID
		lastPeerID = inputPeerID(msg.PeerID)
		lastPeerKind = peerKind(msg.PeerID)

		entry := pageEntryOf(msg)
		entry.ChatID = PeerFullID(msg.PeerID)
		// 只留频道/超级群（PeerChannel）。私聊（PeerUser）与普通群（PeerChat）不是
		// 资源来源：前者没有可下载的频道会话，后者走的是另一套 peer id 体系，
		// t.me/c 链接与预览通道都对不上。它们只当翻页锚点，不进 entries。
		if _, ok := msg.PeerID.(*tg.PeerChannel); !ok {
			continue
		}
		out.Entries = append(out.Entries, entry)
	}

	// 下一页游标只能由「服务端这一页的分片信息」决定，见 cursorFor：
	// 拿最后一条命中的日期当 rate 会被服务端当成无效游标（真机实测直接返回 0 条），
	// 所以这里不再自己拼 rate。
	out.Next, out.HasMore = cursorFor(res, lastID, lastPeerID, lastPeerKind)
	return out, nil
}

// cursorFor 决定「下一页游标」与「还有没有下一页」。
//
// 为什么不用最后一条命中的日期当 rate（2027-01-02 真机实测，推翻了旧注释）：
// 直接打 messages.searchGlobal 对比同一关键词的几种游标组合，结果很干脆——
//
//	rate=服务端 nextRate + 末条 peer + 末条 id → 拿到真正下一页（阔关键词「短剧」：
//	    首页 first=5600…last=75232，下一页 first=75232…last=74591）
//	rate=末条消息日期 + 同样的 peer + id → 完整页时原样返回首页，分片时返回 0 条
//
// 也就是说 rate 必须是服务端给的 next_rate，自己按日期填会让「继续翻页」变成空页
// （用户报障「点继续翻页数据没有任何更新」就是这个）。
// 一次请求返回 *tg.MessagesMessages（完整结果、没有 next_rate）时，本来就没有下一页，
// 游标必须给零值，否则界面会一直显示「继续翻页」。
func cursorFor(res tg.MessagesMessagesClass, lastID int, lastPeerID int64, lastPeerKind string) (SearchCursor, bool) {
	var nextRate int
	switch r := res.(type) {
	case *tg.MessagesMessagesSlice:
		nextRate = r.NextRate
	}
	if nextRate == 0 || lastID == 0 || lastPeerID == 0 {
		return SearchCursor{}, false
	}
	return SearchCursor{
		Rate:     nextRate,
		PeerID:   lastPeerID,
		PeerKind: lastPeerKind,
		OffsetID: lastID,
	}, true
}

// PeerPage 搜「已加入频道里面」这一腿：在单个频道内按关键词翻页。
func (f *SearchFetcher) PeerPage(ctx context.Context, chatID int64,
	keyword string, offsetID, limit int) (SearchChunk, error) {

	var out SearchChunk
	if f == nil || f.client == nil {
		return out, fmt.Errorf("%w: 搜索器未初始化", searchindex.ErrChannelInvalid)
	}
	if chatID == 0 {
		return out, fmt.Errorf("%w: 频道 ID 不能为空", searchindex.ErrInvalid)
	}
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return out, fmt.Errorf("%w: 搜索关键词不能为空", searchindex.ErrInvalid)
	}
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	manager := f.client.Peers(ctx)
	if manager == nil {
		return out, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	if offsetID < 0 {
		offsetID = 0
	}

	inputPeer, perr := resolvePeer(ctx, manager, chatID)
	if perr != nil {
		return out, mapPeerError(perr)
	}

	res, err := f.client.API().MessagesSearch(ctx, &tg.MessagesSearchRequest{
		Peer:     inputPeer,
		Q:        keyword,
		Filter:   &tg.InputMessagesFilterEmpty{},
		OffsetID: offsetID,
		Limit:    limit,
	})
	if err != nil {
		return out, mapFetchError(err)
	}

	raw, chats, users := splitMessages(res)
	out.Scanned = len(raw)
	out.Total = messagesTotal(res)
	if len(chats) > 0 || len(users) > 0 {
		if applyErr := manager.Apply(ctx, users, chats); applyErr != nil {
			return out, apperr.Wrap(apperr.CodeNetwork, "登记频道实体失败", applyErr)
		}
	}
	out.Channels = searchedChannels(chats, users)

	out.Entries = make([]searchindex.PageEntry, 0, len(raw))
	lastID := 0
	for _, item := range raw {
		msg, ok := item.(*tg.Message)
		if !ok {
			continue
		}
		lastID = msg.ID
		entry := pageEntryOf(msg)
		// 单频道搜索统一挂到目标频道（服务端偶尔会带 FromMessage 之类的外来 peer）。
		entry.ChatID = chatID
		out.Entries = append(out.Entries, entry)
	}
	out.Next = SearchCursor{OffsetID: lastID}
	out.HasMore = len(raw) >= limit && lastID != 0
	if out.HasMore && out.Total > 0 && out.Scanned >= out.Total {
		out.HasMore = false
	}
	return out, nil
}

// JoinedChannels 列「账号已加入的频道」：翻会话列表，只留频道（广播频道 + 超级群）。
//
// maxChats<=0 时最多取 200 个（够覆盖「已加入频道」这一腿，又不至于把一次搜索拖成几分钟）。
func (f *SearchFetcher) JoinedChannels(ctx context.Context, maxChats int) ([]SearchedChannel, error) {
	if f == nil || f.client == nil {
		return nil, fmt.Errorf("%w: 搜索器未初始化", searchindex.ErrChannelInvalid)
	}
	if maxChats <= 0 {
		maxChats = 200
	}
	manager := f.client.Peers(ctx)
	if manager == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	api := manager.API()

	out := make([]SearchedChannel, 0, maxChats)
	seen := make(map[int64]struct{}, maxChats)
	offsetPeer := tg.InputPeerClass(&tg.InputPeerEmpty{})

	for len(out) < maxChats {
		res, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
			OffsetPeer: offsetPeer,
			Limit:      100,
		})
		if err != nil {
			return out, mapFetchError(err)
		}

		var chats []tg.ChatClass
		var users []tg.UserClass
		done := false
		switch v := res.(type) {
		case *tg.MessagesDialogs:
			chats, users = v.Chats, v.Users
			done = true
		case *tg.MessagesDialogsSlice:
			chats, users = v.Chats, v.Users
			if len(chats) == 0 && len(users) == 0 {
				done = true
			}
		case *tg.MessagesDialogsNotModified:
			done = true
		}

		if len(chats) > 0 {
			if applyErr := manager.Apply(ctx, users, chats); applyErr != nil {
				return out, apperr.Wrap(apperr.CodeNetwork, "登记会话列表失败", applyErr)
			}
		}
		for _, item := range chats {
			ch, ok := item.(*tg.Channel)
			if !ok {
				continue
			}
			full := ChannelFullID(ch.ID)
			if _, dup := seen[full]; dup {
				continue
			}
			seen[full] = struct{}{}
			out = append(out, SearchedChannel{
				ChatID:   full,
				Username: ch.Username,
				Title:    ch.Title,
				Kind:     "channel",
			})
			if len(out) >= maxChats {
				break
			}
		}

		// 翻页游标：用本批最后一个会话（含用户）做 offset。
		lastPeer := tg.PeerClass(nil)
		if n := len(chats) + len(users); n > 0 {
			lastPeer = lastPeerOf(chats, users)
		}
		if done || lastPeer == nil || len(chats)+len(users) < 100 {
			break
		}
		resolved, perr := manager.ResolvePeer(ctx, lastPeer)
		if perr != nil {
			break
		}
		offsetPeer = resolved.InputPeer()
	}

	return out, nil
}

// searchedChannels 从搜索结果附带的实体里挑出频道。
func searchedChannels(chats []tg.ChatClass, users []tg.UserClass) []SearchedChannel {
	out := make([]SearchedChannel, 0, len(chats))
	for _, item := range chats {
		ch, ok := item.(*tg.Channel)
		if !ok {
			continue
		}
		out = append(out, SearchedChannel{
			ChatID:   ChannelFullID(ch.ID),
			Username: ch.Username,
			Title:    ch.Title,
			Kind:     "channel",
		})
	}
	return out
}

// lastPeerOf 取本批会话列表里最后一个实体（翻页游标用）。
func lastPeerOf(chats []tg.ChatClass, users []tg.UserClass) tg.PeerClass {
	if n := len(users); n > 0 {
		return &tg.PeerUser{UserID: users[n-1].GetID()}
	}
	if n := len(chats); n > 0 {
		ch := chats[n-1]
		switch v := ch.(type) {
		case *tg.Channel:
			return &tg.PeerChannel{ChannelID: v.ID}
		case *tg.Chat:
			return &tg.PeerChat{ChatID: v.ID}
		}
	}
	return nil
}
