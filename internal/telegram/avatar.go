package telegram

import (
	"context"
	"encoding/base64"
	"fmt"

	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// avatarMaxBytes 是头像取图的字节上限，正常头像 20~80KB，留足余量。
const avatarMaxBytes = 256 * 1024

// ChatAvatar 返回会话头像的 data URI（image/jpeg;base64,...）。
//
// 只走一次 upload.getFile：拿 entity 上的 profile photo id，拼
// InputPeerPhotoFileLocation 直接要图。结果按 会话 ID 缓存在内存里，
// 会话列表一次翻 50 条也只会在首次拉取时走网络。
func (c *Client) ChatAvatar(ctx context.Context, chatID int64) (string, error) {
	if chatID == 0 {
		return "", apperr.New(apperr.CodeInvalidArgument, "会话 ID 不能为空")
	}
	key := fmt.Sprintf("%d", chatID)

	c.thumbMu.Lock()
	if c.avatarCache != nil {
		if hit, ok := c.avatarCache[key]; ok {
			c.thumbMu.Unlock()
			return hit.data, hit.err
		}
	}
	c.thumbMu.Unlock()

	data, err := c.fetchAvatar(ctx, chatID)

	c.thumbMu.Lock()
	if c.avatarCache == nil {
		c.avatarCache = make(map[string]thumbEntry, 32)
	}
	if len(c.avatarCache) > 400 {
		c.avatarCache = make(map[string]thumbEntry, 32)
	}
	c.avatarCache[key] = thumbEntry{data: data, err: err}
	c.thumbMu.Unlock()

	return data, err
}

// fetchAvatar 真正去取头像字节。
func (c *Client) fetchAvatar(ctx context.Context, chatID int64) (string, error) {
	api := c.API()
	if api == nil {
		return "", apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	manager := c.Peers(ctx)
	if manager == nil {
		return "", apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	peer, err := resolvePeer(ctx, manager, chatID)
	if err != nil {
		return "", err
	}
	photoID, err := profilePhotoID(ctx, api, peer)
	if err != nil {
		return "", err
	}

	raw, err := fetchFileBytes(ctx, api, &tg.InputPeerPhotoFileLocation{
		Peer:    peer,
		PhotoID: photoID,
	}, avatarMaxBytes, "获取头像失败")
	if err != nil {
		return "", err
	}
	if len(raw) == 0 {
		return "", apperr.New(apperr.CodeNotFound, "这个会话没有头像")
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(raw), nil
}

// profilePhotoID 查出 peer 当前头像的 photo id（没有头像返回 NotFound）。
func profilePhotoID(ctx context.Context, api *tg.Client, peer tg.InputPeerClass) (int64, error) {
	notFound := apperr.New(apperr.CodeNotFound, "这个会话没有头像")

	switch p := peer.(type) {
	case *tg.InputPeerUser:
		users, err := api.UsersGetUsers(ctx, []tg.InputUserClass{
			&tg.InputUser{UserID: p.UserID, AccessHash: p.AccessHash},
		})
		if err != nil {
			return 0, apperr.Wrap(apperr.CodeNetwork, "获取用户资料失败", err)
		}
		for _, u := range users {
			user, ok := u.(*tg.User)
			if !ok {
				continue
			}
			if photo, ok := user.Photo.(*tg.UserProfilePhoto); ok && photo.PhotoID != 0 {
				return photo.PhotoID, nil
			}
		}
		return 0, notFound

	case *tg.InputPeerChannel:
		result, err := api.ChannelsGetChannels(ctx, []tg.InputChannelClass{
			&tg.InputChannel{ChannelID: p.ChannelID, AccessHash: p.AccessHash},
		})
		if err != nil {
			return 0, apperr.Wrap(apperr.CodeNetwork, "获取频道资料失败", err)
		}
		if chats, ok := result.(*tg.MessagesChats); ok {
			for _, item := range chats.Chats {
				channel, ok := item.(*tg.Channel)
				if !ok {
					continue
				}
				if photo, ok := channel.Photo.(*tg.ChatPhoto); ok && photo.PhotoID != 0 {
					return photo.PhotoID, nil
				}
			}
		}
		return 0, notFound

	case *tg.InputPeerChat:
		result, err := api.MessagesGetChats(ctx, []int64{p.ChatID})
		if err != nil {
			return 0, apperr.Wrap(apperr.CodeNetwork, "获取群组资料失败", err)
		}
		if chats, ok := result.(*tg.MessagesChats); ok {
			for _, item := range chats.Chats {
				chat, ok := item.(*tg.Chat)
				if !ok {
					continue
				}
				if photo, ok := chat.Photo.(*tg.ChatPhoto); ok && photo.PhotoID != 0 {
					return photo.PhotoID, nil
				}
			}
		}
		return 0, notFound

	default:
		return 0, notFound
	}
}