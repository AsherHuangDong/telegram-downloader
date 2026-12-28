# Phase51 会话库共用（快照兜底）+ 破坏性操作护栏 + 全部已读

对应来源：`tools套件体验报告-2026-12-28.md` 的分派单（F1 / F7 / F8）。
本轮只做四件事，不改动下载主链路。

## 1. P0：下载器常开时 tgsearch 读不到会话库

现象：GUI 开着（bbolt 独占锁）时，`tgsearch` 5 秒后 `rc=1`，报 `打开会话存储失败: open bolt: timeout`；追更管家整批失败。

做法（B 方案，已落地）：

- `internal/store/kv.go`
  - 新增 `OpenKVWithTimeout(path, timeout)`，原 `OpenKV` 转调它（默认 5s，行为不变）。
  - 新增 `KV.Verify() (int, error)`：`db.View` 遍历 bucket 里每个 value 各复制一遍，bucket 缺失即报错，用来判断「这份快照是不是结构完整、能读」。
- `cmd/tgsearch/main.go`
  - 先 `OpenKVWithTimeout(..., 250ms)` 探锁：拿得到就直接用（不付出任何额外代价）。
  - 拿不到且属于锁超时 → `snapshotKV` 复制一份只读副本再开：
    - 每轮**连拷两次比 SHA-256**（间隔 120ms，最多 3 hop），只有两次字节完全一致才认为「这一瞬间源库没在写」；
    - 打开副本后再跑 `KV.Verify()` 全遍历，`recover` 接住 bbolt 的 panic；
    - 不通过就重拷，退避 `150ms × attempt`，最多 4 轮；
    - 副本在临时目录，结束 `os.RemoveAll`，**对原库零写入**。
  - 命中兜底时在 stderr 打一行「会话库被其它进程占用，改用只读快照继续（N 个键…）」，方便事后判断。

为什么不能只拷一次：bbolt 的 meta 页提交和页落盘不是原子的，拷到一半源库提交，副本的 meta 就指向还没写下来的页，打开即报错；也可能「能打开但读某个 key 才炸」。所以必须是「两次一致 + 全遍历校验」。

A 方案（下载器内起 127.0.0.1 只读查询接口 + token，tgsearch 优先直连）**没做**：它是根治（会话库只由下载器持有），但要新增 IPC 面、token 生命周期和 tgsearch 的降级分支，成本中高；本轮先把「下载器开着也能查」这条打通，A 留作后续。

## 2. 破坏性操作护栏

- 消息行「删除」：确认弹窗本来就有（写明「同时删除对方副本、不可恢复」），本轮只补视觉与提示——加 `.msg-action-danger`（左侧分隔线 + 红字）与 title「删除这条消息（会先弹确认）」，避免和「回复」挨着误点。
- 「本页全选」：原来一点就全勾。现在先弹确认框，写明「将选中这 N 个文件（共 X）；选中只是打勾，还要点『开始下载』才会入队」。已全选时再点仍是取消全选（不弹框）。
- 整会话下载：`.batch-confirm` 文案从「发现 N 个文件」改成「将影响 N 个文件，共 X（确认后立即入队，可在任务页暂停或取消）」。

## 3. 全部已读

- 服务端没有「一键全部已读」的 RPC，只能逐会话读。新增：
  - `internal/telegram/read.go`：`ReadResult{Scanned,Marked,Failed,Errors}`、`Client.MarkAllRead(ctx, maxDialogs)`——`messages.getDialogs` 100/批手动分页（`offset_date/offset_id/offset_peer` 用批里最后一条的 `top_message` 推），`unread_count > 0` 才处理，每 20 个让出 250ms，遇 `FLOOD` 立即停并如实返回，单会话失败只计 `Failed` 且只留前 3 条原因；`readPeerHistory` 按类型分派 `channels.readHistory`（`InputChannel{ChannelID,AccessHash}`）或 `messages.readHistory`，都是 `MaxID 0`。
  - `internal/service/chat.go`：`ChatService.MarkAllRead()`（内部 `maxDialogs=1000`）。
  - 前端：会话列表页头加「全部已读」按钮 → 确认框写明「已载入 N 个会话共 X 条未读，只影响未读计数」→ 成功后提示「已把 N 个会话标为已读」并刷新列表让徽标归零。

## 4. 验证

| 项 | 命令 / 方式 | 结果 |
| --- | --- | --- |
| Go 编译 | `go build ./...` | 通过 |
| 单测 | `go test ./internal/telegram/` | ok 0.56s |
| bindings | `wails3 generate bindings -clean -ts -i` | 424 Packages / 15 Services / 91 Methods |
| 前端类型 | `npx tsc --noEmit` | TSC=0 |
| 下载器开着跑 tgsearch | `tgsearch -chat 't.me/chiguanz' -q "东京" -limit 3` | rc=0、约 7s、stderr「183 个键」（旧版此场景 5s 超时 rc=1） |
| 批量并发 | `tgsearch -batch bin\_bench.json -jobs 2` | rc=0、4s、「批量 2 条，成功 2 条，2 路并发」 |
| 会话枚举 + 读已读会话（只读探针） | 临时 `go test -run TestManualReadOnlyMarkAllRead`（`TGREAD_BENCH=1`，库被占用时走快照） | 扫 85 个会话、44 个有未读共 10737 条；对已读频道跑 `readPeerHistory` → ok，无状态变化 |

「全部已读」的**真实点击**没有代跑：它会把现场 6931/447/274 这些未读真清零，属外部副作用，留给用户自己按。

## 5. 涉及文件

- `cmd/tgsearch/main.go`（快照加固 + 250ms 探锁）
- `internal/store/kv.go`（`OpenKVWithTimeout` / `Verify`）
- `internal/telegram/read.go`（新建）
- `internal/service/chat.go`（`MarkAllRead`）
- `frontend/src/pages/MessagePage.tsx`、`frontend/src/pages/ChatListPage.tsx`、`frontend/src/api.ts`
- `frontend/public/style.css`、`frontend/index.html`（样式版本 v=42）
- `frontend/bindings/**`（重生成）
