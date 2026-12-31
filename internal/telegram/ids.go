package telegram

import (
	"context"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
)

// channelFullIDBase 是 Bot API 风格的频道全 ID 偏移量：全 ID = -(裸 ID + 1e12)。
const channelFullIDBase int64 = 1000000000000

// ChannelRawID 把 -100… 形式的频道全 ID 折回 Telegram API 用的裸频道 ID。
//
// 为什么必须有这一步（2026-12-31 真机实测结论）：
// gotd 的 peers 缓存在保存频道时用的是 `tg.Channel.ID`，也就是裸 ID
// （见 gotd/td telegram/peers/apply.go：k.ID = ch.ID），而 peers.Manager 的
// ResolveChannelID 是拿传入的 id **原样** 当缓存 key 去查。
//
// 而本项目库里、Bot API 里、以及会话列表里流通的 chat ID 是 -100… 的全 ID。
// 直接把全 ID 丢进 ResolveChannelID 一定查不到，实测对同一批频道的结果是：
//
//	-1004350770363 → got empty result for InputChannel{ChannelID:-1004350770363}
//	4350770363     → 命中（@youzidj，账号已加入）
//
// 表现为「无法定位会话 -100…，可能尚未加载其访问权限」，于是播放、下载、缩略图
// 全部走不通——哪怕这个频道就在账号的会话列表里。
//
// 非全 ID 形式（用户 ID、普通群、已经是裸 ID）原样返回。
func ChannelRawID(id int64) int64 {
	if id <= -channelFullIDBase {
		return -id - channelFullIDBase
	}
	return id
}

// ChannelFullID 是 ChannelRawID 的逆运算，给需要回写成全 ID 的场合用。
func ChannelFullID(raw int64) int64 {
	if raw <= 0 {
		return raw
	}
	return -(raw + channelFullIDBase)
}

// resolveChannelByID 用「全 ID 或裸 ID 都可以」的方式解析频道。
//
// 库里、UI 里流通的是全 ID，peers 缓存要裸 ID；这里两种都试，调用方不用关心形式。
func resolveChannelByID(ctx context.Context, manager *peers.Manager, id int64) (peers.Channel, error) {
	ch, err := manager.ResolveChannelID(ctx, id)
	if err == nil {
		return ch, nil
	}
	if raw := ChannelRawID(id); raw != id {
		return manager.ResolveChannelID(ctx, raw)
	}
	return ch, err
}

// PeerFullID 把搜索结果里的 PeerID 折成本项目流通的「会话 ID」形态。
//
// 规则与库内一致：频道用 -100… 全 ID，普通群用 -群号，用户用裸 ID。
// 搜索结果的 PeerID 是裸 ID，直接拿去写 sqlite 会跟会话列表里的全 ID 对不上，
// 表现成同一部剧的资源一半挂在 A 频道、一半挂在 B 频道。
func PeerFullID(p tg.PeerClass) int64 {
	switch v := p.(type) {
	case *tg.PeerChannel:
		return ChannelFullID(v.ChannelID)
	case *tg.PeerChat:
		return -v.ChatID
	case *tg.PeerUser:
		return v.UserID
	default:
		return 0
	}
}
