# tg-downloader v0.3.0 Phase A · 源码现状与技术实施方案

> 文档性质：**只读勘查报告 + 最小改造方案**。本轮 0 代码改动、未触碰 `kv.db` / `watchlist.json` / `library.db`。
> 勘查时间：2026-12-31（北京时间）。勘查方式：实读源码 + 实跑命令（PowerShell，Go 1.26.12）。
> 结论口径：凡写「可以/不可以」的，后面必须跟真实文件路径 + 行号或命令输出；拿不到证据的一律写入 §8.6「待验证假设」，不写成结论。

---

## 0. 一页结论

### 0.1 版本与仓储（先纠正口径）

| 项 | 真实值 | 证据 |
| --- | --- | --- |
| 分支 / HEAD | `main` / `06a10725ed3a6228e8236d413a1d91010dd13ce9`（短 `06a1072`） | `git rev-parse HEAD` |
| 程序版本 | **0.2.4**（Phase67） | `internal/version/version.go`：`const Version = "0.2.4"`，注释「与 git tag v0.2.4 保持一致」 |
| 工作区 | 干净（`git status --porcelain` 空，`git diff --stat` 空） | 见 §10 |
| remote | `https://github.com/AsherHuangDong/telegram-downloader.git` | `git remote -v` |

**版本不是记忆里的 0.2.2。** v0.3.0 的起点是 0.2.4 / `06a1072`。

### 0.2 五项勘查结论（详见 §2–§7）

| # | 勘查项 | 结论 | 一句话依据 |
| --- | --- | --- | --- |
| 1 | 项目结构 / 入口 / 绑定 / 路由 | **清楚，无隐藏装配** | `main.go` 319 行线性装配；`application.NewService` 注册 16 个服务；前端是 `Tab` 状态机 + 常驻 `ChatTab` 栈，无 react-router |
| 2 | 会话复用 / kv.db 独占 | **bbolt 独占写，只读打开也拿不到锁；唯一安全路径是「复制快照」** | 三路打开探针：RW 与 `ReadOnly:true` 均 `timeout`；GUI 持锁时 `tgsearch` 自动降级快照并返回 `PARTIAL_SUCCESS` |
| 3 | 已加入频道列表 / 读历史分页 / 取 media 元信息 / 感知编辑删除 | 前三项**可以**，第四项**完全不可以（0 实现）** | `ListChats`、`ScanHistory`/`ListMessages`、`messageView`；全仓 `UpdateDispatcher|OnNewMessage|OnEditMessage|OnDeleteMessages` 零命中 |
| 4 | tgsearch 命令路由 / tdl 调用方式 | tgsearch 是**纯 flag 单命令**，无子命令；tdl 在仓库内是**源码依赖**，另有独立 `C:\tdl\tdl.EXE` v0.20.4，**都没有 search 能力** | `cmd/tgsearch/main.go:801 main()`；`tdl --help` 子命令只有 backup/login/migrate/recover/chat/download/extension/forward/upload |
| 5 | 单实例 / 锁 / 备份 / 测试构建 | **无单实例互斥、无自动备份**；38 个 `_test.go`；`go build/vet/test` 全绿 | grep `SingleInstance|CreateMutex|flock` 零命中；README 只有手工备份说明 |

### 0.3 三个可复用点（决定改造成本很低）

1. **采集**：`internal/telegram/index.go:55 ScanHistory(ctx, chatID, offsetID, limit)` 一次 RPC 只取带媒体的消息，返回 `([]IndexEntry, lastID, hasMore)` —— 天生就是增量采集器。
2. **解析**：`internal/telegram/index.go:155 indexEntryOf` 已把「文件名 / caption / mime / kind / 大小 / 宽高 / 时长 / 转发来源 / DocumentID」全部归一好，`DocumentID` 对转发不变，可直接当内容唯一键。
3. **检索**：`internal/service/index.go:213 IndexService.Search(q store.MsgQuery)` + `internal/store/history.go` 的 `msg_index`（实测已索引 **5516 条真实消息**）。

### 0.4 三个卡点（方案必须正面处理）

1. **未加入频道拿不到历史**：`MessagesSearchGlobal` 只覆盖「账号可访问的会话」，私有/未加入频道不在其中（§4.5、§8.5）。
2. **没有编辑/删除感知**：无 updates 订阅，只能「重扫对账」（§4.4）。
3. **kv.db 只有一把锁**：新增的采集/索引功能**绝不能再开第二个 bolt 连接**，否则要么等 20s 弹致命框，要么互相超时（§3）。

---

## 1. 版本、仓储、运行环境

### 1.1 仓储与版本

```
$ git rev-parse HEAD
06a10725ed3a6228e8236d413a1d91010dd13ce9
$ git log -1 --format='%h %ad %s'
06a1072 2026-12-31 06:01:13 +0800 docs(Phase67): 记录首屏截图踩坑…
$ git status --porcelain     # 空
$ git diff --stat            # 空
```

`internal/version/version.go`：

```go
// Version 是本程序对外版本号（与 git tag v0.2.4 保持一致）。
const Version = "0.2.4"
```

### 1.2 数据目录（`internal/appcfg/appcfg.go`）

| 常量 / 方法 | 行号 | 值 |
| --- | --- | --- |
| `EnvDataDir` | 23 | `"TD_GUI_DATA_DIR"` |
| `Config.DataDir` | 70（`Load`） | `os.Getenv(EnvDataDir)`，缺省 `%APPDATA%\TelegramDownloader` |
| `SessionDir()` | 59 | `<DataDir>/session` |
| `DatabasePath()` | 62 | `<DataDir>/history.db` |

实测当前数据目录 `C:\Users\黄东\AppData\Roaming\TelegramDownloader`：

| 文件 | 大小 | 说明 |
| --- | --- | --- |
| `session\kv.db` | 131,072 B | bbolt，登录态 + peer 缓存；SHA-256 `cf9bd89e…f681e66e3`，mtime `2026-12-31T08:45:44+08:00` |
| `history.db` | 2,605,056 B | SQLite（+`-shm` 32,768 / `-wal` 482,072） |
| `localapi.log` | 8,440 B | 只读接口日志 |
| `localapi.json` | **不存在** | 只读接口当前关闭 |

**现场约束**：GUI `telegram-downloader`（PID 33164，启动于 2026-12-31 07:20:43）正在运行并持锁 `kv.db`。本轮所有涉及 kv 的实测都在**副本**（`C:\Users\Public\release-r11\tel\data-real`、`C:\Users\Public\phaseA\locktest`）上做，真库一字节未写（mtime 前后一致）。

---

## 2. 项目结构、Go 入口、Wails 绑定、前端路由

### 2.1 目录与规模

```
D:\tools\telegram-downloader
├─ main.go                 319 行，唯一进程入口
├─ cmd\
│   ├─ connprobe\          连通性探针
│   ├─ e2e\                端到端取证（沙箱/真机）
│   ├─ schemacheck\        evidence JSON schema 自查
│   └─ tgsearch\           ★ 独立 CLI：频道/全局搜索（26,845,696 B）
├─ internal\
│   ├─ apicheck\           编译期断言第三方签名（downloader/tdl）
│   ├─ appcfg\  apperr\  boot\  download\  e2e\  evidence\
│   ├─ localapi\           进程内只读 HTTP 接口（默认关闭）
│   ├─ naming\  serve\  store\  telegram\  tgauth\  version\
│   └─ service\            业务服务（16 个注册到 Wails）
├─ frontend\               React + TS（Vite），bindings 由 wails3 生成
├─ docs\                   60 份 PhaseNN 文档 + evidence-schema.md + SKILL.md
├─ scripts\                build.ps1 / dev.ps1
├─ build\                  wails3 平台脚手架
└─ bin\                    telegram-downloader.exe / tgsearch.exe
```

Go 侧：**124 个 `.go` 文件 / 26,685 行**；测试 **38 个 `_test.go`**。

### 2.2 Go 入口装配顺序（`main.go`）

1. `boot.Mark("main-enter")`（冷启动打点）
2. `appcfg.Load()` → 数据目录
3. `openKVWithRetry(cfg.SessionDir()+"/kv.db", 20*time.Second)` → bbolt；超时 → `fatalDialog` 退出（`main.go:60-65`、`261-276`）
4. `store.OpenHistory(cfg.DatabasePath())` → SQLite `history.db`
5. `history.Index()` → 打开 `msg_index` / `chat_index`
6. `telegram.New(cfg, kv)` + `NewLoginManager`
7. `download.NewManager(download.Options{Resolver: &download.MediaResolver{Resolve: tgClient.ResolveMedia, ResolveDoc: tgClient.ResolveDocID}, History:…, Partial:…, PoolProvider:…, Threads, Limit})`
8. `service.NewSettingsService` / `localapi.New` / 各业务 service
9. `application.NewService(…)` **×16** 注册到 Wails
10. `application.New(…)` + `dlManager.SetNotifier` / `sendService.Notify` / `rulesService.Notify` / `govService.Notify` / `govService.Alert` 事件桥
11. `app.Window.NewWithOptions{1280×800, URL:"/"}`
12. 后台 goroutine：治理巡检（45s 后起）、规则巡检（25s 后起）、每秒 `app.Event.Emit("time", …)`、`tgClient.Connect(ctx)`（30s 超时）

### 2.3 Wails 绑定方式

- **Go → 前端**：`application.NewService(svc)` 逐个注册；前端**不手写 IPC**，直接 import `frontend/bindings/**` 生成物（`api.ts` 里 import 这些 binding 并包一层）。
- **Go → 前端事件**：`app.Event.Emit("time"|"dl-progress"|…)`；前端用 `@wailsio/runtime` 的 `Events.On` 订阅。

新增一个「资源发现」页 = 新增一个 service 注册 + 一个 binding import + 一个 `Tab` 分支，**不需要改 IPC 协议**。

### 2.4 前端路由组织

- **无 react-router**。`App.tsx:20`：

```ts
type Tab = "chats" | "library" | "rules" | "governance" | "tasks" | "history" | "tools" | "send" | "settings";
```

- 主区按 `tab` 分支渲染：`TasksPage`(367) / `HistoryPage`(370) / `LibraryPage`(374) / `RulesPage`(381) / `GovernancePage`(384) / `LinkPage`(387) / `SendPage`(390) / `SettingsPage`(394)。
- 会话区不是路由，是**常驻标签栈**：`ChatTab{chat, init, nonce, seed}`，`<ChatListPage>`(469) + 多个 `<MessagePage>`(503)，只切显隐不重建（这是「返回不刷新」的实现基础）。
- 源文件规模：`api.ts` 24.6K / `App.tsx` 22K / `pages/MessagePage.tsx` 97K / `LibraryPage.tsx` 48K / `LinkPage.tsx` 41K / `ChatListPage.tsx` 38K / `TasksPage.tsx` 37K。

---

## 3. 会话复用机制：kv.db 是独占写，只读打开也拿不到锁（实测）

### 3.1 源码事实

`internal/store/kv.go:51-70`：

```go
func OpenKV(path string) (*KV, error)            { return OpenKVWithTimeout(path, 5*time.Second) }
func OpenKVWithTimeout(path string, timeout time.Duration) (*KV, error) {
    db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: timeout})  // 第 56 行
    …
}
var _ storage.Storage = (*KV)(nil)   // 编译期断言：KV 实现 tdl 的 storage.Storage
const BucketName = "tdgui"
```

**没有 `ReadOnly` 选项，也没有共享读模式。** 一个进程打开 = 独占。

### 3.2 三路打开方式实测（仓库外最小探针，与 `store.OpenKVWithTimeout` 同一底层调用）

探针：`C:\Users\Public\phaseA\kvprobe`（`bbolt v1.3.9`），在 **GUI 正持锁**时对真库执行：

| 方式 | 结果 | 耗时 |
| --- | --- | --- |
| `[1] bolt.Open(…, &bolt.Options{Timeout: 250ms})` | `err=timeout` | 252 ms |
| `[2] bolt.Open(…, &bolt.Options{Timeout: 250ms, ReadOnly: true})` | **`err=timeout`** | 252 ms |
| `[3] os.Open(path)` 纯文件读 | `n=4096 err=<nil>` | 0 s |

**结论：bbolt 的 `ReadOnly` 仍要拿共享锁，被占时照样失败；唯一可行的是「纯文件读 → 复制快照」。**

旁证：GUI 持锁时 PowerShell `Get-FileHash` 直接报
`The process cannot access the file … being used by another process`；改用
`[IO.File]::Open($p,'Open','Read','ReadWrite')` 才能算出 SHA-256 = `cf9bd89e…f681e66e3`。

### 3.3 GUI 持锁 + tgsearch 同时跑（实测）

```
$ bin\tgsearch.exe -global -q 检测师 -kind media -limit 5 -direct off `
    -out C:\Users\Public\phaseA\kv-lock.json -stale-after 0
[tgsearch] 会话库被其它进程占用，改用只读快照继续（186 个键，无需关闭下载器）
命中 5 条 | PARTIAL_SUCCESS
exit=0  elapsed=2.38s
```

结果 JSON 的 meta：

```json
{"readMode":"snapshot","databaseLocked":true,
 "snapshotCreatedAt":"2026-12-31T00:50:15Z",
 "sourceDbMtime":"2026-12-31T00:45:44Z",
 "dataAgeSeconds":270,
 "status":"PARTIAL_SUCCESS",
 "warnings":["会话库被其它进程占用，本次结果来自只读快照"]}
```

跑完源库 mtime 未变（仍 `08:45:44`）。

### 3.4 两个 tgsearch 同时跑（实测）

在独立副本 `C:\Users\Public\phaseA\locktest` 上：先起 `tgsearch -batch reqs.json -jobs 2` 作持锁方，再起第二个 `tgsearch -global -q 检测师 -limit 3`：

```
第二个：[tgsearch] 会话库被其它进程占用，改用只读快照继续（183 个键）
        命中 3 条 | PARTIAL_SUCCESS   exit=0  elapsed=6.29s
        meta.databaseLocked=true, readMode=snapshot, dataAgeSeconds=0
```

**结论：tgsearch 之间也是独占，冲突方统一降级为只读快照 + `PARTIAL_SUCCESS`，互不破坏。**

### 3.5 GUI 侧冲突行为

`main.go:60-65 / 261-276`：`openKVWithRetry(..., 20s)` 失败 → `fatalDialog`，文案「会话库被占用，客户端无法启动」+ 错误码 `storage` + 提示关掉 tgsearch 或换数据目录（不用 `TD_GUI_DATA_DIR` 就换不了）。

### 3.6 快照实现细节（`cmd/tgsearch/main.go:313-414`）

- `isLockTimeout(err)`：按 `open bolt` + `timeout` 文案识别
- `classifyOpenError`：locked 类（含中文「另一个程序正在使用此文件」）/ invalid 类（`invalid database|corrupt|checksum|page not found|no such file`）
- `snapshotKV`：最多 4 轮，每轮 `copyFile` 两次、间隔 120 ms 比对 SHA-256；`verifySnapshot` 用 `store.OpenKV` + `KV.Verify()` 遍历全部 key，`recover` 接 panic
- `copyFile` 用 `os.Open(src)` **只读**复制到 `os.MkdirTemp("", "tgsearch-kv-")`

### 3.7 对 v0.3.0 的硬约束

> **采集/索引功能不得新增第二个 bbolt 连接。**
> 正确姿势：进程内已经有 `*store.KV` 时直接复用；CLI（tgsearch）场景沿用现有「试锁 → 快照 → PARTIAL_SUCCESS」路径，不得改成 RW 打开。

---

## 4. 现有能力核查（逐项：能不能 + 代码位置 + 证据）

### 4.1 能否拿「当前账号已加入的频道列表」——**可以**

`internal/telegram/chats.go:71`：

```go
func (c *Client) ListChats(ctx context.Context, q ChatQuery) ([]Chat, error)
// 内部：MessagesGetDialogs 手动分页（batchSize=100, maxDialogs=1000）
//       entities.ExtractPeer 跳过已删除/不可访问；applyPeers 回写 peer 缓存
//       paginateChats 内存排序（置顶优先 → LastDate 倒序 → ID）
```

`Chat` 字段：`ID, Type(private/group/channel/bot), Title, Username, LastMessageID, LastDate, UnreadCount, Pinned, HasAvatar`。

实测证据（Phase67 留存 `C:\Users\Public\dbg-chats\chats.json`）：

```
全量(200) 会话数=84 未读=187 kv键=183 ids=226767651e696471 版本=0.2.4 用时=1.04s
titles: 快搜🔍资源搜索@kuai | SOSO搜搜 | jam smith | Spam lfno Botᅟᅠ | 搜索引擎 中文导航 超级索引 | …
```

**但 `Chat` 里没有**：`membersCount` / 是否公开 / 是否可加入 / `restricted` / 是否有 username 之外的可发现性标记。做「未加入频道池」时这些字段要自己补（`ChatFull`）。

### 4.2 能否读指定频道历史消息并分页——**可以（两条路）**

| 入口 | 位置 | 特点 |
| --- | --- | --- |
| 全量消息 + 相册整组 | `internal/telegram/messages.go:100 ListMessages(ctx, MessageQuery{ChatID, OffsetID, Limit, OnlyMedia, Kind, AnchorID})` | `MessagesGetHistory`，`OffsetID!=0` 时 `offsetID--`（排他上界）；`AnchorID>0` 时 `offsetID=AnchorID+11`（相册最多 10 张，保证整组进本页）；凑不够 limit 会循环 `maxSearchRounds` |
| **轻量采集（推荐）** | `internal/telegram/index.go:55 ScanHistory(ctx, chatID, offsetID, limit)` | 一次 RPC 只取带媒体的消息，返回 `(entries []IndexEntry, lastID int, hasMore bool)`；`len(raw)>=limit` 即判 hasMore |

实测证据（`C:\Users\Public\phaseA\dbprobe` 只读打开真 `history.db`）：

```
counts   msg_rows=5516  chat_rows=4  hist_rows=3
kinds    photo=1470  video=4022  audio=22  file=2
chat_sample
  3918995486  AI短剧|黄果短剧            channel  3499 条  46154..42105
  2749053364  【交流群】中国悲剧档案      group    1061 条  319755..293941
  3916466686  ai成人短剧|漫剧（原创）    channel   955 条   2059..718
  8357473152  快搜🔍资源搜索@kuai        bot         1 条   4719..4719
```

**5516 条真实消息、4 个会话、按 `offsetID` 递增向前翻页**，说明历史读取与分页链路已在生产使用。

### 4.3 能否取 video 文件名 / caption / 正文 / media 元信息——**可以**

`internal/telegram/messages.go:242 messageView`：

- `Text` = `m.Message`（Telegram 里媒体说明文字就在 `message` 字段，**caption 与正文同源**）
- `Media.Kind/Name/Size/Date/Ext/Width/Height/Duration/HasThumb`
- `GroupedID`、`Links=textLinks(...)`
- 缺真名时 `prettyName(media.Name, rawMedia, m.Message, m.ID, mimeOf(rawMedia))` 兜底

`internal/telegram/index.go:155 indexEntryOf` 追加：`DocumentID`（照片取 `Photo.ID`，**转发不变，可当内容唯一键**）、`Mime`、`Kind`（photo/video/audio/file）、`ForwardChatID/ForwardName/ForwardMsgID`。

实测证据（同上 dbprobe，`msg_index` 带 caption 的样例行）：

```
3916466686 2059 photo 126583  TG必备的搜索引擎，快搜kuai帮你发现有趣群组、频道、视频、音乐、电影、新闻
3916466686 2058 video 418678375 回复术士的重启人生  EP01加水印.mp4 | 《回复术士的重启人生》EP1 第一轮人生里他被芙列雅役使…
3916466686 2057 video 242962128 《边境狠人闯深市》  EP2加水印.mp4 | 《边境狠人闯深市》EP2 出狱的杜永孝…
```

**文件名（含集数、`加水印` 这类噪声后缀）与多行 caption 都能完整落库。**

### 4.4 能否感知消息编辑与删除——**不可以（0 实现）**

- 全仓 grep `UpdateDispatcher|OnNewMessage|OnEditMessage|OnDeleteMessages|EditDate|MessagesGetMessageEdit|MessageEdited` → **零命中**
- `gotd/td/telegram/updates` 与 `updater.` 引用数 = **0**
- `internal/telegram/client.go:136 Connect`：`cli.Run` 回调里只做 `Ping` + `Auth().Status`，随后 `<-runCtx.Done()`，**没有注册任何 updates handler**
- `messageView` 未映射 `tg.Message.EditDate`（gotd 结构体里有该字段）

**替代方案（唯一可行）**：重扫对账。`msg_index` 已有 `UNIQUE(chat_id, message_id)` + `ON CONFLICT DO UPDATE`，重扫能覆盖「编辑」；「删除」需要在重扫窗口内把「本次未再出现」的行标 `deleted`（现有代码不会删行，这是要新增的逻辑）。

### 4.5 第 4 项之外的现状补充：搜索能力

| 能力 | 位置 | 实现 |
| --- | --- | --- |
| 单会话搜索 | `internal/telegram/search.go:155 SearchMessages` → `searchInChat`(293) → `MessagesSearch`(309) | 服务端过滤 + 本地按 kind 二次筛 |
| **全局搜索（账号可访问会话）** | 同上 → `searchGlobal`(371) → `MessagesSearchGlobal`(390) | `SearchQuery.ChatID==0` 即全局（`search.go:19-23` 注释） |
| 批量列媒体 | `internal/telegram/batch.go:30 ListAllMedia` / `searchMedia`(94, `MessagesSearch`@110, `searchWithRetry`@160) | 支持 kind 过滤与并发重试 |
| 本地索引检索 | `internal/service/index.go:213 IndexService.Search(store.MsgQuery)` | 查 `msg_index`，秒级、离线 |
| 索引同步 | `internal/service/index.go:85 Sync(chatID, mode=head|deep, pages)`（`indexPageSize=100`, `indexDefaultPages=5`, `indexMaxPages=50`） | 调 `ScanHistory` + `store.Index.Upsert` |

`SearchQuery` 字段（`search.go:21-50`）：`ChatID, Query, Kind, OnlyMedia, Limit, OffsetID, OffsetRate, OffsetPeerID, OffsetPeerKind, NoAlbum, Rounds`。
**没有** 短语/精确匹配字段（引号精确化未实现），**也没有** 「未加入频道」概念。

---

## 5. tgsearch 命令路由与 tdl 调用方式

### 5.1 tgsearch.exe：纯 flag 单命令，无子命令体系

`cmd/tgsearch/main.go:801 main()` 注册的全部参数：

| flag | 默认 | 含义 |
| --- | --- | --- |
| `-chat` | 空 | `t.me/xxx`、`@name`、数字 ID；空 或 `0` = 全局 |
| `-q` | — | 关键词 |
| `-kind` | `all` | `all` / `media` / `photo` / `document` |
| `-limit` | 100（最大 100） | 命中条数 |
| `-timeout` | 150 | 单次超时（秒） |
| `-out` | — | 结果 JSON 路径 |
| `-batch` | — | 请求 JSON 路径，给了就走批量 |
| `-jobs` | 2（1–5） | 批内并发 |
| `-direct` | `auto` | `auto`/`on`/`off`：是否先直连 localapi |
| `-global` | false | 全局搜索 |
| `-stale-after` | 0 | 快照过期阈值 |

**没有任何 verb 子命令**（不存在 `tgsearch resources search` 这种形态）。要承载「统一搜索」，只能：
(a) 新增 flag（如 `-mode resources|-messages`），**保持现有 flag 全部语义不变**；或
(b) 新增独立 `cmd/tgresources`。
推荐 (a)：`bin\tgsearch.exe` 的路径写死在 OMIYRA 的 `settings.tgsearch_exe` 里（见 §5.5），换 exe 名会让下游断链。

### 5.2 localapi：只有三条路由，默认关闭

`internal/localapi/server.go:133-135`：`/v1/ping`、`/v1/search`、`/v1/batch`，全部 `withAuth` 包裹；配置文件 `localapi.json` 不存在 → 当前关闭（`tgsearch` 的 `-direct auto` 会自己回落本地 kv）。

### 5.3 tdl：仓库内是源码库，机器上另有一个同版本 exe

| 形态 | 事实 |
| --- | --- |
| 仓库内 | `go.mod` 依赖 `github.com/iyear/tdl/core v0.20.4`（另有 `gotd/td v0.140.0`、`wails/v3 v3.1.0`、`bbolt v1.3.9`、`modernc.org/sqlite v1.44.3`、`golang.org/x/sync v0.23.0`）→ **不是**子进程调用 |
| 用到的 tdl 包 | `dcpool`、`downloader`、`storage`、`storage/keygen`、`tclient`、`tmedia` |
| 生产代码唯一外部进程 | `internal/service/download.go:457 launchRaw` → `exec.Command("explorer"|"open"|"xdg-open", …)`（打开目录/文件） |
| 机器上的 exe | `C:\tdl\tdl.EXE`，48,958,464 B，2026-08-23；`tdl version` → **Version: 0.20.4 / Commit 9d7d49e**（与 go.mod 版本完全一致） |

`tdl download --help` 实测关键 flag：`-u/--url`（消息链接）、`-d/--dir`、`--template`（默认 `{{ .DialogID }}_{{ .MessageID }}_{{ filenamify .FileName }}`）、`--group`、`-i/-e`（扩展名）、`--skip-same`、`--takeout`、`--continue/--restart`、`--storage`（默认 `path=C:\Users\黄东\.tdl\data type=bolt`）。

### 5.4 关键架构事实：两套 session 完全独立

| 客户端 | session 位置 | 大小 | 说明 |
| --- | --- | --- | --- |
| 本 GUI / tgsearch | `%APPDATA%\TelegramDownloader\session\kv.db` | 131,072 B | bucket `tdgui` |
| **tdl.exe** | `C:\Users\黄东\.tdl\data\default` | 131,072 B | 自己的 bolt（另有 `diagdesktop`/`diagtest`/`diagtest2` namespace） |

→ **同一个账号，两套独立登录态。** 这也解释了为什么「GUI 被占用」时 tdl.exe 完全不受影响：它根本不开 `kv.db`。

### 5.5 tdl 无搜索能力（实测否定）

```
$ C:\tdl\tdl.EXE --help
  backup / login / migrate / recover          Account related
  chat / download / extension / forward / upload   Tools
$ C:\tdl\tdl.EXE chat --help
  export    export messages from (protected) chat for download
  ls        List your chats
  users     export users from (protected) channels
```

**没有 `search`、没有关键词检索、`chat ls` 只列会话。** 搜索必须我们自己实现；tdl 只负责「按消息链接下载」（`download -u`）。

### 5.6 下游真实契约（己间 OMIYRA 怎么调 tgsearch）——必须保持兼容

工程根：`C:\Users\黄东\Doubao\chats\2026-12-26\new-chat-1\视频追更管家`（Python，v1.15.9）。真实调用点：

| 位置 | 事实 |
| --- | --- |
| `updater_core.py:308-309` | 默认找 `…\telegram-downloader\bin\tgsearch.exe`，再兜底 `D:\tools\telegram-downloader\bin\tgsearch.exe` |
| `updater_core.py:2799 tgsearch_exe(cfg)` | 读 `settings.tgsearch_exe`（当前值 = `D:\tools\telegram-downloader\bin\tgsearch.exe`） |
| `updater_core.py:2823` | 「没指定频道」= 空串或 `"0"` → 走 `messages.searchGlobal` |
| `updater_core.py:2850-2851` | 注释明写：会话库 bbolt 独占，两个 tgsearch 同时开都报 `open bolt: timeout`，**必须串行，真并发靠 tgsearch 自己的 `-batch -jobs`** |
| `updater_core.py:2934`、`tests/test_tg_global_media_filter.py:18` | 跨会话路径**必须带 `-kind media`**（否则混进非媒体命中） |
| `updater_core.py:2964` | 「新版 tgsearch 会复制一份快照继续跑」——下游已依赖快照兜底行为 |
| `watchlist.json.settings` 相关键 | `tgsearch_exe`、`tdl_exe=C:\tdl\tdl.EXE`、`tdl_namespace=default`、`telegram_limit=1000`、`telegram_search_limit=100`、`telegram_search_timeout=60`、`telegram_near_span=8`、`telegram_max_per_run=0` |
| `watchlist.json` 结构 | `version/settings/items/rev`；`items` 138 条（`telegram` 7 条、`youzi` 131 条），telegram 条目字段含 `telegram_chat=https://t.me/aiduanju981`、`tg_chat_id=4348282842`、`last_message_id=41549` |

> 只读核对，未修改（SHA-256 `3F0743AC340673E4F344422E87DFBF878C9AA2E925E53B5CFC22B580964D565B`，135,713 B）。

**对 v0.3.0 的约束**：`tgsearch.exe` 现有 flag 的语义、`-batch` 的请求/响应 JSON 结构、`PARTIAL_SUCCESS` + `meta.readMode/warnings` 都不能破坏；新能力只能用「新增 flag / 新增输出字段」的方式加。

---

## 6. 单实例、数据库锁、备份

| 项 | 结论 | 证据 |
| --- | --- | --- |
| 单实例互斥 | **无实现** | grep `SingleInstance|singleInstance|CreateMutex|LockFile|flock|already running` → 零命中 |
| 实际互斥手段 | 只靠 bbolt 独占 | 第二个 GUI 在 `openKVWithRetry` 等 20s → `fatalDialog`（MessageBoxW）退出 |
| 快照校验 | 有 | `store.Verify()` 遍历全部 key，专为「复制到半截」设计 |
| 自动备份 | **无** | 仅 README 第 150 行起「## 数据目录与备份」手工说明（161/165 行：只备份 `history.db` 不备份 `session\` 就要重新登录） |
| SQLite 迁移 | 有框架 | `store/history.go:97 schema_migrations`（version+applied_at）、`345 ensureColumn`（`PRAGMA table_info` 判存在再加列） |

---

## 7. 测试结构与构建命令

### 7.1 测试结构（38 个 `_test.go`）

分布：`internal/download`(9)、`internal/store`(9)、`internal/telegram`(7)、`internal/service`(governance/rules)、`cmd/tgsearch`(`read_stability_test.go`、`read_stability_e2e_test.go`)、`internal/apicheck`、`internal/apperr`、`internal/boot`、`internal/evidence`、`internal/localapi`、`internal/naming`、`internal/tgauth`、根 `main_test.go`。

其中 `internal/apicheck/apicheck_test.go` 是**编译期签名断言**：固定 `downloader.Options` 的字段形状、断言 `downloader.MaxPartSize == 1024*1024`。升级 tdl 会先在这里炸，这是好事。

### 7.2 构建基线（本轮刚跑）

```
go version go1.26.12 windows/amd64
go build ./...   → exit 0
go vet ./...     → exit 0
go test ./...    → 全 ok（cached）
```

无测试文件的包：`build/android/scripts/deps`、`cmd/connprobe`、`cmd/e2e`、`cmd/schemacheck`、`internal/appcfg`、`internal/e2e`、`internal/serve`、`internal/version`。

### 7.3 构建命令与已知坑

- 官方路径：`scripts\build.ps1` → `wails3 task build`（自动 `go install wails3@v3.1.0`、`npm install`、生成绑定与图标、出 `bin\telegram-downloader.exe`，再写 `.sha256`）；`Taskfile.yml` 有 build/package/run/dev/build:server。
- **坑**：`wails3 task build` 偶发卡在 `go mod tidy`。可靠路径：

```powershell
cd frontend; npm run build
cd ..; go build -tags production -trimpath -buildvcs=false `
  -ldflags="-w -s -H windowsgui" -o bin/telegram-downloader.exe .
```

- PowerShell 每次调用都是新进程，必须先设环境：

```powershell
$env:GOROOT='D:\tools\_toolchain\go-1.26.12'
$env:PATH='D:\tools\_toolchain\go-1.26.12\bin;C:\Program Files\nodejs;D:\ffmpeg-8.0.1-full_build\bin;'+$env:PATH
$env:GOTOOLCHAIN='local'
```

---

## 8. 最小改造方案

### 8.1 双来源：为什么要分、怎么独立管理

两种来源的**能力边界根本不同**：

| 维度 | `joined_channel`（已加入） | `search_channel`（未加入 / 搜索型） |
| --- | --- | --- |
| 数据通道 | MTProto 直连（复用现有 session） | 尚未确定，见 §8.6 H1/H2 |
| 能拿到的字段 | 全字段（`DocumentID`/DC/size/mime/宽高/时长/转发来源/caption） | 只有公开可见部分（网页：文本、缩略图、部分文件名） |
| 能否下载 | 能（`ResolveMedia` + tdl downloader） | 取决于是否拿到 `accessHash`；拿不到就只能「先加入再下」 |
| 增量方式 | `ScanHistory(offsetID=0 起)` 按 `cursor_top` 增量 | 只能「re-crawl 页面窗口 + 对比」 |
| 速率限制 | MTProto `FLOOD_WAIT`，靠 `searchWithRetry` 兜 | HTTP 侧要自己限速（建议 1 req/s + 抖动） |

**独立管理 = 两套记录、同一套引擎**。字段（`source_channels`）：

```go
type SourceKind string
const (
    SourceJoined SourceKind = "joined_channel"
    SourceSearch SourceKind = "search_channel"
)

type SourceChannel struct {
    ID          string     // 稳定标识：joined:<chatID> / search:<username> / search:id:<chatID>
    Kind        SourceKind
    Ref         string     // 用户原始输入（@name / t.me 链接 / 数字ID）
    ChatID      int64
    AccessHash  int64      // search 型拿到后可复用，免二次 resolve
    Username    string
    Title       string
    ChatKind    string     // channel/group/bot/user
    Enabled     bool
    CrawlMode   string     // head | deep | window
    CrawlPages  int        // 每次最多翻几页（每页 100 条原始消息）
    IntervalMin int        // 0=只在手动触发时跑
    LastCrawlAt string
    LastStatus  string     // ok | partial | error:<error_code>
    CursorTop   int        // 最新已采集 message_id（增量起点）
    CursorOldest int       // 该源已触达的最老 message_id
    AddedAt, UpdatedAt string
}
```

**状态机（两源共用）**：`idle → scanning → parsing → done | error`，进度写 `crawl_state`；`last_status = partial` 表示「扫到了一部分、有 warn」（对应 tgsearch 的 `PARTIAL_SUCCESS` 语义，口径统一）。

**为什么不做「一个源既 joined 又 search」**：同一 chat 可能今天未加入、明天加入了。规则定为：**以 `chat_id` 为合并键，`kind` 可迁移**（`search:<username>` 解析出 `chatID` 后，若该 `chatID` 已在 `joined_channel` 里，就合并为一条 `joined_channel`，保留历史采集记录，`id` 不变、`kind` 升级）。

### 8.2 共用同一采集与解析引擎

```
                     ┌──────────────────────────────┐
  source_channels ──▶│ Collector 接口（按 kind 路由） │
                     └──────────┬───────────────────┘
             joined_channel    │        search_channel
                     ┌─────────┴──────────┐
                     ▼                    ▼
        MTProtoCollector        WebPreviewCollector（或 ResolveCollector）
        ScanHistory/ListMessages   t.me/s/<name> 解析 / resolveUsername
                     └─────────┬──────────┘
                               ▼
                     Parser（归一：IndexEntry → ResourceDraft）
                               ▼
                discovered_resources + resource_sources（去重合并）
```

接口草案（**只依赖已有函数，不虚构 API**）：

```go
// internal/collect/collector.go
type Collector interface {
    // Probe 校验源可达性，返回真实 chatID/username/title（joined 用 resolve/ListChats；search 用 resolveUsername 或 HTTP 探活）
    Probe(ctx context.Context, src *SourceChannel) (ProbeResult, error)
    // Crawl 从一个游标开始采集，逐条回调；返回下一个游标与是否还有更多
    Crawl(ctx context.Context, src *SourceChannel, cursor int, limit int, emit func(Draft) error) (CrawlResult, error)
}
```

| 引擎环节 | 复用现有实现（已核实存在） |
| --- | --- |
| 会话元信息 | `telegram.Client.ChatMeta`（`index.go:119`）、`ChatAvatar`（`avatar.go:21`） |
| 历史采集 | `telegram.Client.ScanHistory`（`index.go:55`） |
| 完整消息（相册/正文） | `telegram.Client.ListMessages`（`messages.go:100`） |
| 字段归一 | `indexEntryOf`（`index.go:155`）逻辑抽出为 `collect.Normalize`（**纯函数搬迁，不改行为**） |
| 链接生成 | `SearchHit.ChatUsername` 已有（`search.go:69`）；缺失时用 `t.me/c/<chatID>/<msg>` |
| 下载 | `download.Manager` + `MediaResolver{Resolve, ResolveDoc}`（`main.go` 装配） |
| 内容去重 | `DocumentID`（`index.go:155`）+ `content_key` |
| 检索 | `IndexService.Search` 同款 SQL 检索模式（`service/index.go:213`） |

`content_key` 规则（**必须能覆盖「同一文件被转发/网页二创」**）：

```
document_id != 0 → "doc:" + document_id
否则（网页侧拿不到 doc_id） → "nm:" + sha1(normTitle + "|" + size + "|" + mime)
```
拿到 `doc_id` 后若匹配到同 `nm:` 键，做一次键升级（`nm:` → `doc:`）并把 `resource_sources` 迁过去。这是「同内容不同源」能合并成一张卡的关键。

### 8.3 新库 `search_index.db` 表设计草案

**位置**：`%APPDATA%\TelegramDownloader\search_index.db`（`appcfg` 新增 `SearchIndexPath()`，与 `history.db` 同级）。
**独立库的理由**：`history.db` 已被 GUI 的 `*store.History` 独占连接（`modernc.org/sqlite`，WAL 可并发读但写要排队）；采集是**高频写**，混进同一个库会与下载历史/治理巡检抢写锁，出现 `SQLITE_BUSY`，而且 Phase A 承诺「不改 `store/history.go`」。
**连接设置**（必须）：`?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)`。

```sql
-- v1
CREATE TABLE IF NOT EXISTS schema_migrations (
  version    INTEGER PRIMARY KEY,
  applied_at TEXT NOT NULL
);

-- ① 源频道（双来源独立管理，共用一张表靠 kind 区分）
CREATE TABLE IF NOT EXISTS source_channels (
  id             TEXT PRIMARY KEY,             -- joined:<chatID> / search:<username> / search:id:<chatID>
  kind           TEXT NOT NULL,                -- joined_channel | search_channel
  ref            TEXT NOT NULL,                -- 用户原始输入
  chat_id        INTEGER NOT NULL DEFAULT 0,
  access_hash    INTEGER NOT NULL DEFAULT 0,
  username       TEXT NOT NULL DEFAULT '',
  title          TEXT NOT NULL DEFAULT '',
  chat_kind      TEXT NOT NULL DEFAULT '',     -- channel/group/bot/user
  enabled        INTEGER NOT NULL DEFAULT 1,
  crawl_mode     TEXT NOT NULL DEFAULT 'head', -- head|deep|window
  crawl_pages    INTEGER NOT NULL DEFAULT 5,
  interval_min   INTEGER NOT NULL DEFAULT 0,
  last_crawl_at  TEXT NOT NULL DEFAULT '',
  last_status    TEXT NOT NULL DEFAULT '',     -- ok|partial|error:<code>
  last_error     TEXT NOT NULL DEFAULT '',
  cursor_top     INTEGER NOT NULL DEFAULT 0,
  cursor_oldest  INTEGER NOT NULL DEFAULT 0,
  added_at       TEXT NOT NULL DEFAULT '',
  updated_at     TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_src_kind_ref ON source_channels(kind, ref);
CREATE INDEX IF NOT EXISTS idx_src_sched ON source_channels(enabled, last_crawl_at);

-- ② 已采集消息（两源共用；joined 侧字段全，search 侧允许空）
CREATE TABLE IF NOT EXISTS indexed_messages (
  source_id    TEXT NOT NULL,
  chat_id      INTEGER NOT NULL DEFAULT 0,
  message_id   INTEGER NOT NULL,
  date         INTEGER NOT NULL DEFAULT 0,
  kind         TEXT NOT NULL DEFAULT '',       -- photo/video/audio/file/text
  document_id  INTEGER NOT NULL DEFAULT 0,
  size         INTEGER NOT NULL DEFAULT 0,
  mime         TEXT NOT NULL DEFAULT '',
  name         TEXT NOT NULL DEFAULT '',
  caption      TEXT NOT NULL DEFAULT '',
  grouped_id   INTEGER NOT NULL DEFAULT 0,
  duration     INTEGER NOT NULL DEFAULT 0,
  width        INTEGER NOT NULL DEFAULT 0,
  height       INTEGER NOT NULL DEFAULT 0,
  fwd_chat_id  INTEGER NOT NULL DEFAULT 0,
  fwd_name     TEXT NOT NULL DEFAULT '',
  fwd_msg_id   INTEGER NOT NULL DEFAULT 0,
  edit_date    INTEGER NOT NULL DEFAULT 0,     -- 重扫对账用（当前 messageView 未映射，采集侧自己补）
  deleted      INTEGER NOT NULL DEFAULT 0,     -- 重扫后消失即置 1
  content_key  TEXT NOT NULL DEFAULT '',
  indexed_at   TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (source_id, message_id)
);
CREATE INDEX IF NOT EXISTS idx_msg_src_date ON indexed_messages(source_id, date DESC);
CREATE INDEX IF NOT EXISTS idx_msg_doc      ON indexed_messages(document_id);
CREATE INDEX IF NOT EXISTS idx_msg_ckey     ON indexed_messages(content_key);
CREATE INDEX IF NOT EXISTS idx_msg_chat_msg ON indexed_messages(chat_id, message_id);

-- ③ 发现的资源（一部剧/一个文件一张卡）
CREATE TABLE IF NOT EXISTS discovered_resources (
  id            TEXT PRIMARY KEY,              -- content_key 的 sha1，稳定主键
  content_key   TEXT NOT NULL,
  title         TEXT NOT NULL DEFAULT '',      -- 展示名（清洗后）
  norm_title    TEXT NOT NULL DEFAULT '',      -- 归一化键（去空格/标点/全半角/繁简）
  episode       INTEGER NOT NULL DEFAULT 0,    -- 能从名字或正文解析出就填
  season        INTEGER NOT NULL DEFAULT 0,
  quality       TEXT NOT NULL DEFAULT '',      -- 1080p/2160p…
  kind          TEXT NOT NULL DEFAULT '',      -- video/photo/audio/file
  size          INTEGER NOT NULL DEFAULT 0,
  mime          TEXT NOT NULL DEFAULT '',
  doc_id        INTEGER NOT NULL DEFAULT 0,
  source_count  INTEGER NOT NULL DEFAULT 1,
  first_seen_at TEXT NOT NULL DEFAULT '',
  last_seen_at  TEXT NOT NULL DEFAULT '',
  status        TEXT NOT NULL DEFAULT 'new'    -- new|queued|downloaded|ignored
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_res_ckey ON discovered_resources(content_key);
CREATE INDEX IF NOT EXISTS idx_res_title ON discovered_resources(norm_title);
CREATE INDEX IF NOT EXISTS idx_res_feed  ON discovered_resources(status, last_seen_at DESC);
CREATE INDEX IF NOT EXISTS idx_res_doc   ON discovered_resources(doc_id);

-- ④ 资源 × 来源（多源同片 → 一张卡，多处证据）
CREATE TABLE IF NOT EXISTS resource_sources (
  resource_id  TEXT NOT NULL,
  source_id    TEXT NOT NULL,
  chat_id      INTEGER NOT NULL DEFAULT 0,
  message_id   INTEGER NOT NULL,
  document_id  INTEGER NOT NULL DEFAULT 0,
  size         INTEGER NOT NULL DEFAULT 0,
  name         TEXT NOT NULL DEFAULT '',
  caption      TEXT NOT NULL DEFAULT '',
  link         TEXT NOT NULL DEFAULT '',       -- https://t.me/<user>/<msg> 或 https://t.me/c/<chat>/<msg>
  seen_at      TEXT NOT NULL DEFAULT '',
  alive        INTEGER NOT NULL DEFAULT 1,
  PRIMARY KEY (resource_id, source_id, message_id)
);
CREATE INDEX IF NOT EXISTS idx_rsrc_src  ON resource_sources(source_id);
CREATE INDEX IF NOT EXISTS idx_rsrc_chat ON resource_sources(chat_id, message_id);

-- ⑤ 采集游标与进度（断点续采，进程重启不丢）
CREATE TABLE IF NOT EXISTS crawl_state (
  source_id   TEXT PRIMARY KEY,
  phase       TEXT NOT NULL DEFAULT 'idle',   -- idle|scanning|parsing|done|error
  next_offset INTEGER NOT NULL DEFAULT 0,
  scanned     INTEGER NOT NULL DEFAULT 0,
  hits        INTEGER NOT NULL DEFAULT 0,
  started_at  TEXT NOT NULL DEFAULT '',
  updated_at  TEXT NOT NULL DEFAULT '',
  note        TEXT NOT NULL DEFAULT ''
);
```

**中文检索**：`norm_title LIKE '%kw%'` 足够撑 10 万级；若 driver 支持 `fts5(trigram)` 再加 `discovered_resources_fts`（`modernc.org/sqlite v1.44.3` 是否编进 FTS5 需 Phase B 用 `PRAGMA compile_options` 确认，**本轮不作断言**）。

### 8.4 拟新增 / 修改文件清单（逐文件说改什么）

**新增（9）**

| 文件 | 做什么 |
| --- | --- |
| `internal/searchindex/schema.go` | 上面 5 张表的 DDL + `schema_migrations` 版本递进（照 `store/history.go:97/345` 的写法） |
| `internal/searchindex/store.go` | `Open(path)`（WAL+busy_timeout）、`UpsertMessages`、`UpsertResource`（同 content_key 合并 source_count）、`Search(Query)`、`Feed()`、`Sources()`、`crawl_state` 读写 |
| `internal/collect/collector.go` | `Collector` 接口、`SourceChannel`/`Draft`/`CrawlResult` 类型 |
| `internal/collect/mtproto.go` | `joined_channel` 实现：`ChatMeta` + `ScanHistory` 翻页 + 限速重试（复用 `searchWithRetry` 的退避思路） |
| `internal/collect/webpreview.go` | `search_channel` 实现（网页预览路径）：`GET https://t.me/s/<username>?before=<id>`，HTML 解析出 `data-post`/文本/缩略图；限速 1 req/s |
| `internal/collect/normalize.go` | `indexEntryOf` 逻辑抽成纯函数 + `content_key` 计算 + 剧名/集数归一 |
| `internal/service/resources.go` | `ResourcesService`：`Sources()`、`AddSource(ref,kind)`、`Refresh(id)`、`Search(q)`、`Feed(page)`、`Stats()`；进度事件 `resources-progress` |
| `cmd/tgsearch/resources.go` | tgsearch 新 flag：`-mode messages|resources`（默认 `messages`，保持旧行为）、`-src <ref>`、`-refresh`；输出 schema 加 `resources[]` 与 `meta.indexDb` |
| `frontend/src/pages/ResourcesPage.tsx` | 发现页：双来源侧栏 + 资源卡网格 + 「加入下载」按钮 |

**修改（8）**

| 文件 | 改什么 | 兼容性 |
| --- | --- | --- |
| `internal/appcfg/appcfg.go` | 加 `SearchIndexPath()`（`<DataDir>/search_index.db`） | 纯新增 |
| `main.go` | 打开 `search_index.db`（失败**不 fatal**，降级为「资源发现不可用」）+ 注册 `ResourcesService` | 不改 kv 逻辑、不改 `openKVWithRetry` |
| `internal/localapi/server.go` | 加 `POST /v1/resources/search`（`withAuth` 同款） | 只加路由，不动三条旧路由 |
| `cmd/tgsearch/main.go` | 注册 `-mode/-src/-refresh`；`main()` 里按 mode 分流 | 旧 flag 语义逐字不变 |
| `frontend/src/App.tsx` | `Tab` 加 `"resources"` + `navItems` 一项 + 分支渲染 | 纯新增一支 |
| `frontend/src/api.ts` | 包 `ResourcesService` binding | 纯新增 |
| `docs/SKILL.md` | 追加 PhaseA/B 章节与 tgsearch 新 flag 说明 | 文档 |
| `README.md` | 加「双来源资源发现」与 `search_index.db` 说明（含备份范围） | 文档 |

**明确不改**：`internal/store/kv.go`、`internal/telegram/client.go` 的会话管理、`internal/download/*` 的下载内核、`go.mod` 的 Go/Wails 版本、`history.db` 任何表结构。

### 8.5 现有接口不支持的能力 + 代码位置 + 替代方案

| # | 不支持的能力 | 代码位置（证据） | 替代方案 |
| --- | --- | --- | --- |
| 1 | **搜「所有频道」**（未加入/未订阅的频道历史） | `searchGlobal` → `MessagesSearchGlobal`（`search.go:390`）只覆盖「账号可访问会话」；`Chat` 结构无「可加入」字段（`chats.go`） | 分两级：①已加入/可访问 → 现有 MTProto；②未加入公开频道 → `resolveUsername` 拿 `accessHash` 后直接读（**待 §8.6 H1 验证**）；③零登录兜底 → `t.me/s/<name>` 网页预览（**实测覆盖率极低，见下**） |
| 2 | 网页预览对多数影视频道不可用 | 实测：`https://t.me/s/aiduanju981` → 200 / 10,958 B / **cards=0**，正文为「Preview channel — If you have Telegram, you can view and join ai短剧漫剧电影小镇 right away」；`tghub` 同（10,924 B / cards=0）。对照 `durov` → 200 / 144,221 B / **cards=20**、`data-post` 20 个、有 `tme_messages_more` | 网页路径只能作「兜底试点」，不能当主路径；主路径必须是 MTProto + 未加入公开频道读取（H1） |
| 3 | 消息编辑/删除感知 | 全仓 0 处 updates 订阅；`Connect`（`client.go:136`）只 Ping；`messageView` 未映射 `EditDate` | 重扫对账：`indexed_messages` 的 `deleted`/`edit_date` 字段 + 每次采集把「本次未见」置 `deleted=1`（**新增逻辑，不改现有 `msg_index`**） |
| 4 | 未加入频道拿 `DocumentID`/DC（无法直下） | 网页 HTML 只有文本/缩略图；`ResourceDraft.doc_id` 只能来自 MTProto | `content_key` 走 `nm:`（title+size+mime 哈希）；用户点下载时若未加入 → 提示「需先加入该频道」并给一键 `join`（`channels.JoinChannel`，属新增调用，Phase B 评估） |
| 5 | tdl 没有搜索 | `tdl --help` / `tdl chat --help`（§5.5） | 搜索完全自研（就是本方案的主表），tdl 只用于 `download -u` |
| 6 | 无单实例互斥，多开即抢锁 | grep 零命中；`openKVWithRetry` 20s → `fatalDialog` | 短内不改：`tgsearch` 已有快照兜底；`search_index.db` 用 WAL + `busy_timeout=5000` 避免新增第二处硬冲突；Phase C 再考虑互斥体 |
| 7 | 无自动备份 | README 手工说明 | Phase B 顺手加「启动时滚动备份 `search_index.db`（保留 N 份）」，不碰 `kv.db` |

### 8.6 Phase B 必须先验证的假设（本轮**不给结论**）

| 编号 | 假设 | 验证方法（一行命令级） | 判据 |
| --- | --- | --- | --- |
| **H1** | 未加入的**公开**频道，`resolveUsername` 后能否直接 `messages.getHistory` 读到消息（不需要 join） | 用副本 session 起一个最小 probe：`resolveUsername("durov")` → `MessagesGetHistory{Limit:5}` | 返回 ≥1 条消息 = 成立；`CHANNEL_PRIVATE`/`CHANNEL_INVALID` = 不成立，转「先 join 再读」 |
| **H2** | 未加入的**私有**频道（有 t.me/c/ 链接但无 username）是否只能 join | 同上，用私有链接 `t.me/c/<id>/<msg>` 的 `ResolveMessageLink`（`link.go:331`） | 能拿到 peer = 可读；否则只能 join |
| **H3** | `modernc.org/sqlite v1.44.3` 是否编进 FTS5（trigram） | `PRAGMA compile_options;` | 含 `ENABLE_FTS5` 才用 FTS，否则 `LIKE` |

> **为什么本轮不跑 H1/H2**：GUI（PID 33164）正在用同一 auth key 在线。另开连接有 `AUTH_KEY_DUPLICATED`（把在线会话踢下线）的风险，这个代价不该由一次「只读勘查」承担。H1/H2 应在**关掉 GUI 的窗口期**或使用**第二套独立登录**时做。

---

## 9. 风险与明确不做的事

1. **不新增第二个 bbolt 连接**（`kv.db` 一把锁，见 §3）。所有新采集走「进程内复用」或「快照」。
2. **不改 `history.db` 表结构**：`msg_index` / `chat_index` 原样保留，新东西全进 `search_index.db`。
3. **不动 OMIYRA 契约**：`tgsearch.exe` 路径、旧 flag、`-batch` JSON、`PARTIAL_SUCCESS` + `meta.readMode/warnings` 全部保持（§5.6）。
4. **不升级 Go/Wails/tdl 版本**；`internal/apicheck` 的签名断言保持通过。
5. **网页抓取只做本地、低频**：默认 1 req/s + 抖动，不做并发抓取，避免被 Telegram 限流/封 IP。
6. **不重写会话管理**：`internal/telegram/client.go` 的连接/重连/peers 缓存一律不动。

---

## 10. 纪律自证（本轮 0 代码改动）

```
$ git status --porcelain
（空）
$ git diff --stat
（空）
$ git rev-parse --short HEAD
06a1072
```

- `kv.db`：真库 SHA-256 前后一致（`cf9bd89e…f681e66e3`，mtime 未变 `2026-12-31T08:45:44+08:00`）；所有锁实验在副本上做。
- `watchlist.json`：只读解析（SHA-256 `3F0743AC…964D565B`，135,713 B），未写。
- `library.db`：未打开、未触碰。

---

## 附录 A · 本轮证据清单（可复跑）

| 证据 | 路径 / 命令 |
| --- | --- |
| bbolt 三路打开探针 | `C:\Users\Public\phaseA\kvprobe`（`go run . <kv.db>`）→ output: `[1] RW timeout` / `[2] RO timeout` / `[3] os.Open ok` |
| GUI 持锁时 tgsearch | `bin\tgsearch.exe -global -q 检测师 -kind media -limit 5 -direct off -out C:\Users\Public\phaseA\kv-lock.json -stale-after 0` → `PARTIAL_SUCCESS`，`readMode=snapshot`，186 键，2.38s |
| 双 tgsearch 抢锁 | 副本 `C:\Users\Public\phaseA\locktest`，第二个 → 快照 + `PARTIAL_SUCCESS`，6.29s，183 键 |
| 索引库真实数据 | `C:\Users\Public\phaseA\dbprobe`（只读 `history.db`）→ `msg_rows=5516 chat_rows=4`，`video=4022 photo=1470 audio=22 file=2` |
| 会话清单 | `C:\Users\Public\dbg-chats\chats.json` → 84 titles、`kvKeys=183`、`idsDigest=226767651e696471` |
| 网页预览能力 | `Invoke-WebRequest https://t.me/s/durov?q=ton` → 200 / 144,221 B / cards=20；`https://t.me/s/aiduanju981` → 200 / 10,958 B / **cards=0**（Preview channel 页） |
| tdl 能力 | `C:\tdl\tdl.EXE version` → 0.20.4/9d7d49e；`tdl --help`、`tdl download --help`、`tdl chat --help` 输出见 §5.3–§5.5 |
| 下游契约 | `…\视频追更管家\updater_core.py:2799/2823/2850/2934/2964`、`watchlist.json.settings` |
| 构建基线 | `go build ./...`=0、`go vet ./...`=0、`go test ./...` 全 ok（cached） |

---

*本文档由 Phase A 只读勘查产出。代码 0 改动；任何改造需求请先按 §8.6 验证 H1–H3 再进入 Phase B。*
