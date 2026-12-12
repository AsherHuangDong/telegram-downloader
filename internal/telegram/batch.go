package telegram

import (
	"context"
	"fmt"
	"sort"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// 批量枚举时的翻页参数。
const (
	// batchPageSize 每页拉取的消息条数（服务端上限 100）。
	batchPageSize = 100
	// batchMaxPages 单种过滤器的翻页上限，防止异常账号无限翻页。
	batchMaxPages = 500
	// batchMaxItems 一次批量入队的最多文件数，超出部分不再收集。
	batchMaxItems = 5000
)

// ListAllMedia 收集会话里所有可下载的媒体消息。
//
// 走 messages.search + 媒体过滤器，而不是翻整段历史：
// 一个几万条消息的群，全量翻页要几百次往返，只翻媒体通常几十次就够。
// kind 为空表示「全部媒体」，此时文档与图片/视频各搜一遍再按消息 ID 去重。
// limit > 0 时最多返回 limit 条。
func (c *Client) ListAllMedia(ctx context.Context, chatID int64, kind MediaKind, limit int) ([]Message, error) {
	if limit <= 0 || limit > batchMaxItems {
		limit = batchMaxItems
	}

	manager := c.Peers(ctx)
	if manager == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	inputPeer, err := resolvePeer(ctx, manager, chatID)
	if err != nil {
		return nil, err
	}

	filters := make([]tg.MessagesFilterClass, 0, 2)
	switch kind {
	case MediaPhoto:
		filters = append(filters, &tg.InputMessagesFilterPhotos{})
	case MediaDocument:
		filters = append(filters, &tg.InputMessagesFilterDocument{})
	default:
		// 「全部媒体」= 图片/视频 + 其它文档，两遍搜索后去重。
		filters = append(filters,
			&tg.InputMessagesFilterPhotoVideo{},
			&tg.InputMessagesFilterDocument{},
		)
	}

	seen := make(map[int]struct{}, 256)
	out := make([]Message, 0, 256)

	for _, filter := range filters {
		collected, err := c.searchMedia(ctx, inputPeer, filter, limit-len(out))
		if err != nil {
			if len(out) > 0 {
				break
			}
			return nil, err
		}
		for _, msg := range collected {
			if _, ok := seen[msg.ID]; ok {
				continue
			}
			seen[msg.ID] = struct{}{}
			out = append(out, msg)
			if len(out) >= limit {
				break
			}
		}
		if len(out) >= limit {
			break
		}
	}

	if len(out) == 0 {
		return out, apperr.New(apperr.CodeNotFound, "该会话没有找到可下载的媒体消息")
	}

	// 按消息 ID 倒序，任务列表里看到的顺序与聊天里一致。
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// searchMedia 用媒体过滤器翻页搜索，返回命中的媒体消息。
func (c *Client) searchMedia(ctx context.Context, peer tg.InputPeerClass,
	filter tg.MessagesFilterClass, limit int) ([]Message, error) {
	if c.API() == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	out := make([]Message, 0, 64)
	offset := 0

	for page := 0; page < batchMaxPages && len(out) < limit; page++ {
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		default:
		}

		req := &tg.MessagesSearchRequest{
			Peer:     peer,
			Filter:   filter,
			OffsetID: offset,
			Limit:    batchPageSize,
		}
		result, err := c.searchWithRetry(ctx, req)
		if err != nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, apperr.Wrap(apperr.CodeNetwork, "搜索会话媒体失败", err)
		}

		raw := rawMessages(result)
		if len(raw) == 0 {
			break
		}

		oldest := 0
		for _, item := range raw {
			m, ok := item.(*tg.Message)
			if !ok {
				continue
			}
			if oldest == 0 || m.ID < oldest {
				oldest = m.ID
			}
			view, ok := messageView(m)
			if !ok || !view.HasMedia {
				continue
			}
			out = append(out, view)
			if len(out) >= limit {
				break
			}
		}

		if len(raw) < batchPageSize || oldest == 0 || oldest == offset {
			break
		}
		offset = oldest
	}

	return out, nil
}

// searchWithRetry 在遇到 FLOOD_WAIT 时等待后重试，最多三次。
//
// 批量搜索会连续打几十次请求，群里历史多时很容易触发限流。
func (c *Client) searchWithRetry(ctx context.Context,
	req *tg.MessagesSearchRequest) (tg.MessagesMessagesClass, error) {
	api := c.API()
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		result, err := api.MessagesSearch(ctx, req)
		if err == nil {
			return result, nil
		}
		lastErr = err
		// FloodWait 命中时会按服务端要求 sleep，返回 (true, 原错误)。
		flood, floodErr := tgerr.FloodWait(ctx, err)
		if !flood {
			if floodErr != nil {
				return nil, floodErr
			}
			return nil, err
		}
	}
	return nil, fmt.Errorf("重试多次仍被限流：%w", lastErr)
}

// rawMessages 从 messages 结果里取出原始消息列表。
func rawMessages(result tg.MessagesMessagesClass) []tg.MessageClass {
	switch r := result.(type) {
	case *tg.MessagesMessages:
		return r.Messages
	case *tg.MessagesMessagesSlice:
		return r.Messages
	case *tg.MessagesChannelMessages:
		return r.Messages
	default:
		return nil
	}
}
