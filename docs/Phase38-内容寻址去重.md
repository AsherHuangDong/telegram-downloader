# Phase38 内容寻址去重（秒传）

## 一句话

同一份文件（Telegram 里 `document_id` 相同，跨会话、跨转发链都不变）本地只存一份：
命中已有文件时**不走网络**，直接硬链接到目标目录，任务卡上标一句「秒传」；
片库再叠加「重复 ×N」「已下载」两个标记和「只看重复」筛选。

## 为什么用 document_id 而不是哈希

| 方案 | 代价 |
| --- | --- |
| 下载后算 sha256 | 必须先把文件下回来才有键，去不了重 |
| 文件大小 + 文件名 | 同名不同内容会误判，不同名同内容又漏判 |
| **`document_id`（照片用 `Photo.ID`）** | 已经在消息里，零成本拿到；转发、转载、跨会话都不变 |

`tmedia.Media` 结构体里没有 ID 字段（只有 `InputFileLoc/Name/Size/DC/Date`），
所以 `internal/telegram/docid.go` 单独加了 `ResolveDocID`：先查消息缓存
（`rawMessageAt`，命中就不发 RPC），取不到再取一次消息。

## 落库设计

`download_history` 迁移 v5：

- 加列 `doc_id INTEGER NOT NULL DEFAULT 0`；
- 用 `msg_index` 里已有的 `(chat_id, message_id) → document_id` **回填老历史**；
- 加索引 `idx_history_doc (doc_id, status, size)`。

查询接口 `PathsByDoc(docID, size, limit)`：只返回 `status='completed'` 且
`path<>''` 的记录，且**要求 size 完全一致**才认——同一 doc_id 但大小不符时宁可重下，
不拿错文件硬链过去。

## 命中后的三种落法（`internal/download/dedupe.go`）

| 场景 | 做法 |
| --- | --- |
| 「另存为」指定了明确路径 | 复制成独立文件（用户要的是单独一份，不是共享 inode） |
| 同路径重复下载 | 路径相同直接算完成，什么都不干 |
| 普通下载 | `UniquePath` 后**先试 `os.Link` 硬链接**（不额外占空间），失败退回复制，复制失败清掉半截文件再走正常下载 |

整体不阻断：解析 doc_id 失败、历史里查不到、磁盘上文件已被删，都视为「没命中」继续正常下载，
不会因为去重把下载搞挂。

## 开关

设置页「同内容只存一份（秒传）」，默认**开启**。
`store.Settings.Dedupe *bool` 用指针实现：老设置文件里没有这个字段时按开启处理，
用户手动关过才记住 `false`。

## 片库侧

`MsgEntry` 增三个字段：

- `DupCount`：同一 `document_id` 在索引里出现几次（含本条）；
- `SavedPath`：本地那份文件的路径（历史里最新一条 completed）；
- `Downloaded = SavedPath != ""`。

`Search` 用两个相关子查询算出来；`MsgQuery.OnlyDup` 走 `where()` 里的子查询条件。
前端片库加「只看重复」chip，行内显示 `重复 ×N`（hover 显示路径）和 `已下载` 徽标，
下载时把 `docId` 一起带上，省一次消息解析。

## 真机验证（2026-12-28，真实账号沙箱副本）

用 headless harness（临时 `cmd/dedupverify`，验完已删）在数据目录副本里跑，
流程：挑一个小媒体 → 下载到目录 A → 同一条消息再下一次到目录 B。

| 用例 | 会话 | 文件 | 大小 | doc_id | 结果 |
| --- | --- | --- | --- | --- | --- |
| 文档/图片 | `3918995486` AI短剧\|黄果短剧 | `海量资源搜索 海搜 TG必备的最全 搜索引擎.jpg`（msg 46154） | 90,476 B | 4996877119992303137 | A、B 同 inode，note=「秒传：本地已有同一文件，硬链接（不额外占空间）」 |
| 照片 | `3472522363` 搜索引擎 中文导航 超级索引 | `绿色项目日入😎😎😎😎.jpg`（msg 3853309） | 94,529 B | 6151938896997061837 | 同上 |

两条用例都确认：第二次**没有走网络**（`SameFile` 为真、`note` 已记录），
`download_history.doc_id` 正确落库（没走 `ItemSpec.DocID`，走的是 `ResolveDocID` 解析这条路径）。

单测：`go test ./internal/...` 全绿，含
`TestHistoryDocIDAndPaths`、`TestHistoryBackfillsDocIDFromIndex`、
`TestPrepareDedupesExistingFile`、`TestPrepareDedupeFallsBackWhenFileGone`、
`TestMaterializeExplicitPathCopies`。

## 已知边界

- 同一份文件在 Telegram 里被重新上传（不同 `document_id`）不会被认成重复——这是有意的，
  重新上传意味着字节可能变了；
- 秒传产物是**硬链接**，用户如果拿外部工具原地改写 A 那份，B 也会跟着变（同一个 inode）。
  这是「只存一份」的代价，想要独立副本请用「另存为」；
- 片库的「已下载」依赖索引里有这条消息；没同步过的会话要先同步一次。
