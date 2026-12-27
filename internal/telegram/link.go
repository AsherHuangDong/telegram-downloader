package telegram

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"

	"github.com/iyear/tdl/core/tmedia"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// MessageLink 是一条 Telegram 消息链接的解析结果。
//
// 对应 tdl 的 -u/--url 参数，支持的形态：
//
//	https://t.me/name/123
//	https://t.me/name/123?single
//	https://t.me/name/123?thread=456
//	https://t.me/name/123?comment=789
//	https://t.me/c/1234567890/123          （私有频道）
//	https://t.me/name/456/123              （话题/子频道形态）
//	t.me/name/123                          （省略协议）
type MessageLink struct {
	// Raw 原始输入。
	Raw string `json:"raw"`
	// Username 公开会话的用户名（私有链接为空）。
	Username string `json:"username"`
	// InternalID 私有链接 t.me/c/<id> 里的频道 ID。
	InternalID int64 `json:"internalId"`
	// MessageID 消息 ID。
	MessageID int `json:"messageId"`
	// ThreadID 话题 ID（forum / 评论区）。
	ThreadID int `json:"threadId"`
	// CommentID 评论 ID。
	CommentID int `json:"commentId"`
}

// ParseMessageLink 解析一条消息链接。
func ParseMessageLink(raw string) (MessageLink, error) {
	return parseLink(raw, true)
}

// ParseChatLink 解析一条会话链接，消息 ID 可选（@name、t.me/name 也能解析）。
func ParseChatLink(raw string) (MessageLink, error) {
	return parseLink(raw, false)
}

// parseLink 是 ParseMessageLink / ParseChatLink 的公共实现。
//
// requireMessage 为 true 时强制要求带消息 ID（下载单条消息的场景），
// 为 false 时允许只指向会话（点正文里的频道链接跳过去看最新消息）。
func parseLink(raw string, requireMessage bool) (MessageLink, error) {
	out := MessageLink{}
	text := strings.TrimSpace(raw)
	if text == "" {
		return out, apperr.New(apperr.CodeInvalidArgument, "链接不能为空")
	}
	out.Raw = text

	// 正文里的 @name 提法：等价于 t.me/name。
	if strings.HasPrefix(text, "@") && !strings.ContainsAny(text, "/?#") {
		name := strings.TrimPrefix(text, "@")
		if name == "" {
			return out, apperr.New(apperr.CodeInvalidArgument, "用户名不能为空")
		}
		out.Username = name
		return out, nil
	}
	if !strings.Contains(text, "/") && !strings.Contains(text, "://") {
		// 纯用户名也接受（调用方偶尔会直接传 name）。
		if isPlainUsername(text) {
			out.Username = text
			return out, nil
		}
	}

	// 补协议再按 URL 解析；tg://resolve?domain=... 也一并归一化。
	normalized := text
	if strings.HasPrefix(normalized, "tg://") {
		normalized = "https://" + strings.TrimPrefix(normalized, "tg://")
	}
	if !strings.Contains(normalized, "://") {
		normalized = "https://" + normalized
	}

	u, err := url.Parse(normalized)
	if err != nil {
		return out, apperr.New(apperr.CodeInvalidArgument, "链接格式无法识别："+text)
	}

	host := strings.ToLower(u.Hostname())
	switch host {
	case "t.me", "www.t.me", "telegram.me", "www.telegram.me", "telegram.dog", "www.telegram.dog", "resolve":
	default:
		return out, apperr.New(apperr.CodeInvalidArgument, "不是 Telegram 消息链接："+text)
	}

	segments := make([]string, 0, 4)
	for _, part := range strings.Split(u.Path, "/") {
		if part = strings.TrimSpace(part); part != "" {
			segments = append(segments, part)
		}
	}

	query := u.Query()
	if v := query.Get("thread"); v != "" {
		out.ThreadID, _ = strconv.Atoi(v)
	}
	if v := query.Get("comment"); v != "" {
		out.CommentID, _ = strconv.Atoi(v)
	}
	if domain := query.Get("domain"); domain != "" && len(segments) == 0 {
		// tg://resolve?domain=name&post=123
		segments = append(segments, domain)
		if post := query.Get("post"); post != "" {
			segments = append(segments, post)
		}
	}

	switch {
	case len(segments) == 0:
		return out, apperr.New(apperr.CodeInvalidArgument, "链接里没有会话信息："+text)

	case strings.EqualFold(segments[0], "c"):
		// t.me/c/<internalID>/<msgID>[/<threadID>]
		if len(segments) < 3 {
			return out, apperr.New(apperr.CodeInvalidArgument, "私有链接缺少消息 ID："+text)
		}
		id, convErr := strconv.ParseInt(segments[1], 10, 64)
		if convErr != nil || id <= 0 {
			return out, apperr.New(apperr.CodeInvalidArgument, "私有链接里的会话 ID 无效："+segments[1])
		}
		out.InternalID = id
		msgID, convErr := strconv.Atoi(segments[2])
		if convErr != nil || msgID <= 0 {
			return out, apperr.New(apperr.CodeInvalidArgument, "私有链接里的消息 ID 无效："+segments[2])
		}
		out.MessageID = msgID
		if len(segments) >= 4 && out.ThreadID == 0 {
			out.ThreadID, _ = strconv.Atoi(segments[3])
		}

	case strings.EqualFold(segments[0], "s"):
		// t.me/s/<username>/<msgID>：网页预览链接，语义与公开链接一致。
		if len(segments) < 3 {
			return out, apperr.New(apperr.CodeInvalidArgument, "预览链接缺少消息 ID："+text)
		}
		out.Username = segments[1]
		out.MessageID, _ = strconv.Atoi(segments[2])

	default:
		out.Username = strings.TrimPrefix(segments[0], "@")
		if len(segments) >= 2 {
			out.MessageID, _ = strconv.Atoi(segments[1])
		}
		if len(segments) >= 3 {
			// t.me/name/<threadID>/<msgID>
			threadID, convErr := strconv.Atoi(segments[1])
			msgID, convErr2 := strconv.Atoi(segments[2])
			if convErr == nil && convErr2 == nil {
				if out.ThreadID == 0 {
					out.ThreadID = threadID
				}
				out.MessageID = msgID
			}
		}
	}

	if out.Username == "" && out.InternalID == 0 {
		return out, apperr.New(apperr.CodeInvalidArgument, "链接里没有可识别的会话："+text)
	}
	if requireMessage && out.MessageID <= 0 {
		return out, apperr.New(apperr.CodeInvalidArgument,
			"链接里没有消息 ID，请复制某条消息的链接（形如 https://t.me/name/123）")
	}
	return out, nil
}

// isPlainUsername 判断字符串是否像一个 Telegram 用户名（不需要协议与斜杠）。
func isPlainUsername(s string) bool {
	if len(s) < 4 || len(s) > 40 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
		default:
			return false
		}
	}
	return true
}

// 正文链接的两种种类。
const (
	// LinkKindTG Telegram 会话/消息链接（点开要跳到对应频道）。
	LinkKindTG = "tg"
	// LinkKindWeb 普通网页（交给系统浏览器打开）。
	LinkKindWeb = "web"
	// LinkKindInvite 频道邀请链接（t.me/+hash、t.me/joinchat/hash）。
	//
	// 这种链接没法用用户名解析，必须先加入才能跳，界面据此给提示。
	LinkKindInvite = "invite"
)

// NormalizeTextLink 归一化正文里出现的链接，并判断它是会话链接还是普通网页。
//
// 返回 (可解析的地址, 种类, 是否有效)。tg://resolve?domain=… 保留成
// https://resolve?domain=…，由 ParseChatLink 里的 resolve 分支处理。
func NormalizeTextLink(raw string) (string, string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(s, "@") && isPlainUsername(strings.TrimPrefix(s, "@")) {
		return "https://t.me/" + strings.TrimPrefix(s, "@"), LinkKindTG, true
	}
	if strings.HasPrefix(lower, "tg://") {
		return "https://" + s[len("tg://"):], LinkKindTG, true
	}

	rest := lower
	hasScheme := false
	for _, prefix := range []string{"https://", "http://"} {
		if strings.HasPrefix(rest, prefix) {
			rest = strings.TrimPrefix(rest, prefix)
			hasScheme = true
			break
		}
	}
	rest = strings.TrimPrefix(rest, "www.")

	for _, host := range []string{"t.me/", "telegram.me/", "telegram.dog/"} {
		if strings.HasPrefix(rest, host) {
			tail := strings.TrimPrefix(rest, host)
			// 邀请链接：t.me/+hash、t.me/joinchat/hash，走不了用户名校验。
			if strings.HasPrefix(tail, "+") || strings.HasPrefix(tail, "joinchat/") {
				return "https://" + rest, LinkKindInvite, true
			}
			return "https://" + rest, LinkKindTG, true
		}
	}
	if hasScheme {
		return s, LinkKindWeb, true
	}
	return "", "", false
}

// ChatTarget 是一条会话链接解析后的定位结果。
type ChatTarget struct {
	// URL 原始链接。
	URL string `json:"url"`
	// Chat 会话。
	Chat Chat `json:"chat"`
	// MessageID 要定位的消息 ID（0 表示只看会话最新消息）。
	MessageID int `json:"messageId"`
	// ThreadID 话题 ID（0 表示无）。
	ThreadID int `json:"threadId"`
	// CommentID 评论 ID（0 表示无）。
	CommentID int `json:"commentId"`
}

// ResolveChatLink 把会话链接解析成会话与消息定位信息。
//
// 与 ResolveMessageLink 的区别：这里允许链接里没有消息 ID（@name、t.me/name），
// 点正文里的频道链接时只需要跳到那个频道。
func (c *Client) ResolveChatLink(ctx context.Context, raw string) (ChatTarget, error) {
	link, err := ParseChatLink(raw)
	if err != nil {
		return ChatTarget{}, err
	}

	manager := c.Peers(ctx)
	if manager == nil {
		return ChatTarget{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	peer, err := c.peerOfLink(ctx, manager, link)
	if err != nil {
		return ChatTarget{}, err
	}

	return ChatTarget{
		URL:       raw,
		Chat:      chatOfPeer(peer),
		MessageID: link.MessageID,
		ThreadID:  link.ThreadID,
		CommentID: link.CommentID,
	}, nil
}

// LinkTarget 是链接解析后的会话与消息定位信息。
type LinkTarget struct {
	// URL 原始链接。
	URL string `json:"url"`
	// ChatID 会话 ID。
	ChatID int64 `json:"chatId"`
	// ChatName 会话名称。
	ChatName string `json:"chatName"`
	// MessageID 消息 ID。
	MessageID int `json:"messageId"`
	// ThreadID 话题 ID（0 表示无）。
	ThreadID int `json:"threadId"`
	// CommentID 评论 ID（0 表示无）。
	CommentID int `json:"commentId"`
}

// LinkItem 是链接对应消息的可下载信息（用于下载前预览）。
type LinkItem struct {
	LinkTarget
	// Caption 消息文本。
	Caption string `json:"caption"`
	// FileName 原始文件名。
	FileName string `json:"fileName"`
	// Size 字节数。
	Size int64 `json:"size"`
	// MediaKind 媒体种类（photo / document，空表示无媒体）。
	MediaKind MediaKind `json:"mediaKind"`
	// GroupedID 相册分组 ID（0 表示不属于相册）。
	GroupedID int64 `json:"groupedId"`
}

// ResolveMessageLink 把消息链接解析成会话与消息定位信息。
func (c *Client) ResolveMessageLink(ctx context.Context, raw string) (LinkTarget, error) {
	link, err := ParseMessageLink(raw)
	if err != nil {
		return LinkTarget{}, err
	}

	manager := c.Peers(ctx)
	if manager == nil {
		return LinkTarget{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	peer, err := c.peerOfLink(ctx, manager, link)
	if err != nil {
		return LinkTarget{}, err
	}

	return LinkTarget{
		URL:       raw,
		ChatID:    peer.ID(),
		ChatName:  peer.VisibleName(),
		MessageID: link.MessageID,
		ThreadID:  link.ThreadID,
		CommentID: link.CommentID,
	}, nil
}

// peerOfLink 把链接里的用户名 / 私有 ID 解析成 peers.Peer。
func (c *Client) peerOfLink(ctx context.Context, manager *peers.Manager, link MessageLink) (peers.Peer, error) {
	if link.Username != "" {
		peer, err := manager.Resolve(ctx, link.Username)
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeNotFound,
				"无法解析链接里的会话："+link.Username+"（可能不存在或当前账号无权访问）", err)
		}
		return peer, nil
	}

	inputPeer, err := resolvePeer(ctx, manager, link.InternalID)
	if err != nil {
		return nil, err
	}
	peer, err := manager.FromInputPeer(ctx, inputPeer)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeNotFound, "无法解析私有链接里的会话", err)
	}
	return peer, nil
}

// PreviewLink 解析链接并读出消息的媒体信息，用于下载前预览。
func (c *Client) PreviewLink(ctx context.Context, raw string) (LinkItem, error) {
	target, err := c.ResolveMessageLink(ctx, raw)
	if err != nil {
		return LinkItem{}, err
	}

	manager := c.Peers(ctx)
	if manager == nil {
		return LinkItem{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	inputPeer, err := resolvePeer(ctx, manager, target.ChatID)
	if err != nil {
		return LinkItem{}, err
	}

	msg, err := c.rawMessage(ctx, inputPeer, target.MessageID)
	if err != nil {
		return LinkItem{}, err
	}

	item := LinkItem{LinkTarget: target, Caption: msg.Message}
	if grouped, ok := msg.GetGroupedID(); ok {
		item.GroupedID = grouped
	}
	if raw, ok := msg.GetMedia(); ok {
		if media, ok := tmedia.ExtractMedia(raw); ok {
			// 与消息列表、下载落盘使用同一个名字来源：有上传时的真实文件名就用真的；
			// 没有时先用消息文案，连文案都没有才用 类型_消息ID。预览里显示什么就下载成什么。
			item.FileName = prettyName(media.Name, raw, msg.Message, target.MessageID, mimeOf(raw))
			item.Size = media.Size
			item.MediaKind = mediaKindOf(raw)
		}
	}
	return item, nil
}

// rawMessage 按消息 ID 精确取一条原始消息。
//
// 频道走 channels.getMessages，用户/普通群走 messages.getMessages，
// 与 ResolveMedia 用的是同一套「按 ID 直取」策略。
func (c *Client) rawMessage(ctx context.Context, peer tg.InputPeerClass, messageID int) (*tg.Message, error) {
	api := c.API()
	if api == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	ids := []tg.InputMessageClass{&tg.InputMessageID{ID: messageID}}

	var (
		result tg.MessagesMessagesClass
		err    error
	)
	if channel, ok := peer.(*tg.InputPeerChannel); ok {
		result, err = api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: channel.ChannelID, AccessHash: channel.AccessHash},
			ID:      ids,
		})
	} else {
		result, err = api.MessagesGetMessages(ctx, ids)
	}
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeNetwork, "获取消息内容失败", err)
	}

	for _, item := range rawMessages(result) {
		m, ok := item.(*tg.Message)
		if !ok || m.ID != messageID {
			continue
		}
		return m, nil
	}
	return nil, apperr.New(apperr.CodeNotFound, fmt.Sprintf("消息 %d 不存在或已被删除", messageID))
}

// ResolveChatRef 把「会话 ID 或 @用户名」解析成会话定位信息。
//
// 供转发（--to）与上传（--chat / --to）使用：两者都允许用用户名指定目标。
func (c *Client) ResolveChatRef(ctx context.Context, ref string) (Chat, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Chat{}, apperr.New(apperr.CodeInvalidArgument, "目标会话不能为空")
	}

	manager := c.Peers(ctx)
	if manager == nil {
		return Chat{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	// 纯数字按 ID 解析，其余按用户名/链接解析。
	if id, err := strconv.ParseInt(strings.TrimPrefix(ref, "-100"), 10, 64); err == nil && !strings.HasPrefix(ref, "@") {
		inputPeer, resolveErr := resolvePeer(ctx, manager, id)
		if resolveErr == nil {
			if peer, perr := manager.FromInputPeer(ctx, inputPeer); perr == nil {
				return chatOfPeer(peer), nil
			}
		}
	}

	peer, err := manager.Resolve(ctx, ref)
	if err != nil {
		return Chat{}, apperr.Wrap(apperr.CodeNotFound, "无法解析目标会话："+ref, err)
	}
	return chatOfPeer(peer), nil
}

// chatOfPeer 把 peers.Peer 转成会话视图对象。
func chatOfPeer(peer peers.Peer) Chat {
	ch := Chat{ID: peer.ID(), Title: peer.VisibleName()}
	if username, ok := peer.Username(); ok {
		ch.Username = username
	}
	switch peer.(type) {
	case peers.User:
		ch.Type = ChatPrivate
	case peers.Chat:
		ch.Type = ChatGroup
	case peers.Channel:
		ch.Type = ChatChannel
	}
	return ch
}
