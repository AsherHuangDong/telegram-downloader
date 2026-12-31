package telegram

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"

	"github.com/iyear/tdl/core/tmedia"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// MediaKind 是消息中媒体的种类。
type MediaKind string

const (
	// MediaPhoto 图片。
	MediaPhoto MediaKind = "photo"
	// MediaDocument 文件（视频、音频、文档等）。
	MediaDocument MediaKind = "document"
)

// MessageMedia 是一条消息中的媒体信息。
type MessageMedia struct {
	// Kind 媒体种类。
	Kind MediaKind `json:"kind"`
	// Name 原始文件名（可直接用作下载文件名）。
	Name string `json:"name"`
	// Size 字节数。
	Size int64 `json:"size"`
	// Date 媒体上传时间戳。
	Date int64 `json:"date"`
	// Ext 扩展名（不含点，小写）。
	Ext string `json:"ext"`
	// Width 像素宽（取不到为 0）。
	Width int `json:"width"`
	// Height 像素高（取不到为 0）。
	Height int `json:"height"`
	// Duration 音视频时长（秒，图片与文件为 0）。
	Duration int `json:"duration"`
	// HasThumb 是否带服务器缩略图（用于列表里的预览图）。
	HasThumb bool `json:"hasThumb"`
}

// Message 是一条消息的视图对象。
type Message struct {
	// ID 消息 ID。
	ID int `json:"id"`
	// Date 消息时间戳。
	Date int `json:"date"`
	// Text 消息文本（可能为空）。
	Text string `json:"text"`
	// HasMedia 是否包含可下载媒体。
	HasMedia bool `json:"hasMedia"`
	// Media 媒体详情（HasMedia 为 true 时有值）。
	Media *MessageMedia `json:"media,omitempty"`
	// GroupedID 相册分组 ID（同一相册的多条消息共享）。
	GroupedID int `json:"groupedId"`
	// Outgoing 是否是自己发出的消息。
	Outgoing bool `json:"outgoing"`
	// Links 正文里的可点击链接（会按文字位置切好，前端直接渲染）。
	Links []TextLink `json:"links,omitempty"`
}

// MessageQuery 是消息历史查询参数。
type MessageQuery struct {
	// ChatID 目标会话 ID。
	ChatID int64 `json:"chatId"`
	// OffsetID 从哪条消息开始取（0 表示最新一批）。
	OffsetID int `json:"offsetId"`
	// Limit 返回条数上限，<=0 时使用默认值 50。
	Limit int `json:"limit"`
	// OnlyMedia 只返回带媒体的消息（旧调用方式，等价于 Kind=media）。
	OnlyMedia bool `json:"onlyMedia"`
	// Kind 列表范围：all / media / photo / document。
	Kind string `json:"kind"`
	// AnchorID 定位消息 ID：非 0 时以这条消息为起点向前翻页（搜索结果跳转用）。
	AnchorID int `json:"anchorId"`
}

// MessagePage 是一页消息。
type MessagePage struct {
	// Messages 消息列表（按时间倒序，最新在前）。
	Messages []Message `json:"messages"`
	// HasMore 是否还有更早的消息。
	HasMore bool `json:"hasMore"`
	// OldestID 本页最旧一条消息的 ID，用于下一次翻页。
	OldestID int `json:"oldestId"`
}

// ListMessages 分页返回某个会话的历史消息。
//
// 内部使用 tg.MessagesGetHistory 原始 API，按 offsetID 向前翻页。
// 返回结果按时间倒序（最新在前），符合聊天软件的直觉。
func (c *Client) ListMessages(ctx context.Context, q MessageQuery) (MessagePage, error) {
	api := c.API()
	if api == nil {
		return MessagePage{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	manager := c.Peers(ctx)
	if manager == nil {
		return MessagePage{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	inputPeer, err := resolvePeer(ctx, manager, q.ChatID)
	if err != nil {
		return MessagePage{}, err
	}

	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}

	// 向前翻页：offsetID 为 0 时取最新，之后带上上一页最旧消息的 ID。
	// anchorID 不为 0 时改成「从这条消息开始」，让跳转到的消息排在最上面。
	offsetID := q.OffsetID
	if q.AnchorID > 0 {
		// 定位到某条消息时，相册里其它成员的 ID 往往比这条更大（更新），
		// 只往前取会把同组消息全部漏掉，表现就是「搜到的相册只显示一张」。
		// 往新的方向多留 10 条（相册上限就是 10 张），保证整组都在这一页里。
		offsetID = q.AnchorID + 11
	} else if offsetID != 0 {
		offsetID--
	}

	page := MessagePage{Messages: make([]Message, 0, limit)}
	seen := make(map[int]struct{}, limit)
	kind := normalizeKind(q.Kind, q.OnlyMedia)

	// 勾了「全部媒体 / 视频文件 / 图片」时，一页 50 条里可能只有几条带媒体。
	// 只取一页会让用户以为「消息只有这么点」，所以按需继续向前翻，凑够 limit 条。
	for round := 0; round < maxSearchRounds && len(page.Messages) < limit; round++ {
		result, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
			Peer:       inputPeer,
			OffsetID:   offsetID,
			Limit:      limit,
			OffsetDate: 0,
			AddOffset:  0,
			MaxID:      0,
			MinID:      0,
			Hash:       0,
		})
		if err != nil {
			return MessagePage{}, apperr.Wrap(apperr.CodeNetwork, "获取消息历史失败", err)
		}

		var raw []tg.MessageClass
		switch r := result.(type) {
		case *tg.MessagesMessages:
			raw = r.Messages
		case *tg.MessagesMessagesSlice:
			raw = r.Messages
		case *tg.MessagesChannelMessages:
			raw = r.Messages
		default:
			return MessagePage{}, apperr.New(apperr.CodeNetwork, "服务器返回了未知的消息类型")
		}

		lastID := 0
		stop := false
		nextIdx := len(raw)
		for i, msg := range raw {
			m, ok := msg.(*tg.Message)
			if !ok {
				continue
			}
			lastID = m.ID
			// 顺手缓存原始消息：后面要缩略图 / 清晰度时就不用再走一次 RPC。
			c.cacheMessage(q.ChatID, m)

			view, ok := messageView(m)
			if !ok {
				continue
			}
			if !searchMatches(kind, view) {
				continue
			}
			if _, dup := seen[m.ID]; dup {
				continue
			}
			seen[m.ID] = struct{}{}
			page.Messages = append(page.Messages, view)
			if len(page.Messages) >= limit {
				stop = true
				nextIdx = i + 1
				break
			}
		}

		// 相册不能在一页中间被切开。
		//
		// 切开后同一条消息的媒体会分成两块显示，文案只跟着其中一块，
		// 看起来就是「消息乱了、文字和媒体分开了」。这里把同一 groupedId
		// 还没取到的成员一起带进本页，页面最多超出相册成员数（≤10）几条。
		if stop && len(page.Messages) > 0 && nextIdx < len(raw) {
			if gid := page.Messages[len(page.Messages)-1].GroupedID; gid != 0 {
				for _, msg := range raw[nextIdx:] {
					m, ok := msg.(*tg.Message)
					if !ok {
						continue
					}
					view, ok := messageView(m)
					if !ok || view.GroupedID != gid {
						// 相册成员在历史里是连续的，遇到不同组就是追完了。
						break
					}
					if _, dup := seen[m.ID]; dup {
						continue
					}
					seen[m.ID] = struct{}{}
					page.Messages = append(page.Messages, view)
					lastID = m.ID
				}
			}
		}

		if lastID == 0 {
			break
		}
		page.OldestID = lastID
		page.HasMore = len(raw) >= limit
		if stop || !page.HasMore {
			break
		}
		offsetID = lastID
	}

	return page, nil
}

// messageView 把原始消息转换成视图对象。
func messageView(m *tg.Message) (Message, bool) {
	view := Message{
		ID:       m.ID,
		Date:     m.Date,
		Text:     m.Message,
		Outgoing: m.Out,
	}
	if grouped, ok := m.GetGroupedID(); ok {
		view.GroupedID = int(grouped)
	}
	if entities, ok := m.GetEntities(); ok {
		view.Links = textLinks(m.Message, entities)
	}

	if rawMedia, ok := m.GetMedia(); ok {
		if media, ok := tmedia.ExtractMedia(rawMedia); ok {
			width, height, duration := mediaDims(rawMedia)
			// 照片与「无名文档」在 tdl 里是用 ID 顶替文件名的，界面和下载目录
			// 都不该出现 5123099938165731331.jpg 这种串；没有真名时先看消息文案，
			// 连文案都没有才用 类型_消息ID。
			name := prettyName(media.Name, rawMedia, m.Message, m.ID, mimeOf(rawMedia))
			view.HasMedia = true
			view.Media = &MessageMedia{
				Kind:     mediaKindOf(rawMedia),
				Name:     name,
				Size:     media.Size,
				Date:     media.Date,
				Ext:      strings.TrimPrefix(strings.ToLower(path.Ext(media.Name)), "."),
				Width:    width,
				Height:   height,
				Duration: duration,
				HasThumb: hasThumb(rawMedia),
			}
		}
	}
	return view, true
}

// mediaKindOf 判断消息里的媒体是图片还是文档。
func mediaKindOf(m tg.MessageMediaClass) MediaKind {
	if _, ok := m.(*tg.MessageMediaPhoto); ok {
		return MediaPhoto
	}
	return MediaDocument
}

// resolvePeer 把数值 chat ID 解析为 InputPeer。
//
// 优先用 peers.Manager 的缓存（启动后从 bbolt 读回），
// 缓存未命中时走 ResolveUserID / ResolveChatID / ResolveChannelID，
// 这三个方法在缓存未命中时会主动向服务端拉取实体。
func resolvePeer(ctx context.Context, manager *peers.Manager, chatID int64) (tg.InputPeerClass, error) {
	if chatID == 0 {
		return nil, apperr.New(apperr.CodeInvalidArgument, "会话 ID 不能为空")
	}

	api := manager.API()

	// 用户 ID 和频道/群组 ID 有重叠，需要都试。
	if p, err := manager.ResolveUserID(ctx, chatID); err == nil {
		return p.InputPeer(), nil
	}
	if p, err := manager.ResolveChatID(ctx, chatID); err == nil {
		return p.InputPeer(), nil
	}
	if p, err := resolveChannelByID(ctx, manager, chatID); err == nil {
		return p.InputPeer(), nil
	}

	// 兜底：直接按 ID 查询实体（peer 缓存为空时的最后手段）。
	user, err := api.UsersGetUsers(ctx, []tg.InputUserClass{
		&tg.InputUser{UserID: chatID, AccessHash: 0},
	})
	if err == nil && len(user) > 0 {
		if u, ok := user[0].(*tg.User); ok && u.AccessHash != 0 {
			return &tg.InputPeerUser{UserID: u.ID, AccessHash: u.AccessHash}, nil
		}
	}

	channels, err := api.ChannelsGetChannels(ctx, []tg.InputChannelClass{
		&tg.InputChannel{ChannelID: ChannelRawID(chatID), AccessHash: 0},
	})
	if err == nil {
		if ch, ok := channels.(*tg.MessagesChats); ok {
			for _, item := range ch.Chats {
				switch c := item.(type) {
				case *tg.Channel:
					if c.AccessHash != 0 {
						return &tg.InputPeerChannel{ChannelID: c.ID, AccessHash: c.AccessHash}, nil
					}
				case *tg.Chat:
					return &tg.InputPeerChat{ChatID: c.ID}, nil
				}
			}
		}
	}

	return nil, apperr.New(apperr.CodeNotFound,
		fmt.Sprintf("无法定位会话 %d，可能尚未加载其访问权限", chatID))
}

// FormatMessageTime 把消息时间戳格式化为本地时间字符串。
func FormatMessageTime(ts int64) string {
	if ts == 0 {
		return ""
	}
	return time.Unix(ts, 0).Local().Format("2006-01-02 15:04")
}
