package telegram

import (
	"context"
	"sort"

	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// ExpandGroups 把消息扩展成完整相册（对应 tdl 的 --group）。
//
// Telegram 的相册是一组连续的、共享 grouped_id 的消息。只下载相册里的
// 一条时，其余几张（视频/图片）不会自动带上；开启这个选项后
// 按 grouped_id 把同组消息一起返回。
//
// 实现方式：先按 ID 取到目标消息读出 grouped_id，再取它附近的
// 一段历史（相册的消息 ID 连续），过滤出同组消息。
// 这样不依赖额外的搜索接口，也不会把整个会话扫一遍。
func (c *Client) ExpandGroups(ctx context.Context, chatID int64, ids []int) ([]Message, error) {
	manager := c.Peers(ctx)
	if manager == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	inputPeer, err := resolvePeer(ctx, manager, chatID)
	if err != nil {
		return nil, err
	}

	seen := make(map[int]struct{}, len(ids))
	out := make([]Message, 0, len(ids))

	add := func(m *tg.Message) {
		if _, ok := seen[m.ID]; ok {
			return
		}
		view, ok := messageView(m)
		if !ok {
			return
		}
		seen[m.ID] = struct{}{}
		out = append(out, view)
	}

	for _, id := range ids {
		msg, err := c.rawMessage(ctx, inputPeer, id)
		if err != nil {
			// 单条失败不影响其他条目，交给上层的预览结果体现。
			continue
		}
		grouped, ok := msg.GetGroupedID()
		if !ok || grouped == 0 {
			add(msg)
			continue
		}

		window, err := c.albumWindow(ctx, inputPeer, id, msg.Date)
		if err != nil {
			add(msg)
			continue
		}
		matched := false
		for _, item := range window {
			m, ok := item.(*tg.Message)
			if !ok {
				continue
			}
			gid, ok := m.GetGroupedID()
			if !ok || gid != grouped {
				continue
			}
			add(m)
			matched = true
		}
		if !matched {
			add(msg)
		}
	}

	// 相册内按消息 ID 升序，下载顺序与相册顺序一致。
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// albumWindow 取目标消息附近的一段历史，用于找出同一相册的其它消息。
func (c *Client) albumWindow(ctx context.Context, peer tg.InputPeerClass,
	messageID int, date int) ([]tg.MessageClass, error) {
	api := c.API()
	if api == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	// 相册最多 10 条，而且文案通常挂在「第一条」（ID 最小）上，
	// 其余几张的 ID 更大。所以上界要往后放 10 条，才能把整组都包进来；
	// OffsetID 是排他上界，-1 那侧无需处理，向下多取 20 条足够覆盖同组。
	result, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
		Peer:     peer,
		OffsetID: messageID + 11,
		Limit:    30,
	})
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeNetwork, "读取相册消息失败", err)
	}
	return rawMessages(result), nil
}

// SortMessagesByID 按消息 ID 排序；desc=true 表示从新到旧（默认）。
func SortMessagesByID(msgs []Message, desc bool) {
	sort.SliceStable(msgs, func(i, j int) bool {
		if desc {
			return msgs[i].ID > msgs[j].ID
		}
		return msgs[i].ID < msgs[j].ID
	})
}