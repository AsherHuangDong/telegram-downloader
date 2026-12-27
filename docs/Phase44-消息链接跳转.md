# Phase44 消息里的链接可点、点了能跳到对应频道

这次把消息正文里的链接变成真能点的东西：频道/群/用户链接点了直接切到那个会话（带消息 ID 就定位到那条消息），普通网页交给系统浏览器，邀请链接给出明确说法。

## 为什么先做这个

频道里的内容大量是「引流帖」：一句文案加一条 `t.me/xxx` 或 `@xxx`。之前正文只是纯文本，用户只能手动复制、去搜、再翻——少了客户端最该有的一个动作。

## 后端

### 正文链接切分（`internal/telegram/textlinks.go`，新建）

- `Message` 增加 `Links []TextLink`，`TextLink{Offset, Length, Text, URL, Kind}`。
- 偏移按 **Unicode 码点** 输出。Telegram 的 entities 用 UTF-16 码元，`utf16Boundaries` 先把 `offset/length` 换算成码点下标，前端用 `Array.from(text)` 切，emoji 和中文都不会错位。
- 覆盖的实体：`messageEntityUrl`（正文即地址）、`messageEntityTextUrl`（文字与地址不同，例如「点这里下载」）、`messageEntityMention`（`@name` → `t.me/name`）。
- 兜底正则：正文里没被实体标记的 `t.me/...`、`t.me/+hash`、`@name` 也认。匹配前一个字符是字母数字/下划线/斜杠就跳过，避免把 `xu@t.me.com` 这种域名当成会话。

### 链接归一化与分类（`internal/telegram/link.go`）

- 新增 `NormalizeTextLink`：补 `https://`、去掉 `www.`、`tg://resolve?...` 归一成 `https://resolve?...`，并给出种类：
  - `tg`：`t.me/<name>`、`t.me/<name>/<id>`、`@name`；
  - `invite`：`t.me/+hash`、`t.me/joinchat/hash`（按用户名解析不了，必须先加入）；
  - `web`：其它 http/https。
- 解析层拆成 `parseLink(raw, requireMessage)`：`ParseMessageLink` 仍然要求带消息 ID（下载单条消息用），`ParseChatLink` 允许只指向会话；同时接受 `@name` 与纯用户名。
- 新增 `ResolveChatLink` → `ChatTarget{URL, Chat, MessageID, ThreadID, CommentID}`，复用原来的 `peerOfLink`，频道没加入/用户名不存在时返回明确错误。

### 服务层

- `ChatService.OpenLink(ref)` → `ChatTarget`（界面点链接时调）。
- `DialogService.OpenURL(url)`：只放行 http/https，用系统默认浏览器打开（和「打开文件」「打开目录」同一套 `launch`）。

## 前端

- `MessagePage`：
  - 新增 `renderRich(text, links, onTag, onLink)`：先按链接偏移切段，链接段落包成可点的 `span.text-link`，其余段落继续走原来的 `#标签` 渲染。链接位置与文案取自**同一条消息**（相册里文案常只挂在一条上）。
  - `openMsgLink`：`tg` → `chats.openLink` 拿到会话与消息 ID，回调 `onOpenChat` 切会话并定位；`web` → `dialogs.openUrl`；`invite` → 提示「先在 Telegram 里加入该频道」并用浏览器打开邀请页。打不开时用提示条写清原因。
- `App.tsx`：新增 `handleOpenChat(chat, messageId)` —— 换会话、清掉搜索种子、`jump.n + 1`（连点同一条也重新定位）。
- 样式：`.text-link` 点状下划线、hover 实线加底色；`.text-link-tg` 略加粗；`.text-link-invite` 灰色虚线（和可跳转链接区分开）。`style.css?v=37`。

## 验证

- 单测（`internal/telegram/textlinks_test.go`）：
  - emoji 在前时实体偏移换算正确（UTF-16 6 → 码点 5）、链接文字与地址一致；
  - `TextURL` 隐藏链接（「点这里下载」→ `t.me/abc/7`）与 `@abc_channel` 都识别；
  - 无实体时兜底抓 `t.me/abc/12` 与 `@some_chan`，偏移切出的文字与 `Text` 一致；
  - 邮箱域名 `xu@t.me.com` 不被当成会话链接；
  - `NormalizeTextLink` 六组用例；`ParseChatLink` 允许无消息 ID，`ParseMessageLink` 仍然拒绝。
- `go test ./internal/telegram/ ./internal/service/ ./internal/store/` 全绿；`go build ./...`、`wails3 generate bindings -clean -ts -i`（含 `OpenLink` / `OpenURL` / `ChatTarget` / `TextLink`）、`npx tsc --noEmit` 全部通过。
- 真机（一次性 `cmd/linkverify`，验完已删）：用现有会话连上 Telegram，读频道 `3918995486`（AI短剧|黄果短剧）最近 100 条 —— **7 条带链接**；分类正确：`t.me/+b5khxr…` 判为 `invite`，`t.me/skywalker52000`、`t.me/haisou?start=…` 判为 `tg`。对公开链接实际解析：`https://t.me/skywalker52000` → `chat="4K60斗鱼虎牙精品热舞" id=3799016848`，说明「点链接 → 拿到会话 → 切过去」这条链路在真实账号下可用。
- 重建 `bin\telegram-downloader.exe`（51,170,816 B，06:49:01）并启动（PID 20196），库迁移仍为 1–8。

## 已知边界

- 邀请链接（`t.me/+hash`）没法解析出会话，只能提示并交给浏览器；要跳转得先在官方客户端加入。
- 私有链接 `t.me/c/<id>/<msg>` 依赖本地 peer 缓存，没缓存的会话解析会失败并给出提示。
- 消息里的链接点击后不改变原会话的滚动位置：目标会话是重新加载的一页，定位靠已有的 anchor 逻辑（和搜索跳转一致）。
