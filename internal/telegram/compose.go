package telegram

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"strconv"
	"strings"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// SendTextRequest 是发一条纯文本消息的参数。
type SendTextRequest struct {
	// ChatID 目标会话 ID。
	ChatID int64 `json:"chatId"`
	// Text 消息正文（支持 Telegram 的 Markdown 子集，由服务端解析）。
	Text string `json:"text"`
	// ReplyTo 回复哪条消息；0 表示普通消息。
	ReplyTo int `json:"replyTo"`
	// Topic 话题 / 论坛分区的顶层消息 ID；0 表示主区。
	Topic int `json:"topic"`
}

// SendTextResult 是发送结果。
type SendTextResult struct {
	// ChatID 目标会话 ID。
	ChatID int64 `json:"chatId"`
	// MessageID 新消息 ID。
	MessageID int `json:"messageId"`
	// Date 服务端时间戳。
	Date int `json:"date"`
}

// DeleteRequest 是删除消息的参数。
type DeleteRequest struct {
	// ChatID 目标会话 ID。
	ChatID int64 `json:"chatId"`
	// MessageIDs 要删除的消息 ID 列表。
	MessageIDs []int `json:"messageIds"`
	// Revoke 是否同时删除对方 / 其他成员那边的副本（默认 true）。
	Revoke *bool `json:"revoke"`
}

// SendText 在指定会话里发一条文本消息。
func (c *Client) SendText(ctx context.Context, req SendTextRequest) (SendTextResult, error) {
	api := c.API()
	if api == nil {
		return SendTextResult{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	manager := c.Peers(ctx)
	if manager == nil {
		return SendTextResult{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	text := strings.TrimSpace(req.Text)
	if text == "" {
		return SendTextResult{}, apperr.New(apperr.CodeInvalidArgument, "消息内容不能为空")
	}

	inputPeer, err := resolvePeer(ctx, manager, req.ChatID)
	if err != nil {
		return SendTextResult{}, err
	}

	randID := randomIntID()

	sendReq := &tg.MessagesSendMessageRequest{
		Peer:     inputPeer,
		Message:  text,
		RandomID: randID,
	}
	if req.ReplyTo != 0 {
		sendReq.SetReplyTo(&tg.InputReplyToMessage{ReplyToMsgID: req.ReplyTo})
	} else if req.Topic != 0 {
		sendReq.SetReplyTo(&tg.InputReplyToMessage{ReplyToMsgID: req.Topic})
	}

	updates, err := api.MessagesSendMessage(ctx, sendReq)
	if err != nil {
		return SendTextResult{}, apperr.Wrap(apperr.CodeNetwork, "发送消息失败", err)
	}

	result := SendTextResult{ChatID: req.ChatID}
	if id, date, ok := locateSentMessage(updates, text); ok {
		result.MessageID = id
		result.Date = date
	}
	return result, nil
}

// DeleteMessages 删除会话里的若干条消息。
func (c *Client) DeleteMessages(ctx context.Context, req DeleteRequest) (int, error) {
	api := c.API()
	if api == nil {
		return 0, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	manager := c.Peers(ctx)
	if manager == nil {
		return 0, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	ids := make([]int, 0, len(req.MessageIDs))
	for _, id := range req.MessageIDs {
		if id > 0 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return 0, apperr.New(apperr.CodeInvalidArgument, "没有指定要删除的消息")
	}

	revoke := true
	if req.Revoke != nil {
		revoke = *req.Revoke
	}

	inputPeer, err := resolvePeer(ctx, manager, req.ChatID)
	if err != nil {
		return 0, err
	}

	// 频道 / 超级群用 channels.deleteMessages，普通群和私聊用 messages.deleteMessages。
	// 两边的参数结构不同，混用会被服务端直接拒掉。
	peer, perr := manager.FromInputPeer(ctx, inputPeer)
	if perr == nil {
		if channel, ok := peer.(peers.Channel); ok {
			if _, derr := api.ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{
				Channel: channel.InputChannel(),
				ID:      ids,
			}); derr != nil {
				return 0, apperr.Wrap(apperr.CodeNetwork, "删除消息失败", derr)
			}
			return len(ids), nil
		}
	}

	if _, derr := api.MessagesDeleteMessages(ctx, &tg.MessagesDeleteMessagesRequest{
		Revoke: revoke,
		ID:     ids,
	}); derr != nil {
		return 0, apperr.Wrap(apperr.CodeNetwork, "删除消息失败", derr)
	}
	return len(ids), nil
}

// randomIntID 生成 64 位正随机数（Telegram 的 random_id 要求）。
func randomIntID() int64 {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return 1
	}
	return int64(binary.BigEndian.Uint64(buf[:]) & 0x7FFFFFFFFFFFFFFF)
}

// locateSentMessage 从 updates 里找出刚发出的那条消息（匹配纯文本）。
func locateSentMessage(updates tg.UpdatesClass, text string) (int, int, bool) {
	switch u := updates.(type) {
	case *tg.Updates:
		for _, item := range u.Updates {
			if msg, ok := item.(*tg.UpdateNewMessage); ok {
				if m, ok := msg.Message.(*tg.Message); ok {
					return m.ID, m.Date, true
				}
			}
		}
	case *tg.UpdateShortSentMessage:
		return u.ID, u.Date, true
	}
	return 0, 0, false
}

// SendTextRef 是给日志用的可读定位。
func SendTextRef(chatID int64, messageID int) string {
	return strconv.FormatInt(chatID, 10) + ":" + strconv.Itoa(messageID)
}