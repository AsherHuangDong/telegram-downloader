# Phase 4 — 整会话批量下载

整理日期：2026-12-12
分支基线：`3bd3391`（字节级断点续传）

## 1. 目标

在单条消息下载之外，提供「把一个会话里符合条件的媒体一次性入队下载」的能力，并保证：

- 规模可预览、可限定范围，不会因为一次点错就把几万条媒体塞进任务队列；
- 真实账号、真实网络下的枚举与入队全部跑通，不使用任何模拟数据；
- 与既有的断点续传、历史记录、取消语义保持一致。

## 2. 实现

### 2.1 枚举：`internal/telegram/batch.go`

`ListAllMedia(ctx, chatID, kind, limit)` 通过 `messages.search` 枚举媒体消息：

- `kind=video/image` → `InputMessagesFilterPhotoVideo` 一遍；
- `kind=document/file` → `InputMessagesFilterDocument` 一遍；
- `kind=all` → 上述两种过滤器各跑一遍，再按消息 ID 去重。

分页参数：`batchPageSize=100`、`batchMaxPages=500`、`batchMaxItems=5000`；`searchWithRetry` 命中 FLOOD_WAIT 时通过 `tgerr.FloodWait` 等待重试（3 次），结果按消息 ID 倒序返回。

> 第一版实现是翻全量历史的 `MessagesGetHistory`，在真实群里 85 秒仍未结束（几万条消息、上百次往返），判定不可用后改为搜索版。搜索版同样是“最多扫到 limit 条”，但单页语义更便宜，实测千级媒体秒级返回。

`messages.go` 抽出 `messageView(m *tg.Message) (Message, bool)`，`ListMessages` 与批量枚举共用同一套过滤/格式化逻辑。

### 2.2 服务层：`internal/service/batch.go`

- `PreviewChat(chatID, kind, limit) → BatchPreview{count,bytes,truncated}`：只统计不入队，供前端确认。
- `StartChat(chatID, chatName, dir, kind, limit) → BatchResult{taskId,count,bytes}`：创建下载任务。
- `parseBatchKind` 支持 `all/photo/image/document/file/video`；范围常量 `BatchLimitRecent100 / Recent500 / All`。
- 硬上限：后端 5000 条（`batchMaxItems`），前端只暴露 100 / 500 / 全部三档。

### 2.3 调度层：`internal/download/manager.go`

- `prepare` 从串行改为 4 个 worker 并发 `prepareOne`，`assembleElems` 按原顺序收集结果。几百条媒体逐条 `ResolveMedia` 会表现为“界面卡死”，并发后 136 个 `.tmp` 在数秒内建出。
- `settlePending` 改为按 `progressKey(chatID,messageID)` 匹配 `Item`。并发 `prepare` 后 `Task.Files` 的写入顺序与 `Items` 顺序不再一致，靠下标匹配会写错历史记录。

### 2.4 前端

- `MessagePage.tsx` 头部：类型下拉（全部媒体 / 视频文件 / 图片）+「整会话下载」按钮。未选目录时按钮提示「请先选择下载目录」。
- 点击后先 `preview`，在下载条上方渲染确认条：「发现 N 个文件，共 X」+ 范围下拉（最近 100 / 最近 500 / 全部）+「开始批量下载」+「取消」；改范围立即重新 preview。
- `App.tsx` 的 `handleStartChat` 建任务后切到任务页并 toast「已创建整会话下载任务：N 个文件，共 X」。
- `style.css` 的 `.batch-confirm` 用 flex + `nowrap` + 省略号，避免摘要被压成竖排单字。

## 3. 真实账号 E2E

账号：`5805061762`，tdata `D:\Telegram Desktop\tdata`；隔离数据目录 `D:\tools\moltbot\tmp\TDfresh`，批量下载目录 `D:\tools\moltbot\tmp\TDfresh\batch`。

| 会话 | 预览 | 结果 |
| --- | --- | --- |
| 掘徒日記華粉紅交流群 `@hotchinianews` | 1343 个文件 / 2.7 GB | 早期无预览版本一次性入队，任务卡 0/1343、136 个 `.tmp` 快速建出；因规模不实用主动取消，`.tmp` 全部清理 |
| 黄瓜漫剧｜黄果短剧 `@huangguamanju` | 85 个文件 / 3.0 GB | 验证预览与范围下拉；此轮暴露确认条被挤成竖排，已修 |
| 女神AI短剧精选 `@xck999` | 1981 个文件 / 346.5 GB | 验证大频道枚举速度与预览准确性（未入队） |
| 掘徒日記華粉紅交流群 `@hotchinianews` | 全部 1343 / 最近 100：100 个文件 / 238.7 MB | **完整下载闭环**：选「最近 100 个」→ 入队 100 → 30/100 时 31%、2.6 MB/s → 100/100 完成、238.7 MB |

完成态的落盘与库一致性核对：

- 目录内 100 个成品文件（77 jpg + 23 mp4），`.tmp` 残留 0；
- `download_history` 当日新增 100 条 `completed`，`chat_name`、`file_name`、`path`、`size` 均正确，无并发错位；
- `download_partial` 表 0 行。

证据：`docs/evidence/B-预览1343文件.png`、`B-预览最近100.png`、`B-批量进行中.png`、`B-批量完成100.png`。

## 4. 已知遗留（进入 Phase 5）

1. 取消时在途文件的历史 `error` 写成「发生未知错误：context canceled」，状态虽已是 `canceled`，但措辞应归入友好错误。
2. 批量取消后 `.tmp` 是否保留、以及重开后的「可续传」列表在批量场景下的表现，尚未专门验证。
3. 同名冲突（`UniquePath` 加 `(1)`）尚未在真实批量场景验证。
4. 磁盘空间预检、失败重试策略、规模保护提示尚未实现。