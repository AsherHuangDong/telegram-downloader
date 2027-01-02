package telegram

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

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
	// Kind 搜索范围：all / media / photo / document。
	// photo、document 直接交给服务端过滤（结果与官方客户端一致）；
	// media 覆盖图片 + 视频 + 文件 + 音频，服务端没有等价过滤器，按页扫描后本地筛。
	Kind string `json:"kind"`
	// OnlyMedia 兼容旧调用：Kind 为空且此值为 true 时等价于 Kind=media。
	OnlyMedia bool `json:"onlyMedia"`
	// Limit 本次要凑够的命中条数，<=0 时使用默认值 50，最大 100。
	Limit int `json:"limit"`
	// OffsetID 会话内翻页游标：上一页最后一条**命中**的消息 ID。
	OffsetID int `json:"offsetId"`
	// OffsetRate 全局搜索的翻页游标：上一次返回的 nextRate。
	OffsetRate int `json:"offsetRate"`
	// OffsetPeerID 全局搜索的翻页游标：上一次最后一条命中的会话 ID。
	OffsetPeerID int64 `json:"offsetPeerId"`
	// OffsetPeerKind 该会话的类型：channel / chat / user。
	// 缺省时按 user→chat→channel 顺序猜（同一数字 ID 在三种实体里可能都成立，猜错会让翻页漏结果）。
	OffsetPeerKind string `json:"offsetPeerKind"`
	// NoAlbum 跳过相册补全：只要「命中本身」时用它。
	// 相册补全是每条相册命中再花一次 RPC，跨频道快搜时正是主要的慢点。
	NoAlbum bool `json:"noAlbum"`
	// Rounds 本次最多向服务端要几批（每批 100 条原始消息）。
	// 0 表示用默认上限（maxSearchRounds）。片库要「先出第一页」时给个小值：
	// 少扫几批就先把已经攒到的命中返回（HasMore 仍为 true），剩下的翻页补。
	Rounds int `json:"rounds"`
}

// searchRounds 把 Rounds 收敛到合法范围。
func searchRounds(rounds int) int {
	if rounds <= 0 {
		return maxSearchRounds
	}
	if rounds > maxSearchRounds {
		return maxSearchRounds
	}
	return rounds
}

// SearchHit 是一条搜索命中。
type SearchHit struct {
	// ChatID 命中所属会话 ID。
	ChatID int64 `json:"chatId"`
	// ChatName 会话显示名。
	ChatName string `json:"chatName"`
	// ChatUsername 会话公开用户名（私有会话为空）：复制链接时用它拼 t.me 地址。
	ChatUsername string `json:"chatUsername"`
	// ChatKind 会话实体类型（user / chat / channel），翻页与取相册时要用。
	ChatKind string `json:"chatKind"`
	// Message 命中的消息。
	Message Message `json:"message"`
	// Album 这条消息所属相册的全部消息（含它自己，按消息 ID 升序）。
	// 服务端搜索只返回「文字里含关键词」的那一条，相册里另外几张图/视频
	// 没有文字就搜不到，必须按 grouped_id 补回来，否则结果里只剩一张。
	Album []Message `json:"album"`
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
	// NextPeerKind 全局搜索下一夜的会话类型。
	NextPeerKind string `json:"nextPeerKind"`
	// NextOffsetID 全局搜索的下一页游标。
	NextOffsetID int `json:"nextOffsetId"`
	// Scanned 服务端本页实际返回的原始条数（用于解释过滤后变少）。
	Scanned int `json:"scanned"`
	// Total 服务端报告的命中总数（拿不到时为 0）。
	Total int `json:"total"`
}

// maxSearchRounds 是一次请求里最多翻多少页服务端结果。
//
// 目标不是「拿到一页就够了」，而是「凑够用户要的条数」：
// 勾了「全部媒体」时一页里可能大半是纯文本，必须继续往后翻，
// 否则用户看到的结果会明显少于官方客户端。
const maxSearchRounds = 12

// normalizeKind 把各种写法收敛成四种。
func normalizeKind(kind string, onlyMedia bool) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "photo", "photos", "image", "images":
		return "photo"
	case "document", "documents", "file", "files", "video", "videos":
		return "document"
	case "media":
		return "media"
	case "all", "text":
		return "all"
	}
	if onlyMedia {
		return "media"
	}
	return "all"
}

// searchFilter 返回该范围对应的服务端过滤器。
func searchFilter(kind string) tg.MessagesFilterClass {
	switch kind {
	case "photo":
		return &tg.InputMessagesFilterPhotos{}
	case "document":
		return &tg.InputMessagesFilterDocument{}
	default:
		return &tg.InputMessagesFilterEmpty{}
	}
}

// searchMatches 判断一条消息是否属于该范围（服务端已过滤的再兜一层，media 全靠本地）。
func searchMatches(kind string, view Message) bool {
	switch kind {
	case "photo":
		return view.Media != nil && view.Media.Kind == MediaPhoto
	case "document":
		return view.HasMedia && view.Media != nil && view.Media.Kind == MediaDocument
	case "media":
		return view.HasMedia
	default:
		return true
	}
}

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
	kind := normalizeKind(q.Kind, q.OnlyMedia)
	if keyword == "" {
		if kind == "all" {
			return SearchPage{}, apperr.New(apperr.CodeInvalidArgument,
				"请输入搜索关键词，或把范围切到「全部媒体 / 视频文件 / 图片」")
		}
		// 没有关键词、只按范围翻：服务端过滤器需要非空 filter，photo/document 可以，
		// media 没有对应过滤器，直接用历史消息分页（顺序稳定、不会漏）。
		if kind == "media" {
			return c.scanMessages(ctx, manager, q.ChatID, limit, q.Rounds)
		}
	}

	var page SearchPage
	var err error
	if q.ChatID == 0 {
		page, err = c.searchGlobal(ctx, manager, keyword, kind, q, limit)
	} else {
		page, err = c.searchInChat(ctx, manager, keyword, kind, q, limit)
	}
	if err != nil {
		return page, err
	}

	// 命中落在相册里时，把同组其它图片/视频补回来（服务端只会命中带文字的那条）。
	if !q.NoAlbum {
		c.attachAlbums(ctx, manager, &page)
	}

	// 兜底：查询形如「#标签」但一条都没命中时，去掉 # 再搜一次。
	if len(page.Hits) == 0 && strings.HasPrefix(keyword, "#") {
		alt := strings.TrimPrefix(keyword, "#")
		if alt != "" {
			altQuery := q
			altQuery.Query = alt
			var altPage SearchPage
			var altErr error
			if q.ChatID == 0 {
				altPage, altErr = c.searchGlobal(ctx, manager, alt, kind, altQuery, limit)
			} else {
				altPage, altErr = c.searchInChat(ctx, manager, alt, kind, altQuery, limit)
			}
			if altErr == nil {
				if !q.NoAlbum {
					c.attachAlbums(ctx, manager, &altPage)
				}
				return altPage, nil
			}
		}
	}
	return page, nil
}

// scanMessages 没有关键词时按历史消息向前翻，凑够 limit 条媒体。
func (c *Client) scanMessages(ctx context.Context, manager *peers.Manager,
	chatID int64, limit int, wantRounds int) (SearchPage, error) {
	if chatID == 0 {
		return SearchPage{}, apperr.New(apperr.CodeInvalidArgument,
			"没有关键词时只能指定一个会话按媒体筛选")
	}

	inputPeer, err := resolvePeer(ctx, manager, chatID)
	if err != nil {
		return SearchPage{}, err
	}
	name := chatNameOf(ctx, manager, inputPeer, chatID)
	username := chatUsernameOf(ctx, manager, chatID)

	page := SearchPage{Hits: make([]SearchHit, 0, limit)}
	cursor := 0
	rounds := searchRounds(wantRounds)
	for round := 0; round < rounds && len(page.Hits) < limit; round++ {
		result, rerr := c.API().MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
			Peer:     inputPeer,
			OffsetID: cursor,
			Limit:    100,
		})
		if rerr != nil {
			return SearchPage{}, apperr.Wrap(apperr.CodeNetwork, "获取消息历史失败", rerr)
		}
		raw, _, _ := splitMessages(result)
		page.Scanned += len(raw)
		if len(raw) == 0 {
			break
		}
		lastID := 0
		stop := false
		for _, item := range raw {
			msg, ok := item.(*tg.Message)
			if !ok {
				continue
			}
			lastID = msg.ID
			view, ok := messageView(msg)
			if !ok || !view.HasMedia {
				continue
			}
			page.Hits = append(page.Hits, SearchHit{ChatID: chatID, ChatName: name, ChatUsername: username, ChatKind: inputPeerKind(inputPeer), Message: view})
			if len(page.Hits) >= limit {
				cursor = msg.ID
				stop = true
				break
			}
		}
		if stop {
			page.HasMore = true
			break
		}
		if lastID == 0 {
			break
		}
		cursor = lastID
		page.HasMore = len(raw) >= 100
	}
	page.OldestID = cursor
	return page, nil
}

// searchInChat 在单个会话里搜索。
func (c *Client) searchInChat(ctx context.Context, manager *peers.Manager,
	keyword string, kind string, q SearchQuery, limit int) (SearchPage, error) {

	inputPeer, err := resolvePeer(ctx, manager, q.ChatID)
	if err != nil {
		return SearchPage{}, err
	}
	chatName := chatNameOf(ctx, manager, inputPeer, q.ChatID)
	username := chatUsernameOf(ctx, manager, q.ChatID)

	page := SearchPage{Hits: make([]SearchHit, 0, limit)}
	cursor := q.OffsetID
	seen := make(map[int]struct{}, limit)
	rounds := searchRounds(q.Rounds)

	for round := 0; round < rounds && len(page.Hits) < limit; round++ {
		result, rerr := c.API().MessagesSearch(ctx, &tg.MessagesSearchRequest{
			Peer:     inputPeer,
			Q:        keyword,
			Filter:   searchFilter(kind),
			OffsetID: cursor,
			Limit:    100,
		})
		if rerr != nil {
			return SearchPage{}, apperr.Wrap(apperr.CodeNetwork, "搜索消息失败", rerr)
		}

		raw, _, _ := splitMessages(result)
		page.Scanned += len(raw)
		if total := messagesTotal(result); total > 0 {
			page.Total = total
		}
		if len(raw) == 0 {
			break
		}

		lastID := 0
		stop := false
		for _, item := range raw {
			msg, ok := item.(*tg.Message)
			if !ok {
				continue
			}
			lastID = msg.ID
			view, ok := messageView(msg)
			if !ok || !searchMatches(kind, view) {
				continue
			}
			if _, dup := seen[msg.ID]; dup {
				continue
			}
			seen[msg.ID] = struct{}{}
			page.Hits = append(page.Hits, SearchHit{ChatID: q.ChatID, ChatName: chatName, ChatUsername: username, ChatKind: inputPeerKind(inputPeer), Message: view})
			if len(page.Hits) >= limit {
				cursor = msg.ID
				stop = true
				break
			}
		}
		if stop {
			page.HasMore = true
			break
		}
		if lastID == 0 {
			break
		}
		cursor = lastID
		page.HasMore = len(raw) >= 100
	}

	if page.HasMore && page.Total > 0 && len(page.Hits) >= page.Total {
		page.HasMore = false
	}
	page.OldestID = cursor
	return page, nil
}

// searchGlobal 在全部会话里搜索。
func (c *Client) searchGlobal(ctx context.Context, manager *peers.Manager,
	keyword string, kind string, q SearchQuery, limit int) (SearchPage, error) {

	page := SearchPage{Hits: make([]SearchHit, 0, limit)}
	offsetRate := q.OffsetRate
	offsetPeer := tg.InputPeerClass(&tg.InputPeerEmpty{})
	if q.OffsetPeerID != 0 {
		// 关键：必须按上一次命中的实体类型解析。只按数字 ID 猜会把 «频道 123»
		// 解析成 «用户 123»，服务端就从这个错误位置继续翻，后面的结果全丢。
		if peer, perr := resolvePeerKind(ctx, manager, q.OffsetPeerID, q.OffsetPeerKind); perr == nil {
			offsetPeer = peer
		}
	}
	offsetID := q.OffsetID

	seen := make(map[string]struct{}, limit)
	usernames := chatUsernameCache{}
	rounds := searchRounds(q.Rounds)
	for round := 0; round < rounds && len(page.Hits) < limit; round++ {
		result, err := c.API().MessagesSearchGlobal(ctx, &tg.MessagesSearchGlobalRequest{
			Q:          keyword,
			Filter:     searchFilter(kind),
			OffsetRate: offsetRate,
			OffsetPeer: offsetPeer,
			OffsetID:   offsetID,
			Limit:      100,
		})
		if err != nil {
			return SearchPage{}, apperr.Wrap(apperr.CodeNetwork, "全局搜索消息失败", err)
		}

		raw, chats, users := splitMessages(result)
		page.Scanned += len(raw)
		if total := messagesTotal(result); total > 0 {
			page.Total = total
		}
		titles := chatTitles(chats, users)
		// 搜索响应自带这些频道的 Username，先白拿；没带的才回落到解析缓存。
		looseUsernames := chatUsernames(chats, users)

		sliceNextRate := 0
		if slice, ok := result.(*tg.MessagesMessagesSlice); ok {
			sliceNextRate = slice.NextRate
		}
		if len(raw) == 0 {
			break
		}

		lastPeerID := int64(0)
		lastPeerKind := ""
		lastID := 0
		lastDate := 0
		stop := false
		for _, item := range raw {
			msg, ok := item.(*tg.Message)
			if !ok {
				continue
			}
			lastID = msg.ID
			lastPeerID = inputPeerID(msg.PeerID)
			lastPeerKind = peerKind(msg.PeerID)
			view, ok := messageView(msg)
			if !ok || !searchMatches(kind, view) {
				continue
			}
			key := strconv.FormatInt(lastPeerID, 10) + ":" + strconv.Itoa(msg.ID)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			// 游标的 rate 用最后一条命中自己的日期，不用整批的 next_rate：
			// 一批结果可能跨好几个会话，next_rate 和「本条 peer + id」拼起来会互相
			// 矛盾，服务端直接返回空页（实测：+50 条后就断在这里）。
			lastDate = msg.Date
			name := titles[lastPeerID]
			if name == "" {
				name = "会话 " + strconv.FormatInt(lastPeerID, 10)
			}
			username := looseUsernames[lastPeerID]
			if username == "" {
				username = usernames.get(ctx, manager, lastPeerID, lastPeerKind)
			}
			page.Hits = append(page.Hits, SearchHit{ChatID: lastPeerID, ChatName: name,
				ChatUsername: username,
				ChatKind:     lastPeerKind, Message: view})
			if len(page.Hits) >= limit {
				page.HasMore = true
				page.NextRate = nextRateFor(lastDate, sliceNextRate)
				page.NextPeerID = lastPeerID
				page.NextPeerKind = lastPeerKind
				page.NextOffsetID = msg.ID
				return page, nil
			}
		}

		hasMore := sliceNextRate != 0 || len(raw) >= 100
		if lastPeerID == 0 || lastID == 0 {
			hasMore = false
		}
		page.HasMore = hasMore
		page.NextRate = nextRateFor(lastDate, sliceNextRate)
		page.NextPeerID = lastPeerID
		page.NextPeerKind = lastPeerKind
		page.NextOffsetID = lastID
		if stop || !hasMore {
			break
		}

		if lastPeerID != 0 {
			peer, perr := resolvePeerKind(ctx, manager, lastPeerID, lastPeerKind)
			if perr != nil {
				break
			}
			offsetPeer = peer
		}
		offsetID = lastID
		// 批内继续翻页也按最后一条命中的日期走，理由同上。
		offsetRate = page.NextRate
	}

	if page.HasMore && page.Total > 0 && len(page.Hits) >= page.Total {
		page.HasMore = false
	}
	return page, nil
}

// nextRateFor 决定翻页游标里的 rate：优先用服务端给的 next_rate。
//
// 2027-01-02 真机实测推翻了旧口径（旧代码优先用末条命中日期，理由写的是「next_rate 与
// peer+id 拼起来会矛盾」）。直接对比同一关键词的游标组合：
//
//	rate=next_rate + 末条 peer + 末条 id → 真正下一页（关键词「短剧」：首页 first=5600/last=75232，
//	    下一页 first=75232/last=74591）
//	rate=末条日期 + 同样的 peer + id     → 完整页原样返回首页、分片时返回 0 条
//
// 也就是说按日期填 rate 才是不被服务端认的；拿不到 next_rate 时才退回末条日期。
func nextRateFor(lastDate int, sliceNextRate int) int {
	if sliceNextRate > 0 {
		return sliceNextRate
	}
	return lastDate
}

// messagesTotal 取服务端报告的命中总数。
func messagesTotal(result tg.MessagesMessagesClass) int {
	switch r := result.(type) {
	case *tg.MessagesMessages:
		// 一次性返回全部结果时没有 Count 字段，条数本身就是总数。
		return len(r.Messages)
	case *tg.MessagesMessagesSlice:
		return r.Count
	case *tg.MessagesChannelMessages:
		return r.Count
	default:
		return 0
	}
}

// peerKind 把 PeerClass 变成可回传的字符串类型。
func peerKind(p tg.PeerClass) string {
	switch p.(type) {
	case *tg.PeerUser:
		return "user"
	case *tg.PeerChat:
		return "chat"
	case *tg.PeerChannel:
		return "channel"
	default:
		return ""
	}
}

// inputPeerKind 把 InputPeer 变成同一套字符串类型。
func inputPeerKind(p tg.InputPeerClass) string {
	switch p.(type) {
	case *tg.InputPeerUser:
		return "user"
	case *tg.InputPeerChat:
		return "chat"
	case *tg.InputPeerChannel:
		return "channel"
	default:
		return ""
	}
}

// attachAlbums 给命中消息补上完整相册。
//
// 一页结果里最多补 maxAlbumExpand 组、最多花 albumBudget。
// 相册补全是「每条命中一次 getHistory」：串行做会把一页拖到三四秒（实测 12 组 ≈ 3.3s），
// 所以这里并发拉（默认 4 路）、每组结果只写自己那个 hit 下标，顺序不影响页面。
func (c *Client) attachAlbums(ctx context.Context, manager *peers.Manager, page *SearchPage) {
	if len(page.Hits) == 0 {
		return
	}
	const maxAlbumExpand = 30
	const albumBudget = 4 * time.Second
	const albumWorkers = 8

	type albumJob struct {
		idx  int
		gid  int
		peer tg.InputPeerClass
		id   int
		date int
	}

	jobs := make([]albumJob, 0, maxAlbumExpand)
	done := make(map[string]struct{})
	peerCache := make(map[string]tg.InputPeerClass)

	// 先把要补的组挑出来、把 peer 解析好（解析要走缓存，串行即可）。
	for i := range page.Hits {
		hit := &page.Hits[i]
		gid := hit.Message.GroupedID
		if gid == 0 {
			continue
		}
		key := strconv.FormatInt(hit.ChatID, 10) + ":" + strconv.Itoa(gid)
		if _, ok := done[key]; ok {
			continue
		}
		done[key] = struct{}{}
		if len(jobs) >= maxAlbumExpand {
			break
		}

		peerKey := strconv.FormatInt(hit.ChatID, 10) + "/" + hit.ChatKind
		peer, ok := peerCache[peerKey]
		if !ok {
			p, perr := resolvePeerKind(ctx, manager, hit.ChatID, hit.ChatKind)
			if perr != nil {
				continue
			}
			peer = p
			peerCache[peerKey] = p
		}
		jobs = append(jobs, albumJob{idx: i, gid: gid, peer: peer,
			id: hit.Message.ID, date: hit.Message.Date})
	}
	if len(jobs) == 0 {
		return
	}

	// 预算到点就整体收手：拿到的组照常返回，没赶上的下一轮翻页还能补。
	ctx, cancel := context.WithTimeout(ctx, albumBudget)
	defer cancel()

	sem := make(chan struct{}, albumWorkers)
	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Add(1)
		go func(j albumJob) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			window, werr := c.albumWindow(ctx, j.peer, j.id, j.date)
			if werr != nil {
				return
			}
			album := make([]Message, 0, len(window))
			for _, item := range window {
				m, ok := item.(*tg.Message)
				if !ok {
					continue
				}
				g, ok := m.GetGroupedID()
				if !ok || int(g) != j.gid {
					continue
				}
				if view, ok := messageView(m); ok {
					album = append(album, view)
				}
			}
			if len(album) > 1 {
				sort.SliceStable(album, func(a, b int) bool { return album[a].ID < album[b].ID })
				page.Hits[j.idx].Album = album
			}
		}(job)
	}
	wg.Wait()
}

// resolvePeerKind 按实体类型解析会话；kind 为空时退回按 ID 猜。
func resolvePeerKind(ctx context.Context, manager *peers.Manager, id int64, kind string) (tg.InputPeerClass, error) {
	switch kind {
	case "user":
		if p, err := manager.ResolveUserID(ctx, id); err == nil {
			return p.InputPeer(), nil
		}
	case "chat":
		if p, err := manager.ResolveChatID(ctx, id); err == nil {
			return p.InputPeer(), nil
		}
	case "channel":
		if p, err := manager.ResolveChannelID(ctx, id); err == nil {
			return p.InputPeer(), nil
		}
	}
	return resolvePeer(ctx, manager, id)
}

// chatNameOf 取会话显示名，拿不到时给个兜底串。
func chatNameOf(ctx context.Context, manager *peers.Manager, inputPeer tg.InputPeerClass, chatID int64) string {
	if p, err := manager.FromInputPeer(ctx, inputPeer); err == nil {
		if name := p.VisibleName(); name != "" {
			return name
		}
	}
	return "会话 " + strconv.FormatInt(chatID, 10)
}

// chatUsernameOf 取会话来公开用户名（私有会话返回空）。
//
// 复制链接要用：t.me/<username>/<id> 才是别人能打开的地址。
func chatUsernameOf(ctx context.Context, manager *peers.Manager, chatID int64) string {
	if manager == nil || chatID == 0 {
		return ""
	}
	// 三个 Resolve 返回的具体类型不同，逐个试；命中任一就把用户名带回去。
	if user, err := manager.ResolveUserID(ctx, chatID); err == nil {
		if name, ok := user.Username(); ok && name != "" {
			return name
		}
	}
	if group, err := manager.ResolveChatID(ctx, chatID); err == nil {
		if name, ok := group.Username(); ok && name != "" {
			return name
		}
	}
	if channel, err := resolveChannelByID(ctx, manager, chatID); err == nil {
		if name, ok := channel.Username(); ok && name != "" {
			return name
		}
	}
	return ""
}

// chatUsernameCache 是一次搜索里的用户名缓存。
//
// 搜索结果里同一个频道会连着命中很多条，逐条 Resolve 会把它拖到几十秒
// （实测 25 条命中、45 秒）；按已知实体类型只解析一次就够了。
type chatUsernameCache map[int64]string

// get 取用户名：先看缓存，再按 kind 精确解析（kind 为空时退回逐个试）。
func (c chatUsernameCache) get(ctx context.Context, manager *peers.Manager, chatID int64, kind string) string {
	if manager == nil || chatID == 0 {
		return ""
	}
	if name, ok := c[chatID]; ok {
		return name
	}
	name := ""
	switch kind {
	case "user":
		if u, err := manager.ResolveUserID(ctx, chatID); err == nil {
			if n, ok := u.Username(); ok {
				name = n
			}
		}
	case "chat":
		if g, err := manager.ResolveChatID(ctx, chatID); err == nil {
			if n, ok := g.Username(); ok {
				name = n
			}
		}
	case "channel":
		if ch, err := resolveChannelByID(ctx, manager, chatID); err == nil {
			if n, ok := ch.Username(); ok {
				name = n
			}
		}
	default:
		name = chatUsernameOf(ctx, manager, chatID)
	}
	c[chatID] = name
	return name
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

// chatUsernames 从一次搜索结果里自带的会话 / 用户实体取公开用户名。
//
// 搜索响应里通常已经带上命中所属的频道和用户（chats / users 两段），
// 直接读它们的 Username 是「零 RPC」的；只有确实没带的才需要再解析一次。
// 之前每条命中都调 chatUsernameOf（最多三次解析 RPC），是搜索慢的一个主要来源。
func chatUsernames(chats []tg.ChatClass, users []tg.UserClass) map[int64]string {
	names := make(map[int64]string, len(chats)+len(users))
	for _, item := range chats {
		switch ch := item.(type) {
		case *tg.Channel:
			if ch.Username != "" {
				names[ch.ID] = ch.Username
			}
		case *tg.Chat:
			// 普通群没有公开用户名，占位跳过。
			_ = ch
		}
	}
	for _, item := range users {
		u, ok := item.(*tg.User)
		if !ok {
			continue
		}
		if u.Username != "" {
			names[u.ID] = u.Username
		}
	}
	return names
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
