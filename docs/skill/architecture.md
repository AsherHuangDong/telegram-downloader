> 说明：文中出现的 `D:\tools\...`、`C:\Users\...` 是开发机的默认路径，换机器时按 [../SKILL.md](../SKILL.md) 的「环境与默认路径」表覆盖即可，流程不变。

# 架构与数据模型

## 目录

1. 分层
2. 文件地图
3. 一次下载的数据流
4. 任务与文件状态机
5. SQLite 表结构
6. 命名规则
7. 环境变量
8. 前端页面与绑定

## 1. 分层

```
React/TS 页面 (frontend/src/pages)
   ↓ frontend/src/api.ts（统一 unwrap 后端返回的 [data, err]）
Wails 绑定 (frontend/bindings/...)
   ↓
internal/service/*      暴露给界面的服务：Login / Chat / Download / Source / Export / Send / Player / Settings / Dialog / Serve
   ↓
internal/download       下载管理器：任务、并发、分片、断点、速度、命名、历史
internal/telegram       tdl client 封装：登录、会话、消息、搜索、取媒体、上传/转发
internal/store          SQLite(history.db) + bbolt(session/kv.db)
```

服务层只做入参校验与状态聚合，真正的下载执行、断点落库、文件收尾都在 `internal/download`。`internal/appcfg` 管路径与 env；`internal/apperr` 统一错误码。

## 2. 文件地图

- `main.go` —— Wails 启动，装配各 service。
- `internal/download/`
  - `manager.go` —— 任务表、调度、`prepare`/`prepareResume`/`finalize`、`SavePartial` 节流、`RestoreResumable`、`ClearFinished`、`Pause/Resume/Retry`。
  - `download.go`、`fetcher.go` —— 单文件取片（Range/分片）、写 `.tmp`、大小校验后改名。
  - `speed.go` —— 速度滑动窗口；`limiter.go` —— 客户端限速；`advanced.go` —— 分片/并发等高级参数；`disk_windows.go` —— 落盘前空间检查。
- `internal/telegram/` —— `client.go`（连接/DC pool）、`login.go`、`chats.go`、`messages.go`、`search.go`、`link.go`（t.me 解析）、`resolve.go`（取媒体元信息）、`export.go`、`forward.go`、`upload.go`、`groups.go`（相册分组）、`names.go`（原始文件名）。
- `internal/store/` —— `history.go`（历史 + 断点表 + 迁移）、`partial.go`（断点 CRUD，含 upsert 语义）、`kv.go`（bbolt）、`settings.go`。
- `internal/service/source.go` —— 链接/JSON 入口与 `StartItems`（`TargetPath` 优先）。
- `internal/naming/template.go` —— 命名模板变量替换。
- `frontend/src/pages/` —— `ChatListPage`、`MessagePage`、`TasksPage`、`LinkPage`、`HistoryPage`、`SendPage`、`SettingsPage`、`LoginPage`。
- `docs/Phase*.md` —— 每个改动的现象/根因/验证记录，排障时按 Phase 号检索。

## 3. 一次下载的数据流

1. 界面把 `ItemSpec{chatId, messageId, originalName, customName?, targetPath?, caption}` 交给 `DownloadService.Start(dir, items)` 或 `SourceService.StartItems(dir, items)`。
2. `Manager.Start` 建 `Task`（`pending`），按 `limit` 起 worker；`prepare` 逐条 `ResolveMedia` 拿 size/DC，决定保存名。
3. 计算落盘路径：`TargetPath` 非空 → 直接用（目录不存在则建，重名覆盖）；否则 `dir`（或按会话建子目录）+ `UniquePath` 防重名。
4. 打开 `xxx.tmp`（`O_CREATE|O_EXCL`；另存为场景用 `TRUNC` 覆盖），**立即** `savePartialNow(elem, 0)`。
5. 分片下载并按 2 秒节流 `SavePartial`（进度只增不减）；速度来自每文件回调滑动窗口。
6. 收尾 `finalize`：校验长度 → `rename` 成最终名 → 删断点 → 写 `download_history`（终态）。
7. 失败/暂停/被杀：保留 `.tmp` 与断点；取消：`keepOrDropPartial` 删两者。
8. 启动时 `RestoreResumable` 读全部断点，按 `TaskID` 分组还原成 `paused` 卡（ID `resume-<shortHash(TaskID)>`），临时文件已丢失的记录顺手清理。

## 4. 任务与文件状态机

- 任务：`pending → running → completed | failed | canceled`，另有 `paused`（保留断点，可继续）；`pausing` 是内部标志，`retryQueue` 存排队中的失败项重试。
- 文件（`FileProgress`）：`pending / downloading / completed / failed / canceled`。
- 「全部暂停」把 running/pending 转 paused；「全部继续」只把 paused 转回队列，**不改**别的状态；「重试」在当前任务内重启（同一张卡），不新建任务。

## 5. SQLite 表结构（`history.db`）

```sql
download_history(id, chat_id, chat_name, message_id, file_name, saved_as, path,
                 size, status, error, created_at)   -- 只记终态
download_partial(id, chat_id, chat_name, message_id, file_name, save_name,
                 dir, tmp_path UNIQUE, size, bytes, updated_at, task_id)  -- 断点
schema_migrations(version, applied_at)             -- 当前 1/2/3
```

- `task_id` 由迁移 v3 用 `ensureColumn` 补（先 `PRAGMA table_info` 再 `ALTER TABLE`），老库平滑升级。
- `download_partial.bytes` 的 upsert 语义：`size` 相同取 `MAX(旧, 新)`，`size` 变了才允许重算为 0——防旧一轮收尾把进度改小。
- `bbolt`（`session/kv.db`）存 tdl session 与设置。**GUI 在跑时外部打不开（`open bolt: timeout`），先 `Stop-Process`。**

## 6. 命名规则

`prettyName(raw, media, caption, messageID, mime)`：真实文件名 → 文案首行 → `video_<msgID>`；**不用日期**。模板变量 `{name}` 原名、`{n}` 序号、`{ext}` 扩展名（缺省自动补）。`frontend/src/lib/rename.ts` 提供查找替换、模板、正则、以及 `RANGE_PRESET`（「剧名1-2」→「剧名 第1-2集」，把区间当一个视频，不拆集）。

## 7. 环境变量

| 变量 | 用途 |
| --- | --- |
| `TD_GUI_DATA_DIR` | 覆盖数据目录（沙箱验证用） |
| `TD_GUI_DOWNLOAD_DIR` | 覆盖默认下载目录 |
| `TD_GUI_PROXY` | Telegram 代理，如 `socks5://127.0.0.1:7890` |
| `TD_GUI_THREADS` | 单文件分片并发（1–32） |
| `TD_GUI_POOL_SIZE` | DC 连接池（1–64） |
| `TD_GUI_LIMIT` | 同时下载文件数（1–32） |
| `TD_GUI_APP_ID` / `TD_GUI_APP_HASH` | 覆盖 Telegram API 凭据 |

## 8. 前端页面与绑定

- `api.ts` 是所有后端调用的唯一入口，用 `unwrap` / `unwrapVoid` 把 `[data, err]` 变成抛异常。
- `TasksPage` 用 `overrides`（本地状态覆盖）+ `lastKnown`（续传瞬间别让界面跳成 0 B）平滑展示。
- `LinkPage` 的目录键：`localStorage['td.link.dir']`；单条下载走 `dialogs.saveFile` + `ItemSpec.TargetPath`，批量走页面目录。
- 改 Go 服务签名或模型后必须 `wails3 generate bindings -clean -ts -i`，否则 `frontend/bindings` 里的类型对不上。
