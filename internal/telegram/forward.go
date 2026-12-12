package telegram

import (
	"context"
	"fmt"
	"math/rand"
	"strings"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// 转发模式，对应 tdl forward --mode 的取值。
const (
	// ForwardModeForward 直接转发（保留「转发自」标记）。
	ForwardModeForward = "forward"
	// ForwardModeCopy 以新消息的形式发送（不显示转发来源）。
	ForwardModeCopy = "copy"
)

// MsgRef 定位一条消息。
type MsgRef struct {
	// ChatID 会话 ID。
	ChatID int64 `json:"chatId"`
	// MessageID 消息 ID。
	MessageID int `json:"messageId"`
}

// ForwardRequest 是转发请求，字段对齐 tdl forward 的参数。
type ForwardRequest struct {
	// From 待转发的消息。
	From []MsgRef `json:"from"`
	// ToRef 目标会话：会话 ID 或 @用户名。
	ToRef string `json:"toRef"`
	// Mode 转发模式：forward / copy。
	Mode string `json:"mode"`
	// Silent 静默发送（不触发对方通知）。
	Silent bool `json:"silent"`
	// DryRun 只输出计划不真正发送。
	DryRun bool `json:"dryRun"`
	// Topic 目标话题 ID（仅 forward 模式支持）。
	Topic int `json:"topic"`
}

// ForwardResult 是转发结果。
type ForwardResult struct {
	// Sent 成功发送的消息数。
	Sent int `json:"sent"`
	// Failed 失败的消息数。
	Failed int `json:"failed"`
	// Plan 计划/实际执行的动作描述，逐条给人看。
	Plan []string `json:"plan"`
	// Errors 失败原因。
	Errors []string `json:"errors"`
}

// ForwardMessages 把一批消息转发或复制到目标会话。
func (c *Client) ForwardMessages(ctx context.Context, req ForwardRequest) (ForwardResult, error) {
	api := c.API()
	if api == nil {
		return ForwardResult{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	if len(req.From) == 0 {
		return ForwardResult{}, apperr.New(apperr.CodeInvalidArgument, "请先选择要转发的消息")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = ForwardModeForward
	}
	if mode != ForwardModeForward && mode != ForwardModeCopy {
		return ForwardResult{}, apperr.New(apperr.CodeInvalidArgument, "不支持的转发模式："+req.Mode)
	}
	if mode == ForwardModeCopy && req.Topic != 0 {
		return ForwardResult{}, apperr.New(apperr.CodeInvalidArgument,
			"copy 模式暂不支持话题 ID，请改用 forward 模式")
	}

	manager := c.Peers(ctx)
	if manager == nil {
		return ForwardResult{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	// 目标会话留空表示收藏夹，与 tdl forward/upload 的默认行为一致。
	var toPeer peers.Peer
	var err error
	if strings.TrimSpace(req.ToRef) == "" {
		self, selfErr := manager.Self(ctx)
		if selfErr != nil {
			return ForwardResult{}, apperr.Wrap(apperr.CodeNotFound, "无法定位收藏夹", selfErr)
		}
		toPeer = self
	} else {
		toPeer, err = manager.Resolve(ctx, req.ToRef)
		if err != nil {
			return ForwardResult{}, apperr.Wrap(apperr.CodeNotFound, "无法解析目标会话："+req.ToRef, err)
		}
	}
	toInput := toPeer.InputPeer()

	result := ForwardResult{Plan: make([]string, 0, len(req.From))}

	// 按来源会话分组：同一个会话的消息可以一次 RPC 批量转发。
	grouped := make(map[int64][]int)
	order := make([]int64, 0, 4)
	for _, ref := range req.From {
		if ref.MessageID <= 0 {
			result.Failed++
			result.Errors = append(result.Errors, "存在无效的消息 ID，已跳过")
			continue
		}
		if _, ok := grouped[ref.ChatID]; !ok {
			order = append(order, ref.ChatID)
		}
		grouped[ref.ChatID] = append(grouped[ref.ChatID], ref.MessageID)
	}

	for _, chatID := range order {
		ids := grouped[chatID]
		fromInput, resolveErr := resolvePeer(ctx, manager, chatID)
		if resolveErr != nil {
			result.Failed += len(ids)
			result.Errors = append(result.Errors, apperr.MessageOf(resolveErr))
			result.Plan = append(result.Plan, fmt.Sprintf("会话 %d：无法定位，跳过 %d 条", chatID, len(ids)))
			continue
		}

		if mode == ForwardModeForward {
			for start := 0; start < len(ids); start += 100 {
				end := start + 100
				if end > len(ids) {
					end = len(ids)
				}
				batch := ids[start:end]
				result.Plan = append(result.Plan,
					fmt.Sprintf("会话 %d → %s：转发 %d 条消息", chatID, toPeer.VisibleName(), len(batch)))

				if req.DryRun {
					result.Sent += len(batch)
					continue
				}

				randomIDs := make([]int64, len(batch))
				for i := range randomIDs {
					randomIDs[i] = rand.Int63()
				}
				rpcReq := &tg.MessagesForwardMessagesRequest{
					FromPeer: fromInput,
					ID:       batch,
					ToPeer:   toInput,
					RandomID: randomIDs,
					Silent:   req.Silent,
				}
				if req.Topic != 0 {
					rpcReq.SetTopMsgID(req.Topic)
				}
				if _, ferr := api.MessagesForwardMessages(ctx, rpcReq); ferr != nil {
					result.Failed += len(batch)
					result.Errors = append(result.Errors,
						fmt.Sprintf("会话 %d 转发失败：%v", chatID, ferr))
					continue
				}
				result.Sent += len(batch)
			}
			continue
		}

		// copy 模式：逐条重新发送媒体，不保留转发标记。
		for _, id := range ids {
			msg, rerr := c.rawMessage(ctx, fromInput, id)
			if rerr != nil {
				result.Failed++
				result.Errors = append(result.Errors, apperr.MessageOf(rerr))
				continue
			}
			media, hasMedia, merr := inputMediaOf(msg)
			if merr != nil {
				result.Failed++
				result.Errors = append(result.Errors, merr.Error())
				continue
			}
			if !hasMedia && msg.Message == "" {
				result.Failed++
				result.Errors = append(result.Errors,
					fmt.Sprintf("消息 %d 既没有媒体也没有文字，无法复制", id))
				continue
			}

			result.Plan = append(result.Plan,
				fmt.Sprintf("会话 %d 消息 %d → %s：复制%s", chatID, id, toPeer.VisibleName(),
					describeMedia(msg)))
			if req.DryRun {
				result.Sent++
				continue
			}

			if hasMedia {
				if _, serr := api.MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{
					Peer:     toInput,
					Media:    media,
					Message:  msg.Message,
					RandomID: rand.Int63(),
					Silent:   req.Silent,
				}); serr != nil {
					result.Failed++
					result.Errors = append(result.Errors,
						fmt.Sprintf("消息 %d 复制失败：%v", id, serr))
					continue
				}
				result.Sent++
				continue
			}

			if _, serr := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer:     toInput,
				Message:  msg.Message,
				RandomID: rand.Int63(),
				Silent:   req.Silent,
			}); serr != nil {
				result.Failed++
				result.Errors = append(result.Errors,
					fmt.Sprintf("消息 %d 发送失败：%v", id, serr))
				continue
			}
			result.Sent++
		}
	}

	return result, nil
}

// describeMedia 生成一条「复制了什么」的描述，用于计划展示。
func describeMedia(m *tg.Message) string {
	raw, ok := m.GetMedia()
	if !ok {
		return "文字"
	}
	switch v := raw.(type) {
	case *tg.MessageMediaPhoto:
		return "图片"
	case *tg.MessageMediaDocument:
		if doc, ok := v.Document.(*tg.Document); ok {
			for _, attr := range doc.Attributes {
				if name, ok := attr.(*tg.DocumentAttributeFilename); ok && name.FileName != "" {
					return "文件 " + name.FileName
				}
			}
		}
		return "文件"
	default:
		return "媒体"
	}
}

// inputMediaOf 把消息里的媒体转换成可再次发送的 InputMedia。
//
// 用的是「引用原文件」的方式（ID + AccessHash + FileReference），
// 不需要先下载再上传，复制大文件也不会消耗额外带宽。
func inputMediaOf(m *tg.Message) (tg.InputMediaClass, bool, error) {
	raw, ok := m.GetMedia()
	if !ok {
		return nil, false, nil
	}

	switch v := raw.(type) {
	case *tg.MessageMediaPhoto:
		photo, ok := v.Photo.(*tg.Photo)
		if !ok {
			return nil, false, fmt.Errorf("消息 %d 的图片已被清理，无法复制", m.ID)
		}
		return &tg.InputMediaPhoto{
			ID: &tg.InputPhoto{
				ID:            photo.ID,
				AccessHash:    photo.AccessHash,
				FileReference: photo.FileReference,
			},
		}, true, nil

	case *tg.MessageMediaDocument:
		doc, ok := v.Document.(*tg.Document)
		if !ok {
			return nil, false, fmt.Errorf("消息 %d 的文件已被清理，无法复制", m.ID)
		}
		return &tg.InputMediaDocument{
			ID: &tg.InputDocument{
				ID:            doc.ID,
				AccessHash:    doc.AccessHash,
				FileReference: doc.FileReference,
			},
		}, true, nil

	default:
		return nil, false, nil
	}
}