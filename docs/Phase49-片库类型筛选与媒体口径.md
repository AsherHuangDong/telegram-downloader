# Phase49：片库类型 chip 修正（只收媒体 + 计数按未筛结果）

## 现象

片库 chip 行显示「全部 60 / 视频 0 / 图片 0 / 音频 0 / 文件 0」，切到视频、音频等类型后列表直接空掉，只有「全部」有内容。

## 根因

1. **纯文本命中被当成条目**：跨频道关键词搜索走 `kindParam="all"`，服务端返回的大量命中是「只贴了链接的通知类纯文本」，`hitsToEntries()` 把它们也算成一行，`kindOfMedia(null)` 返回空串，于是这批行既不属于视频也不属于图片，只在「全部」里计数。
2. **计数在筛选之后算**：`runQuery` 里先做本地类型 / 大小过滤，再统计各类型数量。选中任一 chip 后，其它类型必然归零，chip 上的数字看起来像「没有内容」。
3. **服务端范围按 chip 走 document**：视频 / 音频 / 文件都映射成 `document`，图片映射成 `photo`，一次请求拿不到全部类型，chip 之间口径天然不一致。

## 改法

- `hitsToEntries()` 只收带媒体的命中（`if (!hit.message.media) continue;`），相册命中仍整组铺开。片库这一页的语义就是「媒体」，纯文本本来就不该出现。
- 服务端范围固定 `kind = "media"`（图片 + 视频 + 音频 + 文件一次给全），`chatId=0` 时走 `messages.searchGlobal`，选了频道走 `messages.search`。
- 类型 / 大小改为**纯本地渲染层筛选**（`shown` memo），不再进 `runQuery` 依赖，切 chip 不重新发请求。
- 类型计数按「未筛类型」的这批结果统计，翻页时用 `mergeCounts` 累加，四个 chip 的数字同时有值。
- 列表、空态、底部「已显示 N 条」「全选当前列表」统一改用 `shown`。

## 真机验证

临时 harness（`cmd/globench`，验完已删）在真实会话上跑全局搜索：

| 范围 | 命中 | 扫描 | 耗时 |
| --- | --- | --- | --- |
| media | 60（视频 51 / 图片 9） | 400 | 4.3s |
| document | 60 | 100 | 0.42s |
| photo | 60 | 100 | 1.3s |

`media` 慢是因为服务端没有等价过滤器，要按页扫描再本地筛（这次扫了 400 条才凑够 60 条媒体）；换来的是「全部」里图片和视频都在、四个 chip 数字对得上。`document` 虽然快，但只回 `apk` 之类文件，视频几乎不见，不能作为「全部」的来源。

- `npx tsc --noEmit` 通过
- `go test ./internal/telegram/` 通过
- `wails3 task build` 重建 `bin/telegram-downloader.exe`（51,186,176 B，18:16:34），已启动新进程（PID 11244）

## 影响文件

- `frontend/src/pages/LibraryPage.tsx`
