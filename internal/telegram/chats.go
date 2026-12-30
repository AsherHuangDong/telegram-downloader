package telegram

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"

	"github.com/gotd/td/telegram/message/peer"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// ChatType 是会话类型。
type ChatType string

const (
	// ChatPrivate 私聊。
	ChatPrivate ChatType = "private"
	// ChatGroup 群组 / 超级群组。
	ChatGroup ChatType = "group"
	// ChatChannel 频道 / 广播。
	ChatChannel ChatType = "channel"
	// ChatBot 机器人私聊。
	ChatBot ChatType = "bot"
)

// Chat 是一个会话（对话框）。
type Chat struct {
	// ID 会话 ID（user / chat / channel 的 ID）。
	ID int64 `json:"id"`
	// Type 会话类型。
	Type ChatType `json:"type"`
	// Title 显示名称。
	Title string `json:"title"`
	// Username 用户名（无则为空）。
	Username string `json:"username"`
	// LastMessageID 最后一条消息 ID。
	LastMessageID int `json:"lastMessageId"`
	// LastDate 最后一条消息时间戳。
	LastDate int `json:"lastDate"`
	// UnreadCount 未读数。
	UnreadCount int `json:"unreadCount"`
	// Pinned 是否置顶。
	Pinned bool `json:"pinned"`
	// HasAvatar 是否有真实头像（没有时前端显示默认图标，不发起取图请求）。
	HasAvatar bool `json:"hasAvatar"`
}

// ChatQuery 是会话列表查询参数。
type ChatQuery struct {
	// Offset 跳过的会话数量。
	Offset int
	// Limit 返回条数上限，<=0 时使用默认值 50。
	Limit int
	// Search 按名称过滤（非空时生效，仅在前端侧过滤已加载数据）。
	Search string
}

// ListChats 分页返回会话列表。
//
// 实现策略参考 tdl 的 app/chat/ls.go：使用原始 MessagesGetDialogs API 手动分页，
// 而非 gotd 的 dialogs 迭代器——后者遇到已删除/不可访问的频道会直接 panic，
// tdl 为此专门做了容错处理（见其源码注释指向 issue #713）。
//
// 这里采用同样的手动分页策略，并对单个异常会话跳过而非整体失败。
func (c *Client) ListChats(ctx context.Context, q ChatQuery) ([]Chat, error) {
	api := c.API()
	if api == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	manager := c.Peers(ctx)
	if manager == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	// 收集全部对话后再做分页与过滤——Telegram 的 MessagesGetDialogs 不支持
	// 「跳到第 N 条」，offset 只能按消息游标翻页，没法直接定位到第 N 个会话。
	// 因此这里一次性拉取（受限于上限保护），再在内存里分页。
	const batchSize = 100
	const maxDialogs = 1000

	var (
		all        []Chat
		offsetID   int
		offsetDate int
		offsetPeer tg.InputPeerClass = &tg.InputPeerEmpty{}
	)

	for len(all) < maxDialogs {
		result, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
			OffsetDate: offsetDate,
			OffsetID:   offsetID,
			OffsetPeer: offsetPeer,
			Limit:      batchSize,
		})
		if err != nil {
			// 已经取到部分数据时，部分失败不应让整个列表打不开。
			if len(all) == 0 {
				return nil, apperr.Wrap(apperr.CodeNetwork, "获取会话列表失败", err)
			}
			break
		}

		var (
			dialogs  []tg.DialogClass
			messages []tg.MessageClass
			users    []tg.UserClass
			chats    []tg.ChatClass
		)

		switch d := result.(type) {
		case *tg.MessagesDialogs:
			dialogs, messages, users, chats = d.Dialogs, d.Messages, d.Users, d.Chats
		case *tg.MessagesDialogsSlice:
			dialogs, messages, users, chats = d.Dialogs, d.Messages, d.Users, d.Chats
		case *tg.MessagesDialogsNotModified:
			return paginateChats(all, q), nil
		default:
			return paginateChats(all, q), nil
		}

		if len(dialogs) == 0 {
			break
		}

		userMap := map[int64]*tg.User{}
		for _, u := range users {
			if user, ok := u.(*tg.User); ok {
				userMap[user.ID] = user
			}
		}
		chatMap := map[int64]*tg.Chat{}
		channelMap := map[int64]*tg.Channel{}
		forbiddenMap := map[int64]*tg.ChannelForbidden{}
		for _, ch := range chats {
			switch chat := ch.(type) {
			case *tg.Chat:
				chatMap[chat.ID] = chat
			case *tg.Channel:
				channelMap[chat.ID] = chat
			case *tg.ChannelForbidden:
				forbiddenMap[chat.ID] = chat
			}
		}

		entities := peer.NewEntities(userMap, chatMap, channelMap)

		messageMap := map[messageKey]tg.NotEmptyMessage{}
		for _, msg := range messages {
			switch m := msg.(type) {
			case *tg.Message:
				messageMap[newMessageKey(m.PeerID, m.ID)] = m
			case *tg.MessageService:
				messageMap[newMessageKey(m.PeerID, m.ID)] = m
			}
		}

		for _, d := range dialogs {
			dialog, ok := d.(*tg.Dialog)
			if !ok {
				continue
			}

			inputPeer, err := entities.ExtractPeer(dialog.Peer)
			if err != nil {
				// 已删除或不可访问的会话：跳过，不影响其余。
				continue
			}

			// 顺带更新 peer 缓存（access hash），下次无需重新拉取。
			if manager != nil {
				_ = applyPeers(ctx, manager, entities, inputPeerID(dialog.Peer))
			}

			lastMsg := messageMap[newMessageKey(dialog.Peer, dialog.TopMessage)]
			all = append(all, buildChat(dialog, inputPeer, entities, lastMsg))
		}

		if len(dialogs) < batchSize {
			break
		}

		// 更新翻页游标：取本批次最后一个带有 last message 的对话。
		advanced := false
		for i := len(dialogs) - 1; i >= 0; i-- {
			dlg, ok := dialogs[i].(*tg.Dialog)
			if !ok {
				continue
			}
			lastMsg, found := messageMap[newMessageKey(dlg.Peer, dlg.TopMessage)]
			if !found {
				continue
			}
			p, err := offsetPeerFor(entities, forbiddenMap, dlg.Peer)
			if err != nil {
				continue
			}
			offsetDate = lastMsg.GetDate()
			offsetID = dlg.TopMessage
			offsetPeer = p
			advanced = true
			break
		}
		if !advanced {
			break
		}
	}

	return paginateChats(all, q), nil
}

// paginateChats 对完整会话列表做排序、过滤与分页。
func paginateChats(all []Chat, q ChatQuery) []Chat {
	// 置顶优先，其次按最后消息时间倒序。
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Pinned != all[j].Pinned {
			return all[i].Pinned
		}
		if all[i].LastDate != all[j].LastDate {
			return all[i].LastDate > all[j].LastDate
		}
		return all[i].ID < all[j].ID
	})

	if q.Search != "" {
		filtered := make([]Chat, 0, len(all))
		needle := q.Search
		for _, ch := range all {
			if containsFold(ch.Title, needle) || containsFold(ch.Username, needle) {
				filtered = append(filtered, ch)
			}
		}
		all = filtered
	}

	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	offset := q.Offset
	if offset < 0 {
		offset = 0
	}
	if offset >= len(all) {
		return []Chat{}
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	return all[offset:end]
}

// containsFold 是不区分大小写的包含判断。
func containsFold(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	ls, lsub := lower(s), lower(sub)
	return indexOf(ls, lsub) >= 0
}

func lower(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

func indexOf(s, sub string) int {
	n, m := len(s), len(sub)
	if m == 0 {
		return 0
	}
	for i := 0; i+m <= n; i++ {
		if s[i:i+m] == sub {
			return i
		}
	}
	return -1
}

// buildChat 从 Telegram 原始结构构造会话视图对象。
func buildChat(dialog *tg.Dialog, inputPeer tg.InputPeerClass, entities peer.Entities, lastMsg tg.NotEmptyMessage) Chat {
	ch := Chat{
		LastMessageID: dialog.TopMessage,
		UnreadCount:   dialog.UnreadCount,
		Pinned:        dialog.Pinned,
	}
	if lastMsg != nil {
		ch.LastDate = lastMsg.GetDate()
	}

	switch p := inputPeer.(type) {
	case *tg.InputPeerUser:
		ch.ID = p.UserID
		if u, ok := entities.User(p.UserID); ok {
			ch.Title = visibleName(u.FirstName, u.LastName)
			ch.Username = u.Username
			ch.HasAvatar = hasUserAvatar(u)
			if u.Bot {
				ch.Type = ChatBot
			} else {
				ch.Type = ChatPrivate
			}
		} else {
			ch.Type = ChatPrivate
			ch.Title = "用户 " + strconv.FormatInt(p.UserID, 10)
		}
	case *tg.InputPeerChannel:
		ch.ID = p.ChannelID
		ch.Type = ChatChannel
		if c, ok := entities.Channel(p.ChannelID); ok {
			ch.Title = c.Title
			ch.Username = c.Username
			ch.HasAvatar = hasChatPhoto(c.Photo)
			if c.Megagroup || c.Gigagroup {
				ch.Type = ChatGroup
			}
		}
	case *tg.InputPeerChat:
		ch.ID = p.ChatID
		ch.Type = ChatGroup
		if c, ok := entities.Chat(p.ChatID); ok {
			ch.Title = c.Title
			ch.HasAvatar = hasChatPhoto(c.Photo)
		}
	}

	if ch.Title == "" {
		ch.Title = "会话 " + strconv.FormatInt(ch.ID, 10)
	}
	return ch
}

// hasUserAvatar 判断用户是否设置了头像。
func hasUserAvatar(u *tg.User) bool {
	photo, ok := u.Photo.(*tg.UserProfilePhoto)
	return ok && photo.PhotoID != 0
}

// hasChatPhoto 判断群组 / 频道是否设置了头像（ChatPhotoEmpty 视为没有）。
func hasChatPhoto(p tg.ChatPhotoClass) bool {
	photo, ok := p.(*tg.ChatPhoto)
	return ok && photo.PhotoID != 0
}

// visibleName 拼接用户的显示名。
func visibleName(first, last string) string {
	switch {
	case first == "" && last == "":
		return ""
	case first == "":
		return last
	case last == "":
		return first
	default:
		return first + " " + last
	}
}

// inputPeerID 提取 peer 的数值 ID。
func inputPeerID(p tg.PeerClass) int64 {
	switch t := p.(type) {
	case *tg.PeerUser:
		return t.UserID
	case *tg.PeerChat:
		return t.ChatID
	case *tg.PeerChannel:
		return t.ChannelID
	default:
		return 0
	}
}

// applyPeers 把实体写入 peer 缓存。
func applyPeers(ctx context.Context, manager *peers.Manager, entities peer.Entities, id int64) error {
	if manager == nil || id == 0 {
		return nil
	}

	var users []tg.UserClass
	if user, ok := entities.User(id); ok {
		users = append(users, user)
	}
	var chats []tg.ChatClass
	if chat, ok := entities.Chat(id); ok {
		chats = append(chats, chat)
	}
	if channel, ok := entities.Channel(id); ok {
		chats = append(chats, channel)
	}

	return manager.Apply(ctx, users, chats)
}

// messageKey 定位一条消息。
type messageKey struct {
	channelID int64
	id        int
}

func newMessageKey(peerClass tg.PeerClass, id int) messageKey {
	if p, ok := peerClass.(*tg.PeerChannel); ok {
		return messageKey{channelID: p.ChannelID, id: id}
	}
	return messageKey{id: id}
}

// offsetPeerFor 构造翻页游标 peer。
//
// 不可访问的频道仍带有 access hash（ChannelForbidden），足以构造 offset peer。
func offsetPeerFor(entities peer.Entities, forbidden map[int64]*tg.ChannelForbidden, p tg.PeerClass) (tg.InputPeerClass, error) {
	switch t := p.(type) {
	case *tg.PeerUser:
		user, ok := entities.User(t.UserID)
		if !ok {
			return nil, apperr.New(apperr.CodeNotFound, "peer 不存在")
		}
		return &tg.InputPeerUser{UserID: t.UserID, AccessHash: user.AccessHash}, nil
	case *tg.PeerChat:
		return &tg.InputPeerChat{ChatID: t.ChatID}, nil
	case *tg.PeerChannel:
		if channel, ok := entities.Channel(t.ChannelID); ok {
			return &tg.InputPeerChannel{ChannelID: t.ChannelID, AccessHash: channel.AccessHash}, nil
		}
		if f, ok := forbidden[t.ChannelID]; ok {
			return &tg.InputPeerChannel{ChannelID: t.ChannelID, AccessHash: f.AccessHash}, nil
		}
		return nil, apperr.New(apperr.CodeNotFound, "channel 不存在")
	default:
		return nil, apperr.New(apperr.CodeNotFound, "未知 peer 类型")
	}
}

// ChatIDsDigest 返回会话 ID 集合的摘要（升序、逗号连接，取 SHA-256 前 16 位）。
//
// 用途：证明「两次读到的会话是同一批」。未读数会跟着服务端实时变，几秒之内就能
// 差出几条，拿未读总数去判数据兼容是拿活物当基准；ID 集合才是稳的。
func ChatIDsDigest(list []Chat) string {
	ids := make([]int64, 0, len(list))
	for _, c := range list {
		ids = append(ids, c.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, ",")))
	return hex.EncodeToString(sum[:])[:16]
}
