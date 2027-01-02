# Telegram 下载器（telegram-downloader）

一个 Windows 桌面客户端：在一个窗口里浏览 Telegram 会话与媒体消息、挑文件下载、追更频道内容，进度和速度都来自真实下载回调。

技术栈是 [Wails v3](https://v3.wails.io/) + React/TypeScript + Go，下载内核用 [`github.com/iyear/tdl/core`](https://github.com/iyear/tdl)，定位是「给 tdl 补一个微信式的单窗口界面，并且能被脚本调用」。

当前版本：**v0.4.0**（见 [Releases](https://github.com/AsherHuangDong/telegram-downloader/releases)）。

## 能做什么

- **登录**：从 Telegram Desktop 导入已有会话，或手机号 + 验证码 + 两步验证登录。
- **浏览**：会话列表、会话内搜索、全局搜索（命中点一下直接滚到那条消息）、上拉/下拉加载更多；相册按组展示，一条消息里的链接一行一条。
- **下载**
  - 单条「下载」弹系统另存为，可当场改目录和文件名；批量下载落设置里的目录，一次选好不再弹窗。
  - 入口有三种：消息链接（`t.me/...`）、官方导出的 JSON、本应用自己导出的 JSON。
  - 断点续传：每个文件开工即落库，进程被杀/崩溃后重启会还原成「已暂停」卡，点「全部继续」接着下。
  - 暂停 / 继续 / 全部暂停 / 全部继续 / 失败原地重试；任务卡一行显示实时速度与剩余时间。
  - 命名：有原名用原名，否则用文案首行，再否则 `video_<消息ID>`；支持模板、查找替换、批量改名（含「剧名1-2 → 剧名 第1-2集」这种区间整理）。
- **片库与治理**：本地可查的频道索引、内容寻址去重（秒传）、重复/孤儿文件体检、定时巡检提醒。片库的搜索结果**不用先下载就能看**：视频 / 音频点「播放」直接起播（边下边看，可切清晰度），图片点「预览」看原图（可缩放拖动），点缩略图同样能打开；浮层里可以 ‹ 上一个 / 下一个 › 顺着列表翻。
- **其它**：消息导出 JSON、转发/上传、删除消息（带确认）、会话订阅与规则自动入队、本地 HTTP 服务给外部播放器取片、内置播放器。
- **给脚本用的只读接口**：设置里可开启「本机只读查询接口」，命令行工具 `tgsearch` 就能直接问下载器要搜索结果，不必复制会话库（详见下文）。

## 环境要求

| 依赖 | 版本 | 是否必需 | 说明 |
| --- | --- | --- | --- |
| Windows | 10 / 11（x64） | 必需 | 只验证过 Windows；仓库里保留了 macOS/Linux 的构建任务但没测 |
| Go | **1.26+**（`go.mod` 写的是 `go 1.26.0`） | 从源码构建时必需 | 用 Release 的 exe 不需要 |
| Node.js | **20+**（含 npm） | 从源码构建时必需 | 前端用 Vite 打包 |
| Wails v3 CLI | **v3.1.0** | 从源码构建时必需 | `go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0`；`scripts\build.ps1` 会自动装 |
| Task | v3.44+ | 可选 | `wails3 task` 自带任务运行器，一般不用单独装 |
| ffmpeg | — | **不需要** | 本客户端只做下载与直传播放，不转码、不切片 |

不需要 CGO 或 C 编译器：SQLite 用的是纯 Go 的 `modernc.org/sqlite`。

## 三种跑法

### A. 直接用 Release 的 exe（推荐给只想用的人）

1. 到 [Releases](https://github.com/AsherHuangDong/telegram-downloader/releases) 下载 `telegram-downloader.exe` 与同名 `.sha256`。
2. 校验（可选，但建议）：

   ```powershell
   (Get-FileHash .\telegram-downloader.exe -Algorithm SHA256).Hash.ToLowerInvariant()
   Get-Content .\telegram-downloader.exe.sha256   # 两行应当一致
   ```

3. 双击 `telegram-downloader.exe`。exe 是单文件，前端资源已内嵌，不需要额外文件。
4. 首次启动会引导登录（见下一节）。

免安装、不写注册表；删掉 exe 与数据目录即彻底卸载。

### B. clone 后一条命令构建出自己的 exe

> **先看这条**：仓库**不含**前端产物 `frontend/dist`（`.gitignore` 挡掉了），而 `main.go` 用 `//go:embed all:frontend/dist`。所以 clone 下来**直接 `go build` 会失败**：
>
> ```
> main.go:29:12: pattern all:frontend/dist: no matching files found
> ```
>
> 正确顺序是：**先跑 `scripts\build.ps1`（它会 `npm install` + `vite build` 生成 `frontend/dist`），再 `go build` / `wails3 task build`。** 跑过一次 build.ps1 之后，`go build ./...` 就能通过；直接起客户端仍要用 `wails3 task build`（它带 `-tags production` 与图标资源）。

```powershell
git clone https://github.com/AsherHuangDong/telegram-downloader.git
cd telegram-downloader
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\build.ps1 -Run
```

这个脚本会：定位 Go → 检查 Node → 缺 `wails3` 就按 v3.1.0 自动安装 → `wails3 task build`（自动 `npm install`、生成绑定与图标、编 exe）→ 打印产物体积与 SHA-256，并写出 `bin\telegram-downloader.exe.sha256`。加 `-Run` 构建完直接起窗。

**发版前先过门禁**（版本号四处一致 + `go build/vet/test` + 文档表格 + tgsearch 契约基线）：

```powershell
pwsh -File scripts\release-check.ps1        # 任一项不过即非 0 退出
powershell -File scripts\build.ps1 -Gate    # 门禁通过才构建
```

契约有意变更时（加 flag、加/改 JSON 字段），用 `go run ./cmd/schemacheck -write-contract` 重写
`internal/contract/baseline.json`，并与契约登记稿（`docs/contracts/`）同一次提交，否则门禁会红。

不想用脚本，等价的手工命令：

```powershell
go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
$env:PATH = "$env:USERPROFILE\go\bin;$env:PATH"
wails3 task build          # 产物在 bin\telegram-downloader.exe
.\bin\telegram-downloader.exe
```

> `wails3 task build` 末尾那句 `Remove-item *.syso` 在 Windows 上偶尔让退出码变 1，但 exe 其实已经产出——以文件时间戳为准，不要被退出码误导。构建前请先关掉正在运行的旧 exe，否则文件被占用会失败。

### C. 开发模式（前端热更新）

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\dev.ps1
```

Vite 开发服务器在 `http://localhost:9245`，改前端即时生效；改 Go 代码由 wails3 热重载。`scripts\dev.ps1 -Check` 只做环境自检并打印版本。

## 首次登录 Telegram

启动后如果没有可用会话，界面会停在登录页，两条路：

**① 从 Telegram Desktop 导入（最快，推荐）**

1. 先在本机登录过 Telegram Desktop（官方客户端）。
2. 在登录页选「从 Telegram Desktop 导入」，客户端会读取桌面版 `tdata` 目录并复用会话，不用再收验证码。
3. 导入成功后直接进会话列表。

**② 手机号 + 验证码登录**

1. 在登录页填手机号（带国家码，如 `+8613800000000`）。
2. 点「发送验证码」，Telegram 会给官方客户端/短信发一条带验证码的消息。
3. 输入验证码；如果账号开了两步验证，再输入密码。
4. 成功后 session 落在本地数据目录，下次启动自动恢复。

注意事项：

- 用的是 Telegram Desktop 的公开应用凭证（2040），和 tdl 一致，不需要你申请 API ID。
- 验证码、密码只在内存里用于当次登录，不写日志、不进版本库。
- 如果你的网络需要代理，先看下面的 `TD_GUI_PROXY`。

## 本机只读查询接口（给 tgsearch / 追更脚本用）

`tgsearch.exe` 是在指定频道里按关键词搜消息、把命中和整组相册以 JSON 输出的小工具，给「视频追更管家」这类脚本用。

会话库 `session\kv.db` 是 bbolt，**独占文件锁**：下载器开着时，命令行工具打不开它。为此有两条路：

- **默认（快照兜底）**：`tgsearch` 发现库被占用，会连拷两次比 SHA-256、再全遍历校验，复制一份只读快照来用。下载器开着也能查，只是每次多花约 1 秒复制。
- **直连（推荐常开下载器的人）**：设置页打开「本机只读查询接口」，下载器会在 `127.0.0.1` 上起一个只读接口（端口随机），`tgsearch` 自动发现并直连。不复制库、不读别人的副本，日志写在数据目录的 `localapi.log`。

接口的边界是有意做小的：

- 只监听回环地址 `127.0.0.1`，不对局域网开放；
- 三个只读端点：`GET /v1/ping`、`POST /v1/search`、`POST /v1/batch`，没有任何发送、删除、下载、改设置的能力；
- 每个请求要带 token（本次启动随机生成，只写进 0600 的描述文件 `localapi.json`）；
- 并发上限 3，请求体上限 1 MB，每次调用都记一行日志。

`tgsearch` 的用法：

```powershell
# 单条：在频道里搜关键词
.\bin\tgsearch.exe -chat 't.me/xxx' -q "剧名" -limit 100 -out result.json

# 只要媒体（不限文本）
.\bin\tgsearch.exe -chat 't.me/xxx' -kind media -limit 200 -out result.json

# 批量：一次问好几部（进程内并发，只开一次会话库）
.\bin\tgsearch.exe -batch reqs.json -jobs 2 -out result.json

# 直连策略：auto（默认，能连就连）/ on（必须直连，连不上就报错）/ off（始终本地）
.\bin\tgsearch.exe -chat 't.me/xxx' -q "剧名" -direct=on

# 不指定频道：在账号能访问的全部会话里搜（等价于前端 chatId=0），每条命中自带所属会话
.\bin\tgsearch.exe -global -q "剧名" -limit 100 -out result.json

# 翻页：一次连翻 2 页；或拿上一份结果里的 nextCursor 接着往下翻
.\bin\tgsearch.exe -global -q "剧名" -kind media -limit 100 -pages 2 -out result.json
.\bin\tgsearch.exe -global -q "剧名" -kind media -limit 100 -cursor '1798314621|3472522363|channel|3835748' -out result2.json
```

`-pages` / `-cursor` 也适用于单频道（`-chat`）搜索。输出里多了 `pages`（这次实际翻了几页）和 `nextCursor`（下一页游标，空 = 到底）。只有「一页且不带游标」才走直连，翻页/续翻一律走本地会话库（下载器开着时是只读快照，`meta.status=PARTIAL_SUCCESS`），单页约 11–13 秒。**`-out` 是「证据包装」三段**（`# tgsearch-evidence v1` 头 / meta / payload），脚本别对整个文件 `json.load`，跳过 `#` 行后取 payload。

`-chat` 接受 `t.me/xxx`、`https://t.me/xxx`、`@name` 或数字 ID（PowerShell 里 `@name` 容易被吃成参数，建议用 `t.me/xxx`）。`-chat` 可以留空，或直接给 `-global`：这时走 `messages.searchGlobal`，在全部会话里搜，`hits[]` 的每一条都带 `chatId / chatTitle / chatUsername / chatKind`（顶层 `chatId=0`、`chatTitle=全部会话`），调用方据此决定从哪个会话下载。`-kind` 取 `all / media / photo / document`（实测全局搜索配 `document` 服务器不给结果，跨会话搜请用默认 `all` 或 `media`）。结果 JSON 的字段固定为 `chatId / chatTitle / query / kind / total / scanned / hasMore / pages / nextCursor / hits[]`（`pages`、`nextCursor` 是 2026-12-31 新增，旧字段不变），`hits[].album[]` 带相册里每个文件的 `id / kind / file / ext / size / duration / width / height / text`。

### 资源索引子命令：`-mode resources`（自 v0.3.0 起）

`-mode resources` 在本地建一份**资源索引库**（数据目录下的 `search_index.db`）：把频道消息喂进 SQLite，按内容身份（`doc:<documentID>`）跨源去重成资源，把文本清单抽成线索，并把每个来源的访问结论写回库里。它不碰交互式搜索的参数，只在索引库上工作。

```powershell
# 建库 / 升级（自动升到当前 schema，升级前留一份 search_index.pre-v3.<ts>.db 快照）
.\bin\tgsearch.exe -mode resources -action stats -db "%TEMP%\si\index.db"

# 采一轮（-source 单个 / -all 全部启用；必须同时给会话库目录）
.\bin\tgsearch.exe -mode resources -action crawl -source search:durov `
    -db "%TEMP%\si\index.db" -session-dir "%APPDATA%\TelegramDownloader\session"

# 看每个来源的访问结论（拿它证明结论真的落库了）
.\bin\tgsearch.exe -mode resources -action sources -db "%TEMP%\si\index.db"

# 关键词真搜索：只搜频道（可翻页）/ 频道+群组（可翻页）/ 续翻
.\bin\tgsearch.exe -mode resources -action search -query "短剧" -scope channels -pages 2 -limit 50
.\bin\tgsearch.exe -mode resources -action search -query "短剧" -scope all -pages 2
.\bin\tgsearch.exe -mode resources -action search -query "短剧" -scope all -cursor '1798651328|3882986033|channel|10328'

# 逐频道深挖（慢：请求数 = 频道数 × 页数，只在要把某个频道挖干净时用）
.\bin\tgsearch.exe -mode resources -action search -query "短剧" -scope all -per-channel -max-chats 12

# 历史遗留的 chat_id=0 回填（幂等，跑第二次输出 0/0）
.\bin\tgsearch.exe -mode resources -action repair
```

`-session-dir` 必须指向**含 `kv.db` 的目录**（通常是 `%APPDATA%\TelegramDownloader\session`）。指错一层不会悄悄新建空会话库，而是报 `SESSION_MISSING` 并以退出码 1 结束；库在但没有登录态报 `AUTH_REQUIRED`，两者都**不会发起任何网络请求**。

| 动作 | 作用 |
| --- | --- |
| `crawl` | 按采集内核跑一轮（`-source <id>` 或 `-all`）；单轮上限 20 页 / 2000 条，`stopped=page_limit` 时 `nextOffset` 指未采部分 |
| `probe` | 只读探针：解析 peer 读 1 条，不写资源，但会把访问结论写回来源 |
| `sources` | 列来源：`accessStatus / enabled / retryCount / nextRetryAt / lastErrorKind` |
| `candidates` | 列候选频道池（全部状态） |
| `add` / `confirm` / `reject` | 登记候选 / 晋升为来源 / 拒绝候选（邀请链接在 `add` 阶段就被拒） |
| `stats` | 各表行数 + unknown_text 统计 + kv.db 指纹（GUI 在跑时打 `locked`） |
| `search` | 关键词真搜索：`-scope channels`（`messages.searchGlobal(broadcasts_only=true)`，只搜频道）/ `joined` 与 `all`（`messages.searchGlobal` 不带 `broadcasts_only`，频道 + 超级群 + 普通群一起搜，私聊命中只当翻页锚点不入库）；两条腿都是**一次请求一页**、都支持官方游标翻页，`-cursor` 传上次输出里的 `nextCursor` 续翻（游标与 `-scope` 绑定，换范围要重新开始）；`-pages` 翻几页；`-per-channel` 打开逐频道 `messages.search` 深挖（慢，请求数 = 频道数 × 页数） |
| `repair` | 把历史遗留的 `resource_sources.chat_id = 0` / `indexed_messages.chat_id = 0` 按来源回填（只在来源 chat_id 非 0 时回填，幂等，写一行 `maintenance_log`） |
| `prune` | 清理被拒候选：默认 dry-run，带 `-confirm` 才真删并写审计 |
| `help` | 打动作清单 |

退出码（与旧的搜索模式共用一套，老调用方不受影响）：

| 码 | 含义 |
| --- | --- |
| 0 | 成功 |
| 1 | 一般失败：会话库缺失 / 无登录态，或 `SOURCE_STATUS_NOT_PERSISTED`（访问结论写不进库） |
| 2 | `kv.db` 被 GUI 独占（LOCKED） |
| 3 | 私有 / 需先在 GUI 加入（`join_required`） |
| 4 | 无效（频道没了、链接形态非法、邀请链接） |
| 5 | 解析不到（`unresolvable`，可重试） |

### 在客户端里看采集结果：资源发现页

采集落库之后，左侧菜单的「资源发现」页就是它的浏览面（只读本地 `search_index.db`，不联网）：

- **状态条**：上次采到哪一步（撞页数上限 / 已完成 / 正在采集）、上次写入时间、资源数 / 剧集数 / 来源数。多个来源处在不同阶段时逐条列出来（例如「待续 42414」= 那个源还有 4 万多条没采），不会用一个聚合值糊过去。
- **三个 tab**：
  - 剧集：同一部剧只出现一次（跨源合并），可按「最近活跃 / 文件数 / 集数」排序，搜剧名是下推到 SQL 的查询，不是前端全量过滤；
  - 图片：网格 + 缩略图懒加载，点开可缩放 / 拖动 / Esc 关闭；
  - 线索：被判定为「文本清单」的消息，正文与其中的链接在同一块里（链接始终可见，只有正文超过 6 行才折叠），点链接**在 Telegram 里跳到那条消息**而不是开浏览器；卡片上「取回 N 条链接」会把清单里的 `t.me` 链接逐条取回成真实资源（见下条）。
- **详情**：集列表按「批次 + 集号」排序（跨批次重号的推测集不会串成 1,1,2,2）；行内可「播放」（复用片库那套边下边播浮层，不用先下载）或「下载本集」；底部一键入队没下载的集。文件状态四态（未下载 / 排队中 / 下载中 / 已下载）与「已在片库」是两件事，分开显示。集号是推测出来的会打「推测」角标，**不计入「共 N 集」，也不参与缺集判断**。
- **库版本旧**：页面会给「升级索引」按钮（GUI **不会**自动迁移）。升级前自动备份成 `search_index.pre-v4.<时间戳>.db`，在一个写事务里完成；采集进行中抢不到写锁会提示稍后重试，库不会被写坏。
- **在线搜索**：搜索框右边的范围下拉 + 按钮会真的发 Telegram 请求（不是拿已采数据再过滤）。下拉「频道搜索」走 `messages.searchGlobal`（`broadcasts_only`），「含已加入会话」走同一个接口但连群组一起搜；两档都是**一页一个请求**，实测都在 3 秒内返回（早期「逐个会话补搜」的实现要 80 秒以上，已换成这条快路，逐频道深挖留在命令行 `-per-channel`）。还有下一页时按钮变成「继续翻页」（带官方游标，游标与范围严格绑定，换范围会重新从第一页开始），到底了自动变回「在线搜索」并提示「已到最后一页」。结果写进同一份索引库，与命令行的 `-action search` 是同一个内核；同一关键词重复搜「新增资源 0」是幂等的结果，不是搜索失败。
- **关键词匹配口径**（v0.3.5 起）：搜索框的过滤按「原样子串 + 折叠标点后子串」两条腿匹配。库里的剧名保留原始写法（例如 `橙•琼明神女录`、`某剧 #黄果短剧`），你手打 `橙琼明神女录`（不带间隔号）也能搜到；折叠时只去掉标点与空白、并统一大小写，汉字/字母/数字不动，所以不会把无关的剧也捞出来。关键词全由标点组成时退回原文匹配，不会返回整库。
- **线索 → 资源**（v0.4.0 起）：线索是频道里的「文本清单」消息，原先只存文案与链接给人看，所以「线索几十条、剧集只有一个」。现在线索卡上的「取回 N 条链接」会逐条解析链接并取回对应消息，**只收频道消息**，按频道分组成一页写进索引库（来源 + 资源 + 剧集）；非频道 / 已删除 / 无权限的链接逐条进失败明细并给原因，取不回来的不会造资源、也不会算成成功。这一步要发真实请求，几十条链接通常跑几十秒，期间卡片显示进度。
- **点链接跳转**（v0.4.0 起）：线索卡里的链接点下去是唤起 Telegram 客户端并跳到那条消息（公开频道 `tg://resolve`、私有频道 `tg://privatepost`），不再默认开浏览器；只有唤不起客户端时才退回浏览器，并明确提示「没能唤起 Telegram 客户端（可能未安装），已改用浏览器打开」。
- **库还是空的**：页面给一条可复制的采集命令，跑完点「刷新状态」即可。

`search_index.db` 与 `session\kv.db` 是两份独立的库，采集不写登录态；采集进程要读 `kv.db`，客户端开着时 `tgsearch` 会走只读快照，不必特意退出。

## 数据目录与备份

默认在 `%APPDATA%\TelegramDownloader`：

```
session\kv.db     bbolt：Telegram session、peers 缓存、设置
history.db        SQLite（WAL）：下载历史、断点、片库索引
search_index.db   SQLite（WAL）：资源发现索引（采集落库的剧集/图片/线索；版本旧时升级会先留 pre-v4 备份）
localapi.json     只读接口描述（开启时才有；含端口与 token，0600）
localapi.log      只读接口调用日志（超过 2 MB 滚成 .1）
```

备份：

- **想保留登录**：退出客户端后整体复制 `session\` 目录即可（`kv.db` 关掉后是一个普通文件）。
- **想把下载记录/断点也带走**：连 `history.db`（以及可能存在的 `history.db-wal`、`history.db-shm`）一起复制；最好在退出客户端后再拷，避免拷到一半的 WAL。
- **采集结果**：`search_index.db` 可单独复制（连同 `-wal`），丢了不影响登录和下载记录，只是要重新采。

可以用环境变量改位置（列表见下）。清空重来就是删掉整个数据目录，代价是重新登录、丢历史和断点；**下载好的文件不会被删**。

## 常见问题

**Q：下载速度比浏览器/官方客户端慢？**
受线路影响，Telegram 的实际带宽常远低于本机带宽；客户端默认不限速、分片大小与 tdl 一致。想确认是不是自己设了限速，去设置页看「全局限速」是否为 0。

**Q：提示「会话库被占用」/ 打不开会话库？**
同一个数据目录同时只能被一个进程持有 bbolt 锁。命令行工具（`tgsearch`）跑着时，客户端启动会重试等待；反过来客户端开着时，`tgsearch` 会走只读快照或直连（见上文）。真觉得别扭，就把「本机只读查询接口」打开。

**Q：重启后任务变多了 / 合并成一条？**
不会。断点以「任务 + 消息」为键，重启按任务还原，同一频道里分别下的文件不会并成一张卡。若看到「已暂停」卡，那是上次没下完的文件，点「全部继续」接着下即可。

**Q：下载的文件名是一串日期/数字？**
命名规则是「有上传原名用原名 → 否则用文案首行 → 再否则 `video_<消息ID>`」，不会用下载日期。历史遗留的数字名文件不会自动改名，可在「链接与导出」页用批量改名整理。

**Q：「清理已结束」会把暂停的任务删掉吗？**
不会，只清已经结束（完成/取消）的记录。暂停中的任务是未完成状态，不在清理范围。

**Q：想换下载目录 / 每次下载都弹文件管理器？**
设置页可以改默认下载目录；批量下载按设置里的目录落盘，不再逐个弹窗。单条「另存为」才会弹一次。

**Q：需要代理怎么办？**
设环境变量后启动，例如 `set TD_GUI_PROXY=socks5://127.0.0.1:7890`，或用 `TD_GUI_PROXY=http://127.0.0.1:7891`。

**Q：删掉消息会连带对方副本吗？**
会。删除走 Telegram 的「为双方删除」，弹窗里写明了不可恢复，所以每次都会先确认。

### 环境变量

| 变量 | 用途 |
| --- | --- |
| `TD_GUI_DATA_DIR` | 覆盖应用数据目录 |
| `TD_GUI_DOWNLOAD_DIR` | 覆盖默认下载目录 |
| `TD_GUI_PROXY` | Telegram 代理，如 `socks5://127.0.0.1:7890` |
| `TD_GUI_THREADS` | 单文件分片并发数，1–32 |
| `TD_GUI_POOL_SIZE` | DC 连接池大小，1–64 |
| `TD_GUI_LIMIT` | 同时下载文件数，1–32 |
| `TD_GUI_APP_ID` / `TD_GUI_APP_HASH` | 可选的 Telegram API 凭据覆盖 |

## 目录结构

```
main.go              Wails 入口，装配服务
internal/service     暴露给前端的服务（会话、消息、下载、导出、设置、播放、治理…）
internal/download    下载管理器：任务、并发、断点、命名、历史落库
internal/telegram    tdl client 封装：登录、拉会话/消息、搜索、取媒体
internal/localapi    进程内只读查询接口（给 tgsearch 直连）
internal/store       SQLite（历史/断点/索引）与 bbolt（session + 设置）
cmd/tgsearch         命令行搜索工具（给追更脚本）；对外契约由 internal/contract + schemacheck -check-contract 钉住
frontend/            React + TypeScript 界面
docs/                每个 Phase 的改动说明与真机验证记录
docs/SKILL.md        给 Agent 用的技能文档（怎么用它、怎么改它、护栏、tgsearch 参数）
docs/skill/          SKILL.md 的深读材料（架构、踩坑清单、构建与验证配方）
scripts/             build.ps1 / dev.ps1 / release-check.ps1（发版门禁）
```

> 用 Agent（豆包/Claude 等）来操作或改造这个项目时，把 [docs/SKILL.md](docs/SKILL.md) 交给它即可：里面的路径都是「默认值 + 可覆盖」，换机器只改路径不改流程。

## 开发

```powershell
go build ./...                                             # 编译后端
go test ./internal/download/ ./internal/store/ ./internal/telegram/ ./internal/localapi/
cd frontend; npx tsc --noEmit; cd ..                       # 前端类型检查
wails3 generate bindings -clean -ts -i                     # 改了 Go 服务签名后重生成绑定
wails3 task build                                          # 打包 exe
```

## 说明与边界

- 下载先写 `.tmp`，长度校验通过才改成最终文件名。
- 本客户端只做「下载 + 播放 + 整理」，不做云盘、转码、多账号同时在线；也不要拿它去抓没有权限的内容。
- 已知局限：只验证 Windows；界面没有托盘常驻；跨平台构建任务存在但未测。

## 版本与许可

- 版本：`v0.4.0`（`internal/version/version.go` 与 git tag 同步维护）。
- 许可：[AGPL-3.0](LICENSE)。第三方组件与许可见 [THIRD-PARTY-NOTICES.md](THIRD-PARTY-NOTICES.md)。
