# Phase 37：片库（本地消息索引层）

## 现象 / 出发点

之前的每一次浏览、搜索、筛选都是一次实时的 `messages.getHistory` / `messages.search`：
关掉窗口就什么都不剩，断网就什么都查不到，也不能按「类型 + 大小 + 时间」这种组合条件筛
——服务端没有等价过滤器。下载器只能「一次搬一个文件」，不能像库一样被查询。

这一轮补的是能力线 1：**索引层**。把消息的定位与识别信息（文档 ID、大小、时长、尺寸、文案、
相册分组、转发来源）落进本地 SQLite，浏览与筛选全走本地，联网只用于「同步新消息」。

## 做了什么

### 数据（`history.db`，迁移 v4）

```sql
msg_index(chat_id, message_id, date, kind, document_id, size, mime, name, caption,
          grouped_id, duration, width, height, fwd_chat_id, fwd_name, fwd_msg_id, indexed_at,
          PRIMARY KEY (chat_id, message_id))
chat_index(chat_id PRIMARY KEY, title, kind, messages, bytes,
           max_message_id, min_message_id, synced_at)
```

- 索引与下载历史共用同一个库：一次迁移、一个文件，不会多一个需要备份的数据目录。
- `idx_msg_index_{chat_date,kind,size,doc}`：翻页、类型筛、大小筛、按文档 ID 找重复份都走索引。
- `document_id` 在这里就落了（`photo.ID` / `document.ID`），转发后不变 —— 下一轮做「文件级去重」
  不需要再补一次迁移。

### 后端

- `internal/telegram/index.go`：`ScanHistory(chatID, offsetID, limit)` 一页一 RPC，只返回带媒体的
  条目；`ChatMeta` 拿会话名与类型。文件名仍走 `prettyName`，与下载时落盘的名字一致。
- `internal/store/index.go`：`Upsert`（ON CONFLICT 幂等）、`Search` / `CountQuery`（关键词、类型、
  大小、时间、排序、分页）、`KindCounts`、`ChatStat(s)`、`ClearChat`。会话汇总每次从明细重算，
  计数不会和明细对不上。
- `internal/service/index.go`：`Sync(chatID, mode, pages)`、`Search`、`Chats`、`ClearChat`。
  - `head`：从最新往下扫，遇到已索引的最大消息 ID 就停 → 只补新消息。
  - `deep`：从已索引的最小消息 ID 继续往前扫 → 补更早的历史。
  - **每翻一页就落库**：中途断网 / 关窗口，已同步的部分不丢，再点一次接着来。
  - 一次最多 50 页（5000 条消息），默认 5 页，避免超大频道把界面卡住。

### 前端（片库页）

抽屉里新增「📚 片库」：

- 顶部：会话下拉（已索引的带条数、排前面）+「同步最新」「继续往前挖」「清空索引」「刷新」。
- 筛选：关键词（防抖 300ms，文件名 + 文案）、类型 chip（带计数）、大小区间、排序。
- 列表：预览图（滚到附近才取）、文件名、会话、大小、时间、时长、分辨率、相册 / 转发标记。
- 多选：单条勾选、全选本页、清空选择；「下载勾选」复用会话页的入队入口（同一套任务卡、
  命名规则、断点续传），下载后自动切到任务页。
- 空态区分：库里一条都没有 → 引导去同步；有数据但被筛选排除 → 提示放宽条件。

## 验证

1. `go test ./internal/store/` 新增 3 个用例：幂等 upsert（重复同步 0 新增、改名生效、汇总等于明细）、
   条件查询（跨会话带会话名、类型 / 关键词 / 通配符转义 / 大小 / 排序 / 分页 / 计数口径一致）、
   清空会话。
2. `go build ./...`、`go vet`、`npx tsc --noEmit` 全通过。
3. 真机（沙箱复制 `session/kv.db` + `history.db`，`TD_GUI_DATA_DIR` 指向副本）：
   - 群组 `搜索引擎 中文导航 超级索引`：head 3 页写入 20 条；再跑一次 0 新增；
     deep 2 页再补 13 条，区间从 `3852923..3853216` 扩到 `3852716..3853216`。
   - 频道 `AI短剧|黄果短剧`：head 3 页写入 299 条 / 33.6 GB，区间 `45794..46154`；
     再跑一次 0 新增；deep 2 页 +200 条，区间 `45582..46154`。
   - 查询：「视频 + 大文件优先」命中 372 条，首条 800 MB / 1280×720 / 带 document_id；
     跨会话查询带出会话名，总数 532 = 499 + 33。
4. 打开成品 exe，真实库迁移到 v4（`schema_migrations` 1–4、四张索引齐全），旧表历史记录不受影响。

## 还没做（按能力线顺序）

- 能力线 2：内容寻址去重 —— 用 `document_id` 找同一文件在多会话/转发链里的重复份，存储只留一份。
- 能力线 3：规则触发（条件 → 入队 / 转发 / 通知）。
- 相册整组选择、按会话的「已下载 / 未下载」对账，等 2 落地后一起做。
