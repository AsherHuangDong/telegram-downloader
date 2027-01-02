package telegram

// resource_search.go 是 Phase E「真搜索」的执行内核，CLI（tgsearch -action search）
// 与 GUI（资源发现页的「在线搜索」）共用同一份实现，避免两条链路各写一套腿。
//
// 两条腿（用户诉求原文：「已加入频道的搜索和搜索频道的搜索统一的资源，也就是要
// 进行实际的搜索，而且搜索频道还可以翻页」）：
//
//	channels 腿：messages.searchGlobal(broadcasts_only=true) 按官方 rate/peer/id 游标翻页，
//	             一次能跨频道收集「搜到的新频道」+ 这些频道里命中的消息；
//	joined   腿：messages.searchGlobal **不带** broadcasts_only，把频道 + 超级群 + 普通群
//	             一起搜（私聊命中丢弃），同样是官方游标翻页。
//
// 两条腿都是「一次请求一页」，请求数 = 页数。早期 joined 腿是逐个已加入频道
// messages.search（请求数 = 频道数 × 页数，53 个频道真机 87 秒），2026-12-31 改成
// searchGlobal 全量后同一场景降到秒级；逐频道的深挖能力保留在 -per-channel。
//
// 两条腿写进**同一套 source/资源**：频道按 chat_id 归并（search_channel 撞上已加入的
// 同一个频道会被 UpsertSource 就地升级成 joined_channel），资源按 DocumentID 归并。
// 所以界面看到的是一份资源，不是「已加入一份、搜索一份」。
//
// 分层：本文件不写 INSERT/UPDATE，落库全部走 internal/searchindex。

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pczx/telegram-downloader/internal/searchindex"
)

// 搜索范围取值（与命令行 -scope 同一口径）。
const (
	// SearchScopeChannels 只搜「频道」（messages.searchGlobal，可翻页）。
	SearchScopeChannels = "channels"
	// SearchScopeJoined 搜「频道 + 群组」全域（messages.searchGlobal 不带 broadcasts_only）。
	// 名字沿用 joined 是为了兼容既有 CLI 调用方；语义见文件头注释。
	SearchScopeJoined = "joined"
	// SearchScopeAll 与 joined 同一条全域腿（全域已是频道的超集），保留取值兼容旧脚本。
	SearchScopeAll = "all"
)

// ResourceSearchOptions 是一次真搜索的入参（零值全部走默认值）。
type ResourceSearchOptions struct {
	// Query 是关键词，空值视为调用方错误。
	Query string
	// Scope 取 channels / joined / all，空值为 all。
	Scope string
	// Pages 是每条腿最多翻几页，默认 2、上限 20。
	Pages int
	// Limit 是单页条数，默认 100、上限 100。
	Limit int
	// MaxChats 是逐频道深度模式最多问多少个会话，默认 200。
	MaxChats int
	// PerChannel 打开「逐个已加入频道 messages.search」的深度模式。
	//
	// 默认关闭：它的请求数 = 频道数 × 页数，比 searchGlobal 慢一到两个数量级。
	// 只在明确要把某个频道挖干净时打开（CLI -per-channel）。
	PerChannel bool
	// Cursor 是上一页的续翻游标，零值表示从最新开始（两条腿共用同一套游标）。
	Cursor SearchCursor
}

// Normalize 把零值补成默认值，并把越界值夹回合法区间。
func (o ResourceSearchOptions) Normalize() ResourceSearchOptions {
	o.Query = strings.TrimSpace(o.Query)
	o.Scope = strings.ToLower(strings.TrimSpace(o.Scope))
	if o.Scope == "" {
		o.Scope = SearchScopeAll
	}
	if o.Pages <= 0 {
		o.Pages = 2
	}
	if o.Pages > 20 {
		o.Pages = 20
	}
	if o.Limit <= 0 || o.Limit > 100 {
		o.Limit = 100
	}
	if o.MaxChats <= 0 {
		o.MaxChats = 200
	}
	return o
}

// Validate 检查范围与关键词，错误文案直接面向用户。
func (o ResourceSearchOptions) Validate() error {
	if o.Query == "" {
		return fmt.Errorf("搜索关键词不能为空")
	}
	switch o.Scope {
	case SearchScopeChannels, SearchScopeJoined, SearchScopeAll:
		return nil
	default:
		return fmt.Errorf("未知搜索范围 %q（可用 channels / joined / all）", o.Scope)
	}
}

// ResourceSearchChannel 是本次搜索里一个频道的落库结果。
type ResourceSearchChannel struct {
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

// ResourceSearchResult 是一次真搜索的结果汇总。
type ResourceSearchResult struct {
	Query     string                  `json:"query"`
	Scope     string                  `json:"scope"`
	Pages     int                     `json:"pages"`
	Channels  []ResourceSearchChannel `json:"channels"`
	Scanned   int                     `json:"scanned"`
	Resources int                     `json:"resources"`
	// Inserted 是其中**新增**的资源条数（同一批消息重复命中时为 0）。
	Inserted int `json:"inserted"`
	Hints    int `json:"hints"`
	// NextCursor 是 channels 腿的下一页游标；HasMore 表示还能续翻。
	NextCursor string `json:"nextCursor,omitempty"`
	HasMore    bool   `json:"hasMore"`
	ElapsedMs  int64  `json:"elapsedMs"`
}

// ResourceSearch 跑一次真搜索并把结果写进索引库（两条腿合成一份资源）。
//
// logf 是过程日志出口（CLI 打到 stderr，GUI 可传 nil 收集成告警）。
// 单频道失败不致命：记在返回的频道条目 Error 上。
func (c *Client) ResourceSearch(ctx context.Context, st *searchindex.Store,
	opts ResourceSearchOptions, logf func(format string, args ...any)) (ResourceSearchResult, error) {

	if st == nil {
		return ResourceSearchResult{}, fmt.Errorf("索引库未打开")
	}
	opts = opts.Normalize()
	if err := opts.Validate(); err != nil {
		return ResourceSearchResult{}, err
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}

	fetcher := NewSearchFetcher(c)
	// IngestSearchPage 只用 store 与 clock，fetcher 传 nil 不影响（它不走 FetchPage）。
	crawler := searchindex.NewCrawler(st, nil, nil)
	crawler.SetTaskID(fmt.Sprintf("search-%d", time.Now().UnixNano()))

	started := time.Now()
	out := ResourceSearchResult{Query: opts.Query, Scope: opts.Scope, Pages: opts.Pages}

	// 本轮已经拿到消息的频道（chatId → 累积条目），最后统一落库。
	entriesOf := map[int64][]searchindex.PageEntry{}
	metaOf := map[int64]SearchedChannel{}
	joinedSet := map[int64]bool{}
	pagesOf := map[int64]int{}
	hasMoreOf := map[int64]bool{}

	addChunk := func(ch SearchedChannel, chunk SearchChunk) {
		if ch.ChatID == 0 {
			return
		}
		metaOf[ch.ChatID] = ch
		entriesOf[ch.ChatID] = append(entriesOf[ch.ChatID], chunk.Entries...)
		pagesOf[ch.ChatID]++
		hasMoreOf[ch.ChatID] = chunk.HasMore
	}

	// ① 需要「已加入」名单时先翻会话列表：给 kind 判定用，逐频道深度模式还要遍历它。
	var joined []SearchedChannel
	needJoinedList := opts.Scope != SearchScopeChannels || opts.PerChannel
	if needJoinedList {
		var jerr error
		joined, jerr = fetcher.JoinedChannels(ctx, opts.MaxChats)
		if jerr != nil {
			logf("读会话列表失败：%v", jerr)
			// 会话列表读不到时不影响搜索本身（searchGlobal 不依赖它），继续跑。
			if opts.PerChannel {
				return out, fmt.Errorf("读取已加入的会话失败: %w", jerr)
			}
		}
		for _, ch := range joined {
			joinedSet[ch.ChatID] = true
			if _, ok := metaOf[ch.ChatID]; !ok {
				metaOf[ch.ChatID] = ch
			}
		}
	}

	// ② 真搜索这一腿：一次 searchGlobal 覆盖一页，页数决定总请求数。
	//
	// channels = 只搜「频道」（broadcasts_only=true）；
	// joined/all = 不带 broadcasts_only，频道 + 超级群 + 普通群一起搜（私聊命中自动丢弃）。
	//
	// 为什么 joined 不再逐个频道 messages.search：那是「一频道一请求」，
	// 53 个频道 × 2 页 = 106 次串行 RPC，真机 87 秒；searchGlobal 固定 2 次请求。
	var next SearchCursor
	var more bool
	if opts.Scope == SearchScopeChannels {
		next, more = runChannelSearch(ctx, fetcher, opts.Query, opts.Cursor, opts.Pages, opts.Limit,
			addChunk, logf, true)
	} else {
		next, more = runChannelSearch(ctx, fetcher, opts.Query, opts.Cursor, opts.Pages, opts.Limit,
			addChunk, logf, false)
	}
	out.NextCursor = FormatSearchCursor(next)
	out.HasMore = more

	// ③ 逐频道深度模式（-per-channel）：对每个已加入频道单独 messages.search 翻页。
	//
	// 默认不开：它比 searchGlobal 慢一到两个数量级（请求数 = 频道数 × 页数），
	// 只适合「我就要把某个频道里的全部命中挖干净」这种明确场景。
	if opts.PerChannel {
		for _, ch := range joined {
			if pagesOf[ch.ChatID] > 0 {
				continue
			}
			offset := 0
			for p := 0; p < opts.Pages; p++ {
				chunk, serr := fetcher.PeerPage(ctx, ch.ChatID, opts.Query, offset, opts.Limit)
				if serr != nil {
					metaOf[ch.ChatID] = ch
					hasMoreOf[ch.ChatID] = false
					if errors.Is(serr, searchindex.ErrChannelPrivate) ||
						errors.Is(serr, searchindex.ErrChannelInvalid) {
						logf("跳过频道 %d（%v）", ch.ChatID, serr)
						break
					}
					logf("频道 %d 搜索失败：%v", ch.ChatID, serr)
					break
				}
				addChunk(ch, chunk)
				if !chunk.HasMore || chunk.Next.OffsetID == 0 {
					break
				}
				offset = chunk.Next.OffsetID
			}
		}
	}

	// ④ 统一落库：每条资源挂在它真实的频道上（同一频道只登记一个 source）。
	for chatID, entries := range entriesOf {
		if len(entries) == 0 {
			continue
		}
		ch := metaOf[chatID]
		kind := searchindex.SourceSearch
		if joinedSet[chatID] {
			kind = searchindex.SourceJoined
		}
		ref := ""
		switch {
		case strings.TrimSpace(ch.Username) != "":
			ref = "t.me/" + strings.TrimPrefix(ch.Username, "@")
		case chatID != 0:
			ref = fmt.Sprintf("t.me/c/%d", -chatID-channelFullIDBase)
		}
		sourceID, _, uerr := st.UpsertSource(ctx, searchindex.SourceChannel{
			Kind:         kind,
			Ref:          ref,
			ChatID:       chatID,
			Username:     ch.Username,
			Title:        ch.Title,
			ChatKind:     "channel",
			Enabled:      true,
			AccessStatus: searchindex.AccessReadable,
			CrawlMode:    "head",
			CrawlPages:   5,
		})
		if uerr != nil {
			logf("登记频道 %d 失败：%v", chatID, uerr)
			continue
		}

		item := ResourceSearchChannel{
			ChatID:   chatID,
			Title:    ch.Title,
			Username: ch.Username,
			SourceID: sourceID,
			Kind:     string(kind),
			Scanned:  len(entries),
			Pages:    pagesOf[chatID],
			HasMore:  hasMoreOf[chatID],
		}
		if !opts.PerChannel {
			// 聚合模式（searchGlobal）下整批结果横跨多个频道，「这个频道还有下一页」
			// 没有定义：非末条频道永远是 true，标出来只会误导。整体翻页看
			// result.HasMore / NextCursor。
			item.HasMore = false
		}
		res, werr := crawler.IngestSearchPage(ctx, sourceID, entries)
		if werr != nil {
			item.Error = werr.Error()
			logf("频道 %d 落库失败：%v", chatID, werr)
			out.Channels = append(out.Channels, item)
			continue
		}
		item.Resources = res.Resources
		item.Inserted = res.Inserted
		item.Updated = res.Updated
		out.Resources += res.Resources
		out.Inserted += res.Inserted
		out.Hints += res.Hints
		out.Scanned += len(entries)
		out.Channels = append(out.Channels, item)
	}

	out.ElapsedMs = time.Since(started).Milliseconds()
	return out, nil
}

// runChannelSearch 跑 searchGlobal 这一腿，返回下一页游标与是否还有更多。
//
// cursor 是上一次结果的续翻游标，零值表示从最新开始；翻页上限由 pages 控制。
// broadcastsOnly 决定搜「只频道」还是「频道 + 群组 + 私聊」。
func runChannelSearch(ctx context.Context, fetcher *SearchFetcher, query string, cursor SearchCursor,
	pages, limit int, add func(SearchedChannel, SearchChunk), logf func(string, ...any),
	broadcastsOnly bool) (SearchCursor, bool) {

	cur := cursor
	var next SearchCursor
	more := false
	for p := 0; p < pages; p++ {
		var chunk SearchChunk
		var err error
		if broadcastsOnly {
			chunk, err = fetcher.GlobalPage(ctx, query, cur, limit)
		} else {
			chunk, err = fetcher.GlobalPageAll(ctx, query, cur, limit)
		}
		if err != nil {
			logf("搜索第 %d 页失败：%v", p+1, err)
			return next, more
		}
		if len(chunk.Entries) == 0 {
			// 本页命中全是私聊/普通群（只当翻页锚点），不是资源但也不能当成「没有下一页」：
			// 以前这里直接 return false，接下来的页就永远翻不到。
			if !chunk.HasMore {
				return next, false
			}
			next = chunk.Next
			more = true
			cur = chunk.Next
			continue
		}
		// 一页可能横跨好几个频道：按 chatID 分组，交给上层按频道落库。
		for chatID, entries := range groupByChat(chunk.Entries) {
			meta := SearchedChannel{ChatID: chatID}
			for _, ch := range chunk.Channels {
				if ch.ChatID == chatID {
					meta = ch
					break
				}
			}
			add(meta, SearchChunk{
				Entries: entries,
				Next:    chunk.Next,
				HasMore: chunk.HasMore,
				Scanned: len(entries),
				Total:   chunk.Total,
			})
		}
		next = chunk.Next
		more = chunk.HasMore
		if !chunk.HasMore {
			break
		}
		cur = chunk.Next
	}
	return next, more
}

// groupByChat 把一页跨频道的条目按 chatID 分组（同一页可能横跨多个频道）。
func groupByChat(entries []searchindex.PageEntry) map[int64][]searchindex.PageEntry {
	out := make(map[int64][]searchindex.PageEntry, 4)
	for _, e := range entries {
		out[e.ChatID] = append(out[e.ChatID], e)
	}
	return out
}

// FormatSearchCursor 把续翻游标编码成可回传的字符串（"rate|peerId|peerKind|offsetId"）。
// 零值返回空串，表示「从最新开始」。
func FormatSearchCursor(cur SearchCursor) string {
	if cur.Rate == 0 && cur.PeerID == 0 && cur.OffsetID == 0 {
		return ""
	}
	return fmt.Sprintf("%d|%d|%s|%d", cur.Rate, cur.PeerID, cur.PeerKind, cur.OffsetID)
}

// ParseSearchCursor 解析 FormatSearchCursor 产出的游标；格式不对时返回零值（从最新开始），
// 而不是报错——游标只是加速续翻，坏了也不该让搜索失败。
func ParseSearchCursor(s string) SearchCursor {
	var cur SearchCursor
	s = strings.TrimSpace(s)
	if s == "" {
		return cur
	}
	parts := strings.Split(s, "|")
	if len(parts) != 4 {
		return SearchCursor{}
	}
	fmt.Sscanf(parts[0], "%d", &cur.Rate)
	fmt.Sscanf(parts[1], "%d", &cur.PeerID)
	cur.PeerKind = strings.TrimSpace(parts[2])
	fmt.Sscanf(parts[3], "%d", &cur.OffsetID)
	return cur
}
