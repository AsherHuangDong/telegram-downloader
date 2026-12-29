# Phase56：左栏头部布局整改 + 进入会话即已读

日期：2026-12-29

## 现象（用户截图）

1. 左栏顶部搜索框右边那个「全部已读」按钮被挤成一列竖排文字（「全/部/已/读」上下摞着），
   搜索框本身也是硬边方块、放大镜贴在最右，看着很糙。
2. 点完「全部已读」后，列表最上面插进一整条蓝色横条「已把 25 个会话标为已读」，
   占掉一两行列表高度，而且不会自己消失，很难看。
3. 进入一个频道后，左栏那条会话的未读数字还在（服务端根本没标已读），
   和「我人已经进频道了、这就等于看了」的直觉不符。

## 根因

1. 旧 CSS 有一条 `Phase13` 的规则把左栏搜索框写死 `flex: 0 0 300px`，左栏宽度（约 400px 内容区）
   减去 300px 搜索框、12px 间距，剩下给按钮的空间只有几十像素，按钮内的中文只能一格一格往下排。
2. 「全部已读」的结果用的是通用的 `<div className="alert alert-info">`，属于流式布局里的块元素，
   插进 `.chat-page` 就会把 `.chat-list` 往下推。
3. 打开会话只在前端把界面上那个徽标留在原处——**没有任何服务端调用**：`readHistory` 从来不发，
   所以服务端 unread 一直是原值，重新拉列表又回原样。

## 改法

**布局（`frontend/public/style.css` + `ChatListPage.tsx`）**

- 删掉写死 300px 的规则，改成 `flex: 1 1 auto; min-width: 0`：搜索框吃掉剩余宽度，按钮不被压缩。
- 搜索框做成胶囊（圆角 999px、高 34px），放大镜 SVG 内嵌左侧 11px，清空按钮固定在右侧 6px，
  聚焦时描边用主题色。
- 「全部已读」换成 34×34 的圆形图标按钮（双勾 SVG），`flex: 0 0 auto`，执行中显示转圈点；
  完整说明放在 `title` 里，鼠标悬停能看到「会把所有有未读的会话标记为已读（会先弹确认）」。
- 「已把 N 个会话标为已读」不再用 `alert` 块，改成浮层 `.chat-toast`：绝对定位在列表底部，
  `pointer-events: none`，4 秒自动消失，完全不挤动列表。
- `style.css?v=43 → 44`。

**进入即已读（Go + 前端）**

- `internal/telegram/read.go` 新增 `Client.MarkRead(ctx, chatID)`：`resolvePeer` 拿到 InputPeer，
  复用已有的 `readPeerHistory`（频道走 `channels.readHistory`，其它走 `messages.readHistory`，`MaxID: 0`）。
- `internal/service/chat.go` 新增 `ChatService.MarkRead(chatID)`（重新生成了绑定）。
- `frontend/src/api.ts` 加 `chats.markRead(chatId)`（用 `unwrapVoid`，这条只返回错误码）。
- `ChatListPage` 用 `useEffect` 盯 `activeId`：一换会话就先把本地徽标清成 0（立刻可见），
  再发 `markRead`；同一个会话只发一次（`readPeer` ref），来回切换不重复打 RPC；
  失败不回滚，下次拉列表拿服务端的真实值。搜索命中跳转、链接跳转走的是同一条 `activeId` 通路，所以都覆盖。

## 取证

后端 RPC 通路（临时探针 `cmd\tdread`，快照 kv.db + 真连账号，验完已删）：

```
目标会话: 搜索引擎 中文导航 超级索引 (id=3472522363) 未读前=85
MarkRead 返回: nil（耗时 753ms）
目标会话未读后=0
```

即：读前 85 条未读 → 一次 `MarkRead` → 重新拉会话列表该会话 unread=0，说明
`resolvePeer` + `readHistory` 这条路真的打到服务端并生效（不只是前端把数字抹掉）。

构建链：`go build ./...`=0、`go vet ./...`=0、`npx tsc --noEmit`=0、`wails3 task build` 重建并重启。

## 边界

- 只有「点开某个会话」才标已读；从没点开的会话未读数保持原样（不做后台批量标记）。
- 「全部已读」仍然按原来的逐个会话 `readHistory`，先弹确认，口径没变。
- 未读徽标是本地先行归零，服务端同步失败不会回滚数字，下次拉列表以服务端为准。
