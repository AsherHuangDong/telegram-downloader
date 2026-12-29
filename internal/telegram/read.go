package telegram

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gotd/td/telegram/message/peer"
	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// ReadResult 是「全部已读」的结果。
type ReadResult struct {
	// Scanned 扫过的会话数。
	Scanned int `json:"scanned"`
	// Marked 成功标为已读的会话数。
	Marked int `json:"marked"`
	// Failed 标记失败的会话数。
	Failed int `json:"failed"`
	// Errors 前几条失败原因（人话，最多 3 条）。
	Errors []string `json:"errors"`
}

// MarkAllRead 把所有有未读的会话标记为已读。
//
// Telegram 没有「一键全部已读」的 RPC，官方客户端也是一个会话一个会话发
// messages.readHistory / channels.readHistory，所以这里同样按会话循环，
// 但加了两条保护：
//   - 每 20 个会话让出 250ms，避免一口气把请求打满被限流；
//   - 中途遇到 FLOOD_WAIT 立刻停手，把已经标掉的条数如实返回。
//
// 单个会话失败只计入 Failed，不影响其余会话。
func (c *Client) MarkAllRead(ctx context.Context, maxDialogs int) (ReadResult, error) {
	res := ReadResult{Errors: []string{}}
	api := c.API()
	if api == nil {
		return res, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	manager := c.Peers(ctx)
	if manager == nil {
		return res, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	if maxDialogs <= 0 {
		maxDialogs = 1000
	}

	const batchSize = 100
	var (
		offsetID   int
		offsetDate int
		offsetPeer tg.InputPeerClass = &tg.InputPeerEmpty{}
		done       int               // 已处理（尝试标记）的会话数
	)

	for res.Scanned < maxDialogs {
		result, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
			OffsetDate: offsetDate,
			OffsetID:   offsetID,
			OffsetPeer: offsetPeer,
			Limit:      batchSize,
		})
		if err != nil {
			if res.Scanned == 0 {
				return res, apperr.Wrap(apperr.CodeNetwork, "获取会话列表失败", err)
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
			return res, nil
		default:
			return res, nil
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
		for _, ch := range chats {
			switch chat := ch.(type) {
			case *tg.Chat:
				chatMap[chat.ID] = chat
			case *tg.Channel:
				channelMap[chat.ID] = chat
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
			res.Scanned++
			if dialog.UnreadCount <= 0 {
				continue
			}
			inputPeer, perr := entities.ExtractPeer(dialog.Peer)
			if perr != nil {
				continue
			}
			_ = applyPeers(ctx, manager, entities, inputPeerID(dialog.Peer))

			if err := c.readPeerHistory(ctx, inputPeer); err != nil {
				res.Failed++
				if len(res.Errors) < 3 {
					res.Errors = append(res.Errors, readErrorText(inputPeerID(dialog.Peer), err))
				}
				if isFloodWait(err) {
					// 被限流了，先停，把已经标掉的条数如实返回
					return res, nil
				}
			} else {
				res.Marked++
			}

			done++
			if done%20 == 0 {
				select {
				case <-ctx.Done():
					return res, ctx.Err()
				case <-time.After(250 * time.Millisecond):
				}
			}
			if res.Scanned >= maxDialogs {
				break
			}
		}

		if len(dialogs) < batchSize {
			break
		}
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
			p, err := offsetPeerFor(entities, nil, dlg.Peer)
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
	return res, nil
}

// MarkRead 把单个会话读到最新（进入会话就算已读，未读徽标随即清掉）。
//
// 官方客户端也是「点开会话 → readHistory」，服务端会把 unread 归零；
// 这里失败不抛给界面，返回值只用于日志/提示。
func (c *Client) MarkRead(ctx context.Context, chatID int64) error {
	if c.API() == nil {
		return apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	manager := c.Peers(ctx)
	if manager == nil {
		return apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	peer, err := resolvePeer(ctx, manager, chatID)
	if err != nil {
		return err
	}
	return c.readPeerHistory(ctx, peer)
}

// readPeerHistory 把一个会话读到最新：频道走 channels.readHistory，其它走 messages.readHistory。
func (c *Client) readPeerHistory(ctx context.Context, peer tg.InputPeerClass) error {
	api := c.API()
	if channelPeer, ok := peer.(*tg.InputPeerChannel); ok {
		_, err := api.ChannelsReadHistory(ctx, &tg.ChannelsReadHistoryRequest{
			Channel: &tg.InputChannel{ChannelID: channelPeer.ChannelID, AccessHash: channelPeer.AccessHash},
			MaxID:   0,
		})
		return err
	}
	_, err := api.MessagesReadHistory(ctx, &tg.MessagesReadHistoryRequest{Peer: peer, MaxID: 0})
	return err
}

// isFloodWait 判断是不是被限流了。
func isFloodWait(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToUpper(err.Error()), "FLOOD")
}

// readErrorText 把单个会话的失败原因翻成一句人话（带会话 ID，方便定位）。
func readErrorText(chatID int64, err error) string {
	msg := err.Error()
	if isFloodWait(err) {
		return fmt.Sprintf("会话 %d：被 Telegram 限流，稍后再试", chatID)
	}
	if len(msg) > 80 {
		msg = msg[:80] + "…"
	}
	return fmt.Sprintf("会话 %d：%s", chatID, msg)
}
