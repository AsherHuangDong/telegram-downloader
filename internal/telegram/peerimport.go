package telegram

import (
	"context"
	"strings"

	"github.com/gotd/td/tg"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// ImportChannelPeer 用「索引库里存着的 access_hash」给频道预热一个 peer。
//
// 为什么需要它：采集频道（search_index.db 里 source_channels 那些）从来没在
// 会话列表里打开过，peers.Manager 的 bbolt 缓存里没有它的 access_hash。
// 而 Telegram 的 channels.getChannels 必须带正确 access_hash，拿 0 去问会被
// 服务端拒掉——表现就是资源发现页点播放/下载/预览时报
// 「无法定位会话 -100…（not_found）」，任务一建就失败。
//
// source_channels 里存着采集当时拿到的 access_hash，这里把它写进 peers 缓存
// （与登录态同一个 bbolt，重启后仍然有效），再顺手 ResolveChannelID 校验一次：
// 缓存能命中就说明预热成功，后面 resolvePeer 走的就是这条缓存。
//
// 已缓存过的直接返回 nil：避免每次点下载都写一遍 bbolt。
func (c *Client) ImportChannelPeer(ctx context.Context, channelID, accessHash int64) error {
	if channelID == 0 {
		return apperr.New(apperr.CodeInvalidArgument, "会话 ID 不能为空")
	}
	if accessHash == 0 {
		return apperr.New(apperr.CodeInvalidArgument,
			"索引库里没有这个频道的 access_hash，无法预热（重新采集一次该来源）")
	}

	manager := c.Peers(ctx)
	if manager == nil {
		return apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	self, err := manager.Self(ctx)
	if err != nil {
		return apperr.Wrap(apperr.CodeNotLoggedIn, "读取自身账号失败", err)
	}

	// peers 缓存以裸 ID 为 key，库里的 -100… 全 ID 必须先折过来，
	// 否则写进去的是 A 键、查的时候是 B 键，永远 miss（见 ChannelRawID）。
	raw := ChannelRawID(channelID)

	if _, found, err := manager.GetChannelAccessHash(ctx, self.ID(), raw); err == nil && found {
		return nil
	}

	if err := manager.SetChannelAccessHash(ctx, self.ID(), raw, accessHash); err != nil {
		return apperr.Wrap(apperr.CodeNotFound, "写入频道 access_hash 失败", err)
	}

	// 校验：能按 ID 解析出频道，说明缓存确实生效了。
	if _, err := manager.ResolveChannelID(ctx, raw); err != nil {
		return apperr.Wrap(apperr.CodeNotFound, "预热后仍无法定位频道", err)
	}
	return nil
}

// WarmChannels 尝试把一批频道灌进 peer 缓存，返回其中真的可用的（按传入的全 ID 记）。
//
// 背景（2026-12-31 真机实测）：索引库 source_channels.access_hash 在真采集库里
// 实测全是 0（采集内核设计上不落这个字段），所以「靠库里的 hash 预热」对真数据无效。
// 合法的 access_hash 来源只有两个：
//
//	① 当前账号自己的对话列表——账号加入过的频道，服务端会带回真实 access_hash；
//	② 公开用户名——contacts.resolveUsername 会返回实体（含 access_hash）。
//
// 所以先灌一遍对话列表，再对剩下的按用户名解析。两条都不成立的频道
// （账号没加入、也没有公开用户名）就是真的拿不到，由上层给用户一句人话说明。
func (c *Client) WarmChannels(ctx context.Context, chatIDs []int64, usernames map[int64]string) (map[int64]bool, error) {
	manager := c.Peers(ctx)
	if manager == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	// 入参是全 ID（调用方与库同源），缓存键是裸 ID，这里显式做一次映射，
	// 保证「写进缓存的键」和「后面 resolvePeer 查的键」是同一个。
	rawOf := make(map[int64]int64, len(chatIDs))
	for _, id := range chatIDs {
		rawOf[id] = ChannelRawID(id)
	}

	ready := make(map[int64]bool, len(chatIDs))
	pending := make([]int64, 0, len(chatIDs))
	for _, id := range chatIDs {
		if _, err := manager.ResolveChannelID(ctx, rawOf[id]); err == nil {
			ready[id] = true
			continue
		}
		pending = append(pending, id)
	}
	if len(pending) == 0 {
		return ready, nil
	}

	api := manager.API()

	// ① 对话列表第一页（100 条）：账号加入的频道基本都在最近这一页里。
	// 翻页要维护 offset 游标，收益不抵成本，先只做一页。
	res, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
		OffsetPeer: &tg.InputPeerEmpty{},
		Limit:      100,
	})
	if err == nil {
		var chats []tg.ChatClass
		switch v := res.(type) {
		case *tg.MessagesDialogs:
			chats = v.Chats
		case *tg.MessagesDialogsSlice:
			chats = v.Chats
		}
		if len(chats) > 0 {
			if applyErr := manager.Apply(ctx, nil, chats); applyErr != nil {
				return ready, apperr.Wrap(apperr.CodeNetwork, "读取对话列表失败", applyErr)
			}
		}
	}

	remaining := make([]int64, 0, len(pending))
	for _, id := range pending {
		if _, err := manager.ResolveChannelID(ctx, rawOf[id]); err == nil {
			ready[id] = true
			continue
		}
		remaining = append(remaining, id)
	}

	// ② 公开用户名：解析成功后实体已经进了缓存，再 Resolve 一次确认能按裸 ID 命中。
	// 注意 ResolveDomain 返回的 peer.ID() 就是裸 ID，拿它跟全 ID 比会永远不相等。
	for _, id := range remaining {
		name := strings.TrimSpace(usernames[id])
		if name == "" {
			continue
		}
		peer, perr := manager.ResolveDomain(ctx, name)
		if perr != nil || peer == nil {
			continue
		}
		if peer.ID() != rawOf[id] {
			continue
		}
		if _, err := manager.ResolveChannelID(ctx, rawOf[id]); err == nil {
			ready[id] = true
		}
	}

	return ready, nil
}
