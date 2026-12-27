package telegram

import (
	"context"
	"strings"

	"github.com/gotd/td/tg"

	"github.com/iyear/tdl/core/tmedia"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// IndexEntry 是给本地索引准备的一条媒体消息元数据。
//
// 与 Message 的区别：这里只服务「库」——不取缩略图、不解析清晰度，
// 一次历史调用就能记住整页消息的定位信息，同步几万条也不会额外发请求。
type IndexEntry struct {
	// MessageID 消息 ID。
	MessageID int
	// Date 消息时间戳（秒）。
	Date int64
	// Kind 媒体种类：photo / video / audio / file。
	Kind string
	// DocumentID Telegram 文档 ID（照片为 Photo ID），转发后不变，用于文件级去重。
	DocumentID int64
	// Size 字节数。
	Size int64
	// Mime MIME 类型。
	Mime string
	// Name 展示 / 落盘文件名（与下载时同名）。
	Name string
	// Caption 消息文案。
	Caption string
	// GroupedID 相册分组 ID，0 表示不是相册。
	GroupedID int64
	// Duration 音视频时长（秒）。
	Duration int
	// Width / Height 像素尺寸。
	Width  int
	Height int
	// ForwardChatID / ForwardName / ForwardMsgID 转发来源。
	ForwardChatID int64
	ForwardName   string
	ForwardMsgID  int
}

// ScanHistory 从 offsetID 往前扫一页消息历史，只返回带媒体的条目。
//
// offsetID 为 0 表示从最新一条开始；否则从 ID 小于 offsetID 的消息开始（与
// messages.getHistory 的排他上界一致）。返回本页最后一条消息 ID（含非媒体消息）
// 作为下一页游标，以及是否可能还有更早的消息。
//
// 只扫一页、只做一次 RPC：增量同步的循环与限速在服务层，客户端这里保持无状态。
func (c *Client) ScanHistory(ctx context.Context, chatID int64, offsetID, limit int) ([]IndexEntry, int, bool, error) {
	api := c.API()
	if api == nil {
		return nil, 0, false, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	manager := c.Peers(ctx)
	if manager == nil {
		return nil, 0, false, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	inputPeer, err := resolvePeer(ctx, manager, chatID)
	if err != nil {
		return nil, 0, false, err
	}

	if limit <= 0 {
		limit = 100
	}
	if limit > 100 {
		limit = 100
	}

	result, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
		Peer:     inputPeer,
		OffsetID: offsetID,
		Limit:    limit,
	})
	if err != nil {
		return nil, 0, false, apperr.Wrap(apperr.CodeNetwork, "读取消息历史失败", err)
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
		return nil, 0, false, apperr.New(apperr.CodeNetwork, "服务器返回了未知的消息类型")
	}

	entries := make([]IndexEntry, 0, len(raw))
	lastID := 0
	for _, item := range raw {
		m, ok := item.(*tg.Message)
		if !ok {
			continue
		}
		lastID = m.ID
		// 顺手缓存：界面点开缩略图 / 预览时就不用再走一次 RPC。
		c.cacheMessage(chatID, m)
		if entry, ok := indexEntryOf(m); ok {
			entries = append(entries, entry)
		}
	}

	return entries, lastID, len(raw) >= limit, nil
}

// ChatMeta 返回会话的显示名与类型，索引同步用它写 chat_index。
//
// 走 peers.Manager 的缓存与解析，不额外发请求（缓存未命中时才由 gotd 拉实体）。
func (c *Client) ChatMeta(ctx context.Context, chatID int64) (string, string, error) {
	manager := c.Peers(ctx)
	if manager == nil {
		return "", "", apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	inputPeer, err := resolvePeer(ctx, manager, chatID)
	if err != nil {
		return "", "", err
	}
	title := ""
	if p, perr := manager.FromInputPeer(ctx, inputPeer); perr == nil {
		title = p.VisibleName()
	}
	switch p := inputPeer.(type) {
	case *tg.InputPeerUser:
		if u, uerr := manager.ResolveUserID(ctx, p.UserID); uerr == nil {
			if user := u.Raw(); user != nil && user.Bot {
				return title, string(ChatBot), nil
			}
		}
		return title, string(ChatPrivate), nil
	case *tg.InputPeerChat:
		return title, string(ChatGroup), nil
	case *tg.InputPeerChannel:
		if ch, cerr := manager.ResolveChannelID(ctx, p.ChannelID); cerr == nil {
			if c := ch.Raw(); c != nil && (c.Megagroup || c.Gigagroup) {
				return title, string(ChatGroup), nil
			}
		}
		return title, string(ChatChannel), nil
	default:
		return title, "", nil
	}
}

// indexEntryOf 把一条原始消息收敛成索引条目；没有媒体时返回 false。
func indexEntryOf(m *tg.Message) (IndexEntry, bool) {
	rawMedia, ok := m.GetMedia()
	if !ok {
		return IndexEntry{}, false
	}
	media, ok := tmedia.ExtractMedia(rawMedia)
	if !ok {
		return IndexEntry{}, false
	}

	entry := IndexEntry{
		MessageID: m.ID,
		Date:      int64(m.Date),
		Size:      media.Size,
		Mime:      mimeOf(rawMedia),
		Caption:   m.Message,
	}
	entry.Name = prettyName(media.Name, rawMedia, m.Message, m.ID, entry.Mime)
	if gid, gok := m.GetGroupedID(); gok {
		entry.GroupedID = int64(gid)
	}

	switch mm := rawMedia.(type) {
	case *tg.MessageMediaPhoto:
		entry.Kind = "photo"
		if photo, pok := mm.Photo.(*tg.Photo); pok {
			entry.DocumentID = photo.ID
		}
	case *tg.MessageMediaDocument:
		doc, dok := mm.Document.(*tg.Document)
		if !dok {
			return IndexEntry{}, false
		}
		entry.DocumentID = doc.ID
		entry.Kind = "file"
		for _, attr := range doc.Attributes {
			switch attr.(type) {
			case *tg.DocumentAttributeVideo:
				entry.Kind = "video"
			case *tg.DocumentAttributeAnimated:
				entry.Kind = "video"
			case *tg.DocumentAttributeAudio:
				entry.Kind = "audio"
			}
			if entry.Kind != "file" {
				break
			}
		}
	default:
		return IndexEntry{}, false
	}

	// 尺寸与时长和消息列表共用同一套解析，避免两处口径不一致。
	entry.Width, entry.Height, entry.Duration = mediaDims(rawMedia)

	if fwd, fok := m.GetFwdFrom(); fok {
		if fromName, ok := fwd.GetFromName(); ok {
			entry.ForwardName = strings.TrimSpace(fromName)
		}
		if from, ok := fwd.GetFromID(); ok {
			entry.ForwardChatID = inputPeerID(from)
		}
		if post, ok := fwd.GetChannelPost(); ok {
			entry.ForwardMsgID = post
		}
	}

	return entry, true
}
