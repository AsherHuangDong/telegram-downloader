# Phase10：真实头像、相册格子排列、整条全选

本轮把三件「用起来最刺眼的不像微信」的地方补掉：会话与频道头像换成真实图片、一条消息里的多个媒体按 3 列格子排列且文案在图下、每条消息能一键全选自己做整组下载/转发。

## 一、能力映射

| 用户诉求 | 落地 | 实测 |
| --- | --- | --- |
| 频道/群组头像显示真实图片，不用默认图标 | `ChatAvatar` 组件 + 后端 `ChatAvatar(chatID)` 取 `UserProfilePhoto` / `ChatPhoto` | 会话列表 12 个会话全部真实头像；消息页标题左侧圆形头像 |
| 一条消息多个图片/视频，横向最多 3 个，保持纵横比 | `groupMessages()` 按 `groupedId` 合并相邻消息为一行；`.media-grid` 三列；`cellRatio()` 夹取比例 + `object-fit: contain` | 6 图相册渲染为 3×2 格子，600×800 与 560×900 混排时每格各自保持比例 |
| 消息文案在预览图下面 | 行内顺序：格子 → 「N 个文件 · 总大小」→ 文案 → 已选项列表 | 已确认（见下「验证方式」） |
| 每条消息能全选所有内容下载 | 行级复选框 `toggleGroup(msgs)`，整组进/出选中集合 | 勾一次 → 底部「已选 6 个文件」；「开始下载」→ 6 个文件落盘 |
| 整条也能整组转发 | 行级「转发」把整组 `messageId` 一起塞进弹窗，`submitForward` 走批量 `send.forward` | 弹窗副标题显示「相册 6 个文件」，后端一次 `messages.forwardMessages` 带 6 个 ID |

## 二、实现结构

### 头像

- `internal/telegram/avatar.go`（新增）：`ChatAvatar(ctx, chatID)` → `resolvePeer` 判断是 user / chat / channel → 分别用 `users.getUsers`、`messages.getChats`、`channels.getChannels` 拿 `PhotoID` → 组 `tg.InputPeerPhotoFileLocation` → `fetchFileBytes` 取字节，上限 `avatarMaxBytes = 256KB`（正常头像 20~80KB）。
- `preview.go`：把原来 `fetchThumb` 里的分片读取抽成 `fetchFileBytes(ctx, api, loc, max, what)`，缩略图和头像共用一份下载实现。
- `client.go`：`Client.avatarCache map[string]thumbEntry`，与缩略图共用 `thumbMu`；超过 400 条整体重建，避免无限增长。
- `chats.go`：`Chat.HasAvatar`，`buildChat` 里按 user/chat/channel 三个分支分别判 `PhotoID != 0`，前端据此决定要不要发取图请求（没有头像的会话不发请求，省一次 RTT）。
- `service/chat.go`：`Avatar(chatID int64) (string, *ErrorPayload)`，返回 data URI。
- `frontend/src/ChatAvatar.tsx`（新增）：模块级 `cache`（会话 ID → data URI）+ 4 条并发通道的队列（`MAX_PARALLEL = 4`），列表滚动时不会一次性打出几十个请求；取不到就退回原来的 emoji 兜底。

### 相册格子

- `MessagePage.tsx` 从「一行 = 一条消息」改成「一行 = 一组消息」：`interface MessageGroup { key, msgs, groupedId }`，`groupMessages()` 把相邻且 `groupedId` 相同的消息合并（相册在 Telegram 里就是 N 条共享 `grouped_id` 的连续消息），组内按消息 ID 升序。
- `MediaCell`：每格用 `aspect-ratio` 保留自身比例、`object-fit: contain` 不裁切；悬停出「下载」小按钮，底部渐变条显示文件名。
- `cellRatio()` 把宽高比夹在 0.8~2.4：超长竖图（如 1:3 的长截图）不至于把一行撑到两屏高，极端比例仍由 `contain` 保证不裁切。
- `.media-grid`：`repeat(3, minmax(0, 1fr))`、`gap 6px`、`max-width 540px`——横向最多 3 个，且整块不会跟着窗口无限拉宽。
- 行内顺序固定为 格子 → 元信息 → 文案，文案不再压在图上。
- 行级按钮在多图时文字变「全部下载」，`quickDownload(msgs)` 与 `submitForward` 都改成批量；`forwardMsgs: Message[]` 承接整组。

## 三、真机自测

环境：Windows 本机、真实账号 jam smith（DC5）、产物 `bin\telegram-downloader.exe`。

1. 会话列表：jam smith、SOSO 搜索、xiaorou1、BotFather、「搜索引擎 中文导航 超级索引」、「攝徒日記香港粉紅交流群」、「三梦的美颜」、「Jav高清」、「gif图出处」、「黄豆AI短剧日更」、「黄瓜漫剧」等全部显示各自真实头像，无默认图标，无占位闪烁。
2. 打开任一会话：标题左侧 34px 圆形头像为频道真实头像。
3. 相册：打开一个 6 图相册的群，一行渲染成 3 + 3 两行格子，各格按原始比例（含 600×800 竖图与 560×900 长竖图）留白显示不裁切；格子下方「6 个文件 · 1.1 MB」，再下方是这条消息的文案；右侧按钮为「全部下载 / 转发」。
4. 整条全选：点行首复选框 → 6 个格子全部出现蓝色选中边框，底部变为「已选 6 个文件」并出现「清空选择」。点「开始下载」→ 底部提示「下载完成：6 个文件 → C:\Users\黄东\Downloads\Telegram Desktop」，目录里 6 个 `.jpg` 齐全（每个 120KB~226KB）。
5. 整组下载：点行内「全部下载」→ 同样一次落 6 个文件，提示「下载完成：6 个文件」。
6. 整组转发：点行内「转发」→ 弹窗副标题为「<群名> · 相册 6 个文件 · <首图文件名>」，说明整组 6 个 `messageId` 都进了请求；后端 `ForwardMessages` 对同一来源会话的消息走一次 `messages.forwardMessages`（最多 100 条一批）批量转发，Telegram 侧按原相册分组落地。

> 说明：验收用的这个相册所在群内容敏感，截图不入库；本节第 3~6 条的视觉证据以文字记录为准，UI 层面的证据见 `docs/evidence/F10-整条全选6个文件.png`、`F10-整组下载完成.png`（只裁了底部状态栏与提示条，不含消息内容）。

### 证据

- `docs/evidence/F10-会话列表真实头像.png`
- `docs/evidence/F10-标题栏真实头像.png`
- `docs/evidence/F10-整条全选6个文件.png`
- `docs/evidence/F10-整组下载完成.png`

## 四、取舍与已知限制

1. **头像体积**：只取 256KB 上限的 profile photo，不做本地磁盘缓存——头像走的是 data URI，进程重启重取一次，代价是每个会话几十 KB、几十毫秒，换来不往用户目录写隐形文件。会话多到几百个时才需要考虑落盘。
2. **并发 4 通道**：一次最多 4 个取图请求在路上。列表 12 个会话首屏几乎瞬间铺满；如果以后会话数上千，需要改成随滚动懒加载。
3. **比例夹取**：`cellRatio()` 把比例压到 0.8~2.4，牺牲了一点「绝对还原」，换行高稳定；长截图在格子里仍是完整显示（`contain`），只是上下留黑边。
4. **跨分页相册会断行**：相册刚好跨在两页边界时，当前按页各自成组，会显示成两行。属于已知限制，等做「消息窗口按 ID 连续合并」时一起处理。
5. **上传进度面板不滚动**：发送与上传页的「上传进度」列表超出窗口高度时被裁掉，看不全（本轮复测 3 文件合成相册时暴露）。这与本轮三项诉求无关，单独记一笔。
6. **合成相册上传复测未通过**：用应用自身的「上传文件 + 合成相册」把 3 张本地图片发到收藏夹时，进度停在第二个文件 100% 后不再前进，收藏夹里也没出现相册。该路径本轮未改动（Phase7 的实现），初步怀疑是连续上传触发的服务端限流未被重试覆盖，待单独排查；因此本轮相册验收改用真实存在的群相册，不用自造数据。