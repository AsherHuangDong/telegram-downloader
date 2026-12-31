package telegram

// history_fetcher.go 是 searchindex.PageFetcher 的真实现（Phase C4）。
//
// 职责边界：
//   - 本文件只做「按 sourceId 读一页历史 → 转成 PageEntry」；
//   - 分类（C2）、身份判定与落库（C3）全部在下游，这里一个字都不判；
//   - **绝不读 source_channels.access_hash**：peer 一律由 PeerAcquirer 现场解析
//     （SourcePeers.InputPeer → Acquire → peers.Manager），库里的 hash 只做诊断。
//
// 字段来源（§5 交付清单的代码依据）：
//
//	MessageID / Date   ← tg.Message.ID / tg.Message.Date（原始实体）
//	DocumentID         ← tg.Document.ID 或 tg.Photo.ID（index.go indexEntryOf，与索引层同一套）
//	Size / MediaKind   ← tmedia.ExtractMedia 的结果 + DocumentAttribute 判定（同样复用 indexEntryOf）
//	Mime               ← mimeOf(rawMedia)（names.go，与下载落盘口径一致）
//	FileName           ← docFileName(doc)（alt.go）；照片没有上传文件名，留空
//	Text               ← 有媒体时是 caption，纯文本消息是正文
//	Links              ← 正文 entities 里的 t.me 链接（textLinks，Kind=LinkKindTG）+ 裸链接兜底
//
// 明确留空的两种：照片的 FileName（Telegram 不给）、webpage 预览的 HasMedia（tmedia 提取不到
// 可下载媒体，C2 分类器据此把它当文本三类处理——见 classify.go 的媒体优先规则）。

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/pczx/telegram-downloader/internal/searchindex"
)

// maxPageLinks 是一页里单条消息最多保留多少条链接（防止超长清单把行撑爆）。
const maxPageLinks = 20

// PeerSource 按 sourceId 提供可读 peer。生产实现是 SourcePeers，测试可注入假实现。
type PeerSource interface {
	// InputPeer 返回已解析好的 peer 与它的元数据。
	InputPeer(ctx context.Context, sourceID string) (tg.InputPeerClass, AcquiredPeer, error)
}

// SourcePeers 是一轮采集期间「sourceId → peer」的缓存。
//
// 为什么要缓存：CrawlOnce 每翻一页都会问一次 peer，而 Acquire 会走一次网络解析；
// 一页一次解析既慢又容易撞 FLOOD_WAIT。采一轮只解析一次，之后复用。
type SourcePeers struct {
	mu       sync.Mutex
	acquirer *PeerAcquirer
	refs     map[string]string
	cache    map[string]tg.InputPeerClass
	meta     map[string]AcquiredPeer
}

// NewSourcePeers 组装缓存：refs 是「sourceId → 源里的 ref（链接/用户名）」。
func NewSourcePeers(acquirer *PeerAcquirer, refs map[string]string) *SourcePeers {
	return &SourcePeers{
		acquirer: acquirer,
		refs:     refs,
		cache:    map[string]tg.InputPeerClass{},
		meta:     map[string]AcquiredPeer{},
	}
}

// InputPeer 取（必要时解析）某个源的 peer。
func (p *SourcePeers) InputPeer(ctx context.Context, sourceID string) (tg.InputPeerClass, AcquiredPeer, error) {
	if p == nil || p.acquirer == nil {
		return nil, AcquiredPeer{}, fmt.Errorf("%w: peer 解析器未初始化", ErrPeerInvalid)
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	if ip, ok := p.cache[sourceID]; ok {
		return ip, p.meta[sourceID], nil
	}
	ref := p.refs[sourceID]
	if ref == "" {
		return nil, AcquiredPeer{}, fmt.Errorf("%w: 源 %q 没有 ref（只给了 chatId 的源无法现场解析）",
			ErrPeerInvalid, sourceID)
	}
	got, err := p.acquirer.Acquire(ctx, ref)
	if err != nil {
		return nil, got, err
	}
	p.cache[sourceID] = got.InputPeer
	p.meta[sourceID] = got
	return got.InputPeer, got, nil
}

// Forget 丢掉某个源的缓存（probe 重探时用，保证拿到的是最新解析结果）。
func (p *SourcePeers) Forget(sourceID string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.cache, sourceID)
	delete(p.meta, sourceID)
}

// HistoryFetcher 实现 searchindex.PageFetcher。
type HistoryFetcher struct {
	client *Client
	peers  PeerSource
}

// NewHistoryFetcher 组装真 fetcher。
func NewHistoryFetcher(client *Client, peers PeerSource) *HistoryFetcher {
	return &HistoryFetcher{client: client, peers: peers}
}

// FetchPage 读一页历史。
//
// offsetID 语义与 searchindex.PageFetcher 一致：上界（不含），0 表示从最新开始。
// 失败按 C3 约定返回 searchindex.ErrChannelPrivate / ErrChannelInvalid / *ErrFloodWait。
func (f *HistoryFetcher) FetchPage(ctx context.Context, sourceID string, offsetID int64, limit int) ([]searchindex.PageEntry, error) {
	if f == nil || f.client == nil || f.peers == nil {
		return nil, fmt.Errorf("%w: fetcher 未初始化", searchindex.ErrChannelInvalid)
	}
	inputPeer, _, err := f.peers.InputPeer(ctx, sourceID)
	if err != nil {
		return nil, mapPeerError(err)
	}
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	if offsetID < 0 {
		offsetID = 0
	}

	raw, err := f.client.fetchHistoryPage(ctx, inputPeer, 0, int(offsetID), limit)
	if err != nil {
		return nil, mapFetchError(err)
	}
	return pageEntries(raw), nil
}

// pageEntries 把原始消息转成 PageEntry（纯函数，单测直接喂 tg.Message）。
//
// 顺序保持服务端返回的顺序（新的在前，ID 递减），采集内核靠末条的 MessageID 推下一页。
func pageEntries(raw []tg.MessageClass) []searchindex.PageEntry {
	out := make([]searchindex.PageEntry, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(*tg.Message)
		if !ok {
			// MessageService / MessageEmpty 不是内容消息，跳过。
			continue
		}
		out = append(out, pageEntryOf(m))
	}
	return out
}

// pageEntryOf 单条消息 → PageEntry。
func pageEntryOf(m *tg.Message) searchindex.PageEntry {
	e := searchindex.PageEntry{
		MessageID: int64(m.ID),
		Date:      time.Unix(int64(m.Date), 0).UTC(),
	}

	text := m.Message
	if entry, ok := indexEntryOf(m); ok {
		// 有可下载媒体：身份字段一律取原始实体 / tmedia 的结果，不自己猜。
		e.Facts = searchindex.MsgFacts{
			HasMedia:  true,
			MediaKind: mediaKindFact(entry.Kind),
			Text:      entry.Caption,
			FileName:  mediaFileName(m),
		}
		e.DocumentID = entry.DocumentID
		e.Size = entry.Size
		e.Mime = entry.Mime
		text = entry.Caption
	} else {
		e.Facts = searchindex.MsgFacts{Text: text}
	}

	e.Links = tgLinks(text, m.Entities)
	return e
}

// mediaKindFact 把 indexEntryOf 的 Kind 映射成 MsgFacts.MediaKind 的取值域。
//
// indexEntryOf 的 "file" 在分类器里叫 "document"；除此之外一一对应。
func mediaKindFact(kind string) string {
	if kind == "file" {
		return string(searchindex.ClassDocument)
	}
	return kind
}

// mediaFileName 取媒体的**上传原始文件名**（照片没有，返回空）。
//
// 刻意不用 IndexEntry.Name：那个是落盘用的展示名（prettyName 会补后缀、加集数），
// 塞进分类器会把「01.mp4」这类判定带偏。
func mediaFileName(m *tg.Message) string {
	raw, ok := m.GetMedia()
	if !ok {
		return ""
	}
	doc, ok := raw.(*tg.MessageMediaDocument)
	if !ok {
		return ""
	}
	d, ok := doc.Document.(*tg.Document)
	if !ok {
		return ""
	}
	return docFileName(d)
}

// tgLinks 抽出正文里的 Telegram 链接（t.me / telegram.me / tg://），去重保序。
func tgLinks(text string, entities []tg.MessageEntityClass) []string {
	if text == "" {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, 4)
	for _, l := range textLinks(text, entities) {
		if l.Kind != LinkKindTG {
			continue
		}
		url := l.URL
		if url == "" || seen[url] {
			continue
		}
		seen[url] = true
		out = append(out, url)
		if len(out) >= maxPageLinks {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// mapPeerError 把 acquire 的失败翻成 C3 的三个错误类型。
//
// 邀请链接 → ErrChannelPrivate（join_required，可恢复：用户加入后重探就能读）；
// 其它链接不合格 / 解析不到 → ErrChannelInvalid（当前账号确实读不到）。
func mapPeerError(err error) error {
	switch {
	case IsPeerJoinRequired(err):
		return fmt.Errorf("%w: %v", searchindex.ErrChannelPrivate, err)
	case IsPeerInvalid(err):
		return fmt.Errorf("%w: %v", searchindex.ErrChannelInvalid, err)
	case IsPeerUnresolvable(err):
		return fmt.Errorf("%w: %v", searchindex.ErrChannelInvalid, err)
	default:
		return fmt.Errorf("%w: %v", searchindex.ErrChannelInvalid, err)
	}
}

// mapFetchError 把读历史失败翻成 C3 的三个错误类型。
//
// 用类型判断（tgerr.As / tgerr.AsFloodWait），绝不解析错误文本。
func mapFetchError(err error) error {
	if err == nil {
		return nil
	}
	if d, ok := tgerr.AsFloodWait(err); ok {
		secs := int(d.Seconds())
		if secs <= 0 {
			secs = 1
		}
		return &searchindex.ErrFloodWait{Seconds: secs}
	}
	if rpcErr, ok := tgerr.As(err); ok {
		switch {
		case rpcErr.IsOneOf("CHANNEL_PRIVATE", "CHANNEL_PRIVATE_JOIN_REQUIRED"):
			return fmt.Errorf("%w: %v", searchindex.ErrChannelPrivate, err)
		case rpcErr.IsOneOf("CHANNEL_INVALID", "CHANNEL_INVALID_ID", "PEER_ID_INVALID",
			"CHAT_FORBIDDEN", "CHANNEL_PUBLIC_GROUP_NA", "USER_BANNED_IN_CHANNEL"):
			return fmt.Errorf("%w: %v", searchindex.ErrChannelInvalid, err)
		}
	}
	return err
}
