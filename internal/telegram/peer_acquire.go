package telegram

// peer_acquire.go 是 v0.3.0「链接 → 可用 peer」的**唯一入口**（Phase C3）。
//
// 为什么要有这个文件：v0.3.0 起有两条来源（已加入频道 + 未加入公开频道），两者
// 都要先把用户给的一个链接（t.me/name、t.me/c/<id>/<msg>、@name、tg://…）变成
// 采集内核能直接用的 peer。以前这条逻辑散在 PreviewLink / ResolveChatLink 里，
// 各自带一点兜底；一旦两处行为不一致，就会出现「搜索能进、采集进不去」的怪现象。
//
// 这里**不复制任何解析算法**：
//   - 链接归一与种类判断复用 link.go 的 NormalizeTextLink
//   - 解析复用 link.go 的 ParseChatLink
//   - 私有 ID 兜底复用 messages.go 的 resolvePeer（通过注入的 ByID 调用，不改它的签名）
//
// 范围纪律：本文件只做「解析 + 取 peer」，不读会话历史、不写库、不判断频道是否能读
// （能不能读由采集内核根据 FetchPage 的错误来判）。

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
)

// acquirePeer 的两种失败结论。
var (
	// ErrPeerInvalid 表示链接本身不合格：邀请链接（需先加入）、网页链接、解析不出用户名/ID。
	ErrPeerInvalid = errors.New("telegram: 链接无效或不可解析")
	// ErrPeerUnresolvable 表示链接形态合法但解析不到会话（不存在 / 当前账号无权访问）。
	ErrPeerUnresolvable = errors.New("telegram: 会话无法解析")
	// ErrPeerJoinRequired 是 ErrPeerInvalid 的一个**可恢复子类**：邀请链接。
	//
	// 为什么要单独标出来：C4 的 CLI 要把「用户去加入一下就能读」和「这个频道确实没了」
	// 分开定退出码（3 / 4）与 access_status（join_required / invalid）。只看
	// ErrPeerInvalid 只能判「链接不合格」，分不出哪种是可恢复的。
	// 邀请链接同时满足 errors.Is(err, ErrPeerInvalid) 与 errors.Is(err, ErrPeerJoinRequired)。
	ErrPeerJoinRequired = errors.New("telegram: 邀请链接需先加入")
)

// PeerResolver 是 acquirePeer 依赖的最小网络面。*peers.Manager 直接满足它。
type PeerResolver interface {
	// Resolve 按用户名/电话解析会话。
	Resolve(ctx context.Context, from string) (peers.Peer, error)
	// FromInputPeer 把 InputPeer 还原成 Peer（含标题等元数据）。
	FromInputPeer(ctx context.Context, p tg.InputPeerClass) (peers.Peer, error)
}

// AcquiredPeer 是一次成功解析的结果。
type AcquiredPeer struct {
	// Link 是链接解析结果（含 MessageID，调用方需要单条消息时直接用）。
	Link MessageLink
	// Peer 是解析到的会话。
	Peer peers.Peer
	// InputPeer 可直接喂给 messages.getHistory 等 API。
	InputPeer tg.InputPeerClass
	// ChatID 是会话 ID（peer.ID() 优先，私有链接回落到链接里的 ID）。
	ChatID int64
	// Username 是公开用户名（私有链接为空）。
	Username string
	// Title 是会话标题。
	Title string
	// PeerKind 是 channel / chat / user 之一。
	PeerKind string
	// MarkedChatID 是 Telegram 的「标记 ID」（频道为 -100xxxx），落 source_channels.chat_id 用。
	// 与原始 channel id 的区别：原始 id 用于解析（ResolveChannelID），标记 id 用于跨工具对齐口径。
	MarkedChatID int64
}

// MarkedChatID 把原始会话 ID 换算成标记 ID：频道/超级群 → -(1000000000000+raw)，
// 其它（普通群、用户）保持原值不动。raw<=0 返回 0（表示未知，调用方不要覆盖库里的值）。
func MarkedChatID(raw int64) int64 {
	if raw <= 0 {
		return 0
	}
	return -1000000000000 - raw
}

// IsInviteRef 判断一条 ref 是不是邀请链接（t.me/+hash、t.me/joinchat/hash）。
//
// 邀请链接本期不做自动加入（见 r3 决策 2），CLI 在 add/confirm 阶段就要拒掉，
// 而不是收成 username 再在采集时才发现要加入。
func IsInviteRef(raw string) bool {
	_, kind, ok := NormalizeTextLink(raw)
	return ok && kind == LinkKindInvite
}

// privateChatParts 解析私有链接的两种形态：t.me/c/<chatID> 与 t.me/c/<chatID>/<msgID>。
//
// 为什么不直接用 ParseChatLink：link.go 里私有链接必须带消息号（对「预览单条消息」是对的），
// 但采集/探针只需要会话本身，`t.me/c/<chatID>` 这种没消息号的形态同样合法，必须支持。
func privateChatParts(norm string) (chatID int64, msgID int, ok bool) {
	s := strings.ToLower(strings.TrimSpace(norm))
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "www.")
	if i := strings.IndexAny(s, "?"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSuffix(s, "/")
	if !strings.HasPrefix(s, "t.me/c/") {
		return 0, 0, false
	}
	segs := strings.Split(strings.TrimPrefix(s, "t.me/c/"), "/")
	if len(segs) == 0 || len(segs) > 2 {
		return 0, 0, false
	}
	id, err := strconv.ParseInt(segs[0], 10, 64)
	if err != nil || id <= 0 {
		return 0, 0, false
	}
	if len(segs) == 2 {
		m, err := strconv.Atoi(segs[1])
		if err != nil || m <= 0 {
			return 0, 0, false
		}
		msgID = m
	}
	return id, msgID, true
}

// PeerAcquirer 是「链接 → peer」的入口。
type PeerAcquirer struct {
	// Resolver 是解析器（生产传 *peers.Manager）。
	Resolver PeerResolver
	// ByID 是私有链接（t.me/c/<id>）按 ID 兜底解析；生产传 resolvePeer 的包装。
	ByID func(ctx context.Context, chatID int64) (tg.InputPeerClass, error)
}

// NewPeerAcquirer 组装生产实现：复用既有 manager 与 resolvePeer，不重写算法。
func NewPeerAcquirer(manager *peers.Manager) *PeerAcquirer {
	if manager == nil {
		return &PeerAcquirer{}
	}
	return &PeerAcquirer{
		Resolver: manager,
		ByID: func(ctx context.Context, chatID int64) (tg.InputPeerClass, error) {
			return resolvePeer(ctx, manager, chatID)
		},
	}
}

// Acquire 把一条链接变成可用 peer。
//
// 分支（与测试一一对应）：
//  1. 归一化失败 → ErrPeerInvalid
//  2. 邀请链接 t.me/+hash、t.me/joinchat/hash → ErrPeerInvalid（必须先加入，无法用用户名解析）
//  3. 网页链接 → ErrPeerInvalid
//  4. ParseChatLink 失败 → ErrPeerInvalid
//  5. 用户名解析不到 → ErrPeerUnresolvable
//  6. 私有 ID 兜底解析不到 → ErrPeerUnresolvable
func (a *PeerAcquirer) Acquire(ctx context.Context, raw string) (AcquiredPeer, error) {
	var out AcquiredPeer
	if a == nil || a.Resolver == nil {
		return out, fmt.Errorf("%w: acquirer 未初始化", ErrPeerInvalid)
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out, fmt.Errorf("%w: 空链接", ErrPeerInvalid)
	}

	norm, kind, ok := NormalizeTextLink(raw)
	if !ok {
		return out, fmt.Errorf("%w: 不是可识别的链接 %q", ErrPeerInvalid, raw)
	}
	switch kind {
	case LinkKindInvite:
		// 邀请链接只能先加入再看，当前阶段没有 join 流程 → 判 invalid，
		// 但同时打上「可恢复」标记（ErrPeerJoinRequired），让采集侧把它记成
		// join_required 而不是 invalid（见 C3 的 R3-2：可恢复状态不得软删证据）。
		return out, fmt.Errorf("%w: %w: 邀请链接需要先加入频道（%s）",
			ErrPeerInvalid, ErrPeerJoinRequired, norm)
	case LinkKindWeb:
		return out, fmt.Errorf("%w: 网页链接不是会话链接（%s）", ErrPeerInvalid, norm)
	}

	link, err := ParseChatLink(norm)
	if err != nil {
		if cid, mid, okPrivate := privateChatParts(norm); okPrivate {
			// 私有链接缺消息号也接受（采集只要会话）。
			link = MessageLink{Raw: norm, InternalID: cid, MessageID: mid}
		} else {
			return out, fmt.Errorf("%w: %v", ErrPeerInvalid, err)
		}
	}
	out.Link = link
	out.Username = link.Username
	out.ChatID = link.InternalID

	if link.Username != "" {
		peer, err := a.Resolver.Resolve(ctx, link.Username)
		if err != nil || peer == nil {
			return out, fmt.Errorf("%w: 用户名 %q 解析失败（可能不存在或当前账号无权访问）: %v",
				ErrPeerUnresolvable, link.Username, err)
		}
		return fillAcquired(out, peer), nil
	}

	if link.InternalID == 0 {
		return out, fmt.Errorf("%w: 链接里既没有用户名也没有频道 ID（%s）", ErrPeerInvalid, norm)
	}
	if a.ByID == nil {
		return out, fmt.Errorf("%w: 私有链接 %d 没有 ID 解析器", ErrPeerUnresolvable, link.InternalID)
	}
	inputPeer, err := a.ByID(ctx, link.InternalID)
	if err != nil || inputPeer == nil {
		return out, fmt.Errorf("%w: 私有频道 %d 兜底解析失败: %v", ErrPeerUnresolvable, link.InternalID, err)
	}
	peer, err := a.Resolver.FromInputPeer(ctx, inputPeer)
	if err != nil || peer == nil {
		return out, fmt.Errorf("%w: 私有频道 %d 取 Peer 失败: %v", ErrPeerUnresolvable, link.InternalID, err)
	}
	got := fillAcquired(out, peer)
	if got.InputPeer == nil {
		got.InputPeer = inputPeer
	}
	if got.ChatID == 0 {
		got.ChatID = link.InternalID
	}
	got.MarkedChatID = MarkedChatID(got.ChatID)
	return got, nil
}

// fillAcquired 用解析到的 peer 补齐结果字段。
func fillAcquired(out AcquiredPeer, peer peers.Peer) AcquiredPeer {
	out.Peer = peer
	out.InputPeer = peer.InputPeer()
	if id := peer.ID(); id != 0 {
		out.ChatID = id
	}
	if name := peer.VisibleName(); name != "" {
		out.Title = name
	}
	if un, ok := peer.Username(); ok && un != "" {
		out.Username = un
	}
	out.PeerKind = peerKindOf(out.InputPeer)
	if out.PeerKind == "channel" {
		out.MarkedChatID = MarkedChatID(out.ChatID)
	}
	return out
}

// peerKindOf 由 InputPeer 的类型判断会话种类（广播频道与超级群在这个层面都是 channel，
// 具体是广播还是群要看实体，属于采集阶段用 FetchPage 的错误去判的事，不在这里猜）。
func peerKindOf(p tg.InputPeerClass) string {
	switch p.(type) {
	case *tg.InputPeerChannel, *tg.InputPeerChannelFromMessage:
		return "channel"
	case *tg.InputPeerChat:
		return "chat"
	case *tg.InputPeerUser, *tg.InputPeerUserFromMessage, *tg.InputPeerSelf:
		return "user"
	default:
		return ""
	}
}

// IsPeerInvalid 判断错误是否为「链接本身不合格」。
func IsPeerInvalid(err error) bool { return errors.Is(err, ErrPeerInvalid) }

// IsPeerUnresolvable 判断错误是否为「链接合格但解析不到会话」。
func IsPeerUnresolvable(err error) bool { return errors.Is(err, ErrPeerUnresolvable) }

// IsPeerJoinRequired 判断是不是「先加入就能读」的邀请链接（可恢复）。
func IsPeerJoinRequired(err error) bool { return errors.Is(err, ErrPeerJoinRequired) }
