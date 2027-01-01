---
name: telegram-downloader-tool
description: 使用与维护 Telegram 桌面下载器（Wails3 + React/TS + Go + tdl/core，单窗口浏览会话与搜索、按会话或 t.me 链接或 JSON 下载、断点续传与暂停继续、消息导出、转发上传、内置播放）。当用户要启动或操作这个下载器下载 Telegram 媒体、排查下载失败/续传丢失/任务卡合并/清理误删/速度不准等问题，或继续开发、打包、验证这个客户端时使用。
---

# Telegram 下载器（Wails3 + React + Go）

## 工具定位

Windows 桌面客户端，给 `tdl` 补一个微信式的单窗口界面：登录或导入 Telegram Desktop 会话 → 浏览会话与消息 → 勾选或贴链接 → 由 tdl core 真实下载，进度与速度来自下载回调 → 落 SQLite 历史，未完成落断点。工程跑在本机，不是云端服务。

## 环境与默认路径（都是默认值，都可以覆盖）

下表是开发机上的默认值。换一台机器时**只改路径，不改流程**；带 `$` 的地方在下面命令里是变量。

| 项 | 默认值 | 怎么覆盖 |
| --- | --- | --- |
| 工程根 `$REPO` | `D:\tools\telegram-downloader` | `git clone https://github.com/AsherHuangDong/telegram-downloader.git` 到任意目录，把 `$REPO` 换成实际路径 |
| Go 工具链 `$GO` | `D:\tools\_toolchain\go-1.26.12` | `scripts\build.ps1 -GoRoot <路径>`；或先 `$env:GOROOT` 指过去；或 PATH 里已有 `go`（需 **Go 1.26+**） |
| Wails CLI | `%USERPROFILE%\go\bin\wails3.exe` | 缺就 `go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0`（`build.ps1` 会自动装）；**不在默认 PATH，要手动加** |
| Node | `C:\Program Files\nodejs` | 任意 **Node 20+**，PATH 里能 `npx` 即可 |
| 数据目录 | `%APPDATA%\TelegramDownloader` | 环境变量 `TD_GUI_DATA_DIR`（`session\kv.db` bbolt、`history.db` SQLite、`localapi.json`、`localapi.log`） |
| 下载目录 | `%USERPROFILE%\Downloads\Telegram Desktop` | 设置页「下载目录」，或 `TD_GUI_DOWNLOAD_DIR` |
| 成品 | `$REPO\bin\telegram-downloader.exe` | `wails3 task build` / `scripts\build.ps1` 产出；版本号只在 `internal/version/version.go` 维护，与 git tag / Release 对齐（当前 `v0.3.4`；`-check-contract` 契约门禁自 0.3.1 起） |
| 对照工具（可选） | `C:\tdl\tdl.exe`（tdl v0.20.4） | 任意 tdl 二进制；没有就不做速度对照，不影响主流程 |

对外文档是 `README.md`（三种跑法）。`.ps1` 必须存成 **UTF-8 with BOM**，否则 PowerShell 5.1 按 GBK 读会把中文写坏。

**新克隆不能直接 `go build`**：`.gitignore` 挡掉了 `frontend/dist`，而 `main.go` 用 `//go:embed all:frontend/dist`，裸跑 `go build ./...` 会报 `main.go:29:12: pattern all:frontend/dist: no matching files found`。顺序必须是先 `pwsh -File scripts\build.ps1`（npm install + vite build + wails3 build，产出 `bin\telegram-downloader.exe` 与 `.sha256`），之后 `go build` 才通（2026-12-29 实测：裸 build 失败 → build.ps1 出 51,261,440 B → `go build ./...` 退出 0）。

发版：`scripts\build.ps1` 会打印 SHA-256 并写 `bin\telegram-downloader.exe.sha256`；Release 挂 exe + `.sha256`，**不要把 exe 提交进 git**。上传 51 MB 的 exe 到 `uploads.github.com` 时不限速会 `curl: (55) Send failure: Connection was reset`、`Invoke-RestMethod` 报 `Error while copying content to a stream`——加 `--limit-rate 1500k` 用 curl 上传即可成功（小文件不限速没问题）。

## 用法：让它干活

1. **启动**：`Start-Process "$REPO\bin\telegram-downloader.exe"`。单实例，重复启动会顶到前台。
2. **首次登录**：登录页「导入 Telegram Desktop」或手机号 + 验证码 + 两步验证。登录态存 `session\kv.db`，之后免登录。
3. **按会话下载**：会话页选会话 → 消息页勾选文件 → 「下载勾选的 N 个」落到页面顶部目录；单条行内「下载」弹系统另存为，可当场改目录和文件名。
4. **按链接下载**：链接与导出页 → 粘贴 `t.me/name/123`、`t.me/c/<id>/123`（支持 `?thread=` / `?comment=`，整段聊天记录粘进去会自动挑出链接）→ 预览 → 勾选 → 下载；可开「整组下载相册」。
5. **从 JSON 下载**：同页 JSON 分页，导入官方客户端导出或本应用导出的 JSON。
6. **暂停/继续**：任务页「全部暂停」「全部继续」；单任务有暂停/继续/取消。重启后未完成任务自动还原成「已暂停」卡，点继续接着下。
7. **片库直接看**：片库页搜到的媒体不用先下载——视频/音频点行内「播放」或缩略图，浮层里边下边播（有 alt 清晰度可切）；图片点「预览」看原图，可滚轮缩放、双击放大、拖动、Esc 关闭；浮层头「‹ 上一个 / 下一个 ›」沿当前列表顺序翻。纯文件（zip/pdf/mkv 等）只给「下载」。这条链路走 `PlayerService.Open(chatID, messageID)`（`internal/service/player.go`），前端浮层在 `frontend/src/components/MediaViewer.tsx`。
8. **确认真的下好了**：看下载目录里有没有最终文件（`.tmp` 表示未完成），再看历史页或 `history.db`（读法与排障配方见 [skill/build-and-verify.md](skill/build-and-verify.md)）。

> 桌面 GUI 自动化在本机历史上不可用（`listApps`/`listWindows` 超时、主桌面授权超时）。需要点击的步骤交给用户；Agent 负责构建、数据层验证、日志与库分析。

## 用法：改它

1. **构建链**（PowerShell；`&&`/`||` 在 5.1 下不可用）：

> **`frontend/dist` 不在仓库里**（`.gitignore` 挡掉），而 `main.go` 有 `//go:embed all:frontend/dist`。**新 clone 直接 `go build` 一定失败**（`pattern all:frontend/dist: no matching files found`）。先跑 `scripts\build.ps1`（或 `npm --prefix frontend ci; npm --prefix frontend run build`）生成前端产物，之后再 `go build` / `wails3 task build` 都能过。

```powershell
$REPO = 'D:\tools\telegram-downloader'      # 换成你的 clone 路径
$GO   = 'D:\tools\_toolchain\go-1.26.12'    # 换成你的 Go 根目录；PATH 里有 go 也可省略
$env:GOROOT = $GO
$env:PATH = "$GO\bin;C:\Program Files\nodejs;$env:USERPROFILE\go\bin;" + $env:PATH
$env:GOTOOLCHAIN = 'local'
cd $REPO
go build ./...
wails3 generate bindings -clean -ts -i   # 仅 Go 服务签名/模型变化后需要
wails3 task build                        # 产出 bin\telegram-downloader.exe
cd frontend; npx tsc --noEmit; cd ..
go test ./internal/download/ ./internal/store/ ./internal/telegram/ ./internal/localapi/ ./internal/service/
```

也可以一条命令走 `scripts\build.ps1`（自动找 Go、装 wails3、算 SHA-256，`-Run` 直接起窗、`-Check` 只自检）。

`wails3 task build` 末尾会 `Remove-item *.syso`，退出码偶尔为 1——以 exe 时间戳判断成败，别被退出码误导。改前端样式时 `frontend/index.html` 里 `style.css?v=N` 要递增，否则 WebView 用旧缓存。

2. **写 Go 文件禁用 shell 重定向**：不要用 `Set-Content`/`Out-File`/字符串 `-replace` 改 Go 源码（会把中文写坏、破坏 `\n`、加 BOM，报 `expected 'package', found 'import'`）。只用 Read/Edit/Write，改完跑 `gofmt -l -w`。

3. **改完必须**：`go build ./...`、相关包 `go test`、`npx tsc --noEmit`、重建 exe、重启客户端。新行为补单测，优先覆盖断点、状态迁移、清理这类语义。

4. **真机验证走沙箱**：用 `TD_GUI_DATA_DIR` / `TD_GUI_DOWNLOAD_DIR` 指向临时目录，复制一份 `session\kv.db`，起任务后 `os.Exit(0)` 模拟强杀，再启动看还原结果。模板见 [skill/build-and-verify.md](skill/build-and-verify.md)。

## 护栏（踩过的坑，勿回退）

- **断点开工即落库**：建 `.tmp` 后立刻写 `bytes=0` 的断点，否则「没拿到字节就关掉」会让任务凭空消失。
- **0 字节语义**：失败/暂停/被杀 → 保留 `.tmp` 与记录；用户取消 → 两者都删。
- **进度只增不减**：`SavePartial` upsert 用 `MAX(旧, 新)`，只有 `size` 变了才允许归零。
- **任务按 TaskID 分组还原**：`RestoreResumable` 按 `TaskID`（老断点退回 `legacy|chatID|dir`）分组，同一频道分开下的文件不能合并成一张卡；还原 ID 为 `resume-<shortHash(TaskID)>`。
- **「清理已结束」只删终态**：completed/failed/canceled；running/pending/**paused** 一律保留，同时清掉被删任务残留的断点与 `.tmp`。
- **落盘路径**：单条下载弹另存为（`ItemSpec.TargetPath`，覆盖会话子目录与命名模板）；批量下载直接落页面目录，**不要**一次弹一堆系统窗口。
- **速度与进度单一来源**：一个任务一行、一条进度条，速度用真实回调算，不要两套数字打架。
- **命名**：有真实文件名用原名 → 否则文案首行 → 再否则 `video_<msgID>`；**禁止日期命名**。重下同名文件先清无主 0 字节 `.tmp`，避免被逼成 `xxx (1).mp4`。
- **失败重试原地进行**：不新建任务卡；「全部继续」= 继续所有未完成的（含失败）。
- **列表续页不能只靠 `scroll` 事件**：用户贴着底部、这页又没把列表撑高时，`scrollTop` 不变、浏览器不再发 scroll 事件，会卡成「人在底部却没人触发加载」。做法是盯列表末尾的哨兵（`markerRef`，在可视区 320px 内就续页），滚动只是补充触发；续页统一走 `loadMore()`，用 `inflight`/`loadingRef` 挡并发、`hasMoreRef`/`cursorRef` 给最新游标。刹车口径按「本页新增条目数」（`seenKeys` 去重），连续 3 页 0 新增才停，用户再滚一次清零重来。
- **片库第一页扫 2 批服务端结果**（`ROUNDS_FIRST=2`）：`media` 过滤器服务端没有等价物，只能扫 100 条原始消息再本地筛，1 批只出 25 条左右、2 批约 1.1s 能凑满一页 60 条。
- **进入会话即已读**：`ChatListPage` 盯 `activeId` 变化，先本地把徽标清 0，再 `chats.markRead(chatId)`（后端 `Client.MarkRead` → `readPeerHistory`，频道走 `channels.readHistory`）。同一会话只发一次，失败不回滚。新增「点开就算已读」的入口时要走 `activeId` 这条路，不要各页面自己发。
- **左栏头部别再写死宽度**：搜索框是 `flex: 1 1 auto; min-width: 0` 的胶囊 + 34×34 图标按钮（「全部已读」）。旧规则 `flex: 0 0 300px` 会把按钮挤成竖排文字；一次性提示走浮层 `.chat-toast`，别用 `alert` 块插进列表。
- **左栏搜索不许重拉会话列表**：`ChatListPage` 里 base（无搜索的会话列表）与 found（名称匹配）是两份数组，base 进页面只拉一次；搜索只写 found，清空搜索直接把内存里的 base 显示回去（并把 `scrollTop` 放回原位）。别再共用一个数组——共用就必然在搜索/清空时整列重建，列表会闪、位置会丢。
- **搜索续页要去重 + 有刹车**：全局搜索的 `append` 必须按 `chatId-messageId` 去重（`hitsSeen`）、连续 3 页 0 新增就停掉自动续页（`zeroGain`，手动「下一页」清零继续）；游标放 `cursorRef` 而不是 state，连续 scroll 事件读 state 会用到旧游标、把同一页追加两遍。会话列表追加同理（`type-id`）。
- **全局搜索游标的 rate 用「最后一条命中的日期」**：`nextRateFor(lastDate, sliceNextRate)`。用整批的 `slice.next_rate` 去配「最后一条命中的 peer+id」会互相矛盾，实测关键词「金鳞」翻到第 3 页就返回空页、搜索停在 50 条。**rate 不能传 0**——那样服务端会从第一条重新开始（等于刷第一页）。
- **片库搜索必须带相册**：`ChatService.SearchMessages` 的 `noAlbum` 在片库页要传 `false`。服务端搜索只命中相册里带文字的那条，不补 `getHistory` 的话「一条消息多个文件」只剩第一个（`hit.album` 为空，前端 `hitsToEntries` 无处展开）。`attachAlbums` 是 8 路并发、最多 30 组、4s 预算；不要改回串行（实测 12 组串行 4.18s，8 路 2.07s）。
- `session\kv.db`、`history.db` 绝不进版本库（`.gitignore` 已挡 `*.db`、`session/`）。

## 会话库互斥与两条查询路径（Phase51 起）

`session\kv.db` 是 bbolt，**独占文件锁**。下载器开着时命令行工具打不开它，历史上有两套做法，现在两条都在：

1. **快照兜底（默认可用，不用开任何开关）**：`bin\tgsearch.exe` 先 `store.OpenKVWithTimeout(..., 250ms)` 短探锁；失败且属锁超时（文案含 `open bolt` + `timeout`）才复制快照：
   - 每轮**连拷两次比 SHA-256**（间隔 120ms、最多 3 hop），两次字节一致才认为「这瞬间源库没在写」；
   - 打开副本后跑 `store.KV.Verify()` 全遍历（bucket 缺失即报错），用 `recover` 接住 bbolt panic；
   - 不通过就重拷，退避 `150ms×attempt`，最多 4 轮；副本在临时目录、结束 `os.RemoveAll`，**对原库零写入**；
   - stderr 打一行「会话库被其它进程占用，改用只读快照继续（N 个键，无需关闭下载器）」。
   - 单拷一次是不够的：bbolt 的 meta 提交与页落盘不原子，拷到一半源库提交，副本 meta 会指向未落盘页（打开即炸，或结构完整但读某个 key 才炸）。
2. **直连（Phase52，默认关闭）**：设置页「本机只读查询接口（给 tgsearch 用）」打开后，下载器进程内起 `127.0.0.1` 只读接口，`tgsearch -direct=auto` 自动发现并优先直连，不复制库。边界与实现见下节。

`-direct` 三档：`auto`（默认，能连就连，失败回落快照）/ `on`（必须直连，连不上报错 rc=1，排查用）/ `off`（始终本地）。默认状态（没开接口）时 auto **不打印**提示，避免刷追更日志；描述文件存在但连不上才提示。

## 只读查询接口（internal/localapi）

- 发现方式：启动时把 `{port, token, pid, version, startedAt, readOnly}` 写到 `<数据目录>\localapi.json`（0600，Windows 不体现权限位），停止时删除；`tgsearch` 用 `localapi.ReadDesc()` 读它，读不到走快照。
- 端点只有三个，全部只读：`GET /v1/ping`、`POST /v1/search`、`POST /v1/batch`（单次最多 50 条）。请求体字段 `{chat,q,kind,limit}`，返回字段与 tgsearch 完全一致（`chatId/chatTitle/query/kind/total/scanned/hasMore/hits[{id,text,date,groupedId,album[]}]`）。
- 安全：只绑 `127.0.0.1`，校验来源回环 + `X-TD-Token`（`subtle.ConstantTimeCompare`，token 每次启动随机 24 字节 hex），并发上限 3，请求体上限 1 MB，每次调用写 `<数据目录>\localapi.log`（超 2 MB 滚成 `.1`），拒绝也记一行。
- 开关：`store.Settings.LocalAPI *bool`（缺省 = 关闭）；`SettingsService` 保存后调 `LocalAPIHook.Apply` 立即启停；`main` 里构造后要 `settingsService.Reapply()`，否则上次开着的人重启不会自动起。
- 排障：接口起不来去看 `localapi.log`（现在启动失败也写一行）；`localapi.json` 残留但 ping 不通，tgsearch 会报「只读接口不通」并回落快照。进程被强杀时 `localapi.json` 会残留（`Stop()` 没跑到），下一次以关闭状态启动会删掉它并记一行「只读接口已关闭」。
- 单测：`go test ./internal/localapi/` 用 stub Searcher 覆盖鉴权、payload 形状、批量、描述文件生命周期，不碰网络。

## 破坏性操作与口径（Phase51）

- **删除消息**：走「为双方删除」，必须先弹确认（写明不可恢复、会删对方副本）；删除按钮与「回复」之间有分隔线 + `msg-action-danger` 红字，防误点。
- **本页全选**：先弹确认「将选中 N 个文件（共 X），选中只是打勾，还要点开始下载才入队」；已全选时再点是取消。
- **整会话下载**：`.batch-confirm` 文案写「将影响 N 个文件，共 X」，确认后才入队。
- **全部已读**：`internal/telegram/read.go` 的 `MarkAllRead` 逐会话 `channels.readHistory` / `messages.readHistory`（MaxID 0），`messages.getDialogs` 100/批手动分页、每 20 个让 250ms、遇 FLOOD 立即停并如实返回；服务端**没有**一键接口。这条会真清零未读，属于外部副作用——交付时让用户自己点一次，不要代点。

## tgsearch 参数与限制

| 参数 | 含义 |
| --- | --- |
| `-chat` | `t.me/xxx`、`https://t.me/xxx`、`@name`、数字 ID；PowerShell 里 `@name` 容易被吃成参数，建议用 `t.me/xxx` |
| `-q` | 关键词；空表示不按文本过滤（配 `-kind media` 用） |
| `-kind` | `all` / `media` / `photo` / `document` |
| `-limit` | 命中上限（最大 100） |
| `-timeout` | 超时秒数（默认 150） |
| `-out` | 结果 JSON 路径；留空打标准输出 |
| `-batch` | 批量请求 JSON（`[{"chat","q","kind","limit"}]`），走批量模式 |
| `-jobs` | 批量并发 1–5（进程内并发；**不要**并起多个进程抢 bbolt） |
| `-direct` | `auto`（默认）/ `on` / `off` |
| `-global` | 不指定会话：在账号能访问的全部会话里搜（`messages.searchGlobal`）。`-chat` 留空或给 `0` 也等价于此 |
| `-pages` | 翻几页：旧模式默认 1，`-mode resources -action search` 默认 2，上限 10。`>1` 或带 `-cursor` 时不走直连，整条走本地会话库（下载器开着→只读快照） |
| `-cursor` | 续翻游标，抄上次输出的 `nextCursor`。四段 `rate\|peerId\|peerKind\|offsetId`（全局）或 `0\|chatId\|chat\|offsetId`（会话内），同一个 flag 两模式共用 |
| `-stale-after` | 会话库最后写入距今超过 N 秒就标 `DATA_STALE`；`0`（默认）不判定。过期不阻断结果，只写在 `meta.status` 里 |

限制：批量模式服务端单次最多 50 条（tgsearch 会自动分片拼接）；结果里 `kind` 原样回填，`media` 是本地筛（服务端只有 photo/document 过滤器）；下载器没开接口时自动回落快照，每次多约 1 秒。**全局搜索**（`-global` / 空 `-chat`）时顶层 `chatId=0`、`chatTitle=全部会话`，`hits[]` 每条都带 `chatId/chatTitle/chatUsername/chatKind`，调用方按会话分桶自己挑；实测全局配 `-kind document` 服务器不给结果（`scanned=0`），跨会话搜一律用默认 `all` 或 `media`。

## 旧模式翻页（2026-12-31）

旧模式（`-global` / `-chat` 单条搜索）的 `-out` 正文多两个字段，**旧字段一个没动**：
`pages`（这次实际翻了几页）、`nextCursor`（下一页游标，空串 = 到底了）。

```powershell
# 首批：翻 2 页
bin\tgsearch.exe -global -q "双生" -kind media -limit 100 -pages 2 -out a.json
# 续翻：游标抄上一份结果的 nextCursor
bin\tgsearch.exe -global -q "双生" -kind media -limit 100 -cursor '1798314621|3472522363|channel|3835748' -out b.json
```

- **只有 `pages<=1 && cursor==""` 才走直连**：下载器进程内的只读接口没有翻页游标，`-pages>1` 或带 `-cursor` 一律走本地会话库（下载器开着就只读快照，`meta.status` 落 `PARTIAL_SUCCESS`，每条请求比直连多约 1 秒）。不带新 flag 时行为与改动前一致：直连、一页。
- **游标是四段**：全局 `rate|peerId|peerKind|offsetId`（`telegram.FormatSearchCursor`）；会话内 `0|chatId|chat|offsetId`。解析走 `telegram.ParseSearchCursor`，坏串/拿全局游标当会话内游标用都**不报错**，只写 stderr 告警并从最新开始——追更脚本宁可多拿一页，也别因为游标脏而整条失败。
- **跨页按「会话 + 消息 ID」去重**（`cmd/tgsearch/searchpages.go`）：服务端在页边界会重复吐同一条，实测两批之间只重叠 1 条。
- **第 1 页失败 → 整单失败；第 2 页起失败 → 只写 stderr、已拿到的照常返回**（`pagedSearch.softErr`）。追更那种「先看第一页，认不出再往下」的用法不能被后续页拖死。
- **`hasMore` 与 `nextCursor` 自洽**：到底了 `nextCursor` 一定给空串；服务端说还有却没给游标（peer/offset 全 0、oldestId=0）时按「翻不下去了」处理，`hasMore` 置 false 并把游标清空——留着 true 会让调用方拿同一个空游标反复空转。
- **正文校验里这两个字段是可选**（`internal/evidence/body.go`）：直连路径的正文没有它们，定必填会把所有直连快照判成 `VALIDATION_FAILED`；一旦出现就验类型（`pages` 整数 ≥1、`nextCursor` 字符串）与 `hasMore` 的一致性。
- **`-out` 是「证据包装」三段**：`# tgsearch-evidence v1` 头 / meta 一段 / payload 一段。调用方**不要** `json.load` 整个文件（会整段解析失败、被当成空结果），跳过 `#` 行后从 payload 那段解析（OMIYRA 侧是 `_tg_read_out()`，别再改回裸 `read_json`）。
- 实测（`PARTIAL_SUCCESS`，下载器开着走只读快照）：`-global -q 双生 -kind media -limit 100 -pages 2` → 39 条 / scanned 2400 / total 11529 / `nextCursor=1798314621|3472522363|channel|3835748`；带该游标再跑一页 → 50 条，与上批仅重叠 1 条。
- 单测全在本机假 fetch 上跑（不触网）：`cmd/tgsearch/searchpages_test.go`（去重、软失败、首败、游标往返与拒收、无游标停）、`internal/evidence/body_pages_test.go`（类型与自洽）。

## 读取元信息与状态码（Session Read Stability v1，2026-12-30）

每次搜索的结果 JSON 多一个 `meta`（批量模式每条 item 各带一份），原有字段一个没动：

```json
"meta": {
  "readMode": "local",          // direct / local / snapshot
  "databaseLocked": false,
  "snapshotCreatedAt": "2026-12-30T15:07:31Z",  // 仅 snapshot 模式有
  "sourceDbMtime": "2026-12-29T14:01:19Z",
  "dataAgeSeconds": 90372,
  "readAt": "2026-12-30T15:07:31Z",
  "status": "SUCCESS",
  "errorCode": null,
  "warnings": []
}
```

- 三个时间分开记：`snapshotCreatedAt` 只说明快照何时生成，`sourceDbMtime` 才是数据最后一次被写的时间，`readAt` 是本次读取时刻。**不要把 snapshotCreatedAt 当数据新鲜度**。
- `status` 取值：`SUCCESS` / `PARTIAL_SUCCESS`（快照兜底）/ `DATA_STALE`（超过 `-stale-after`）/ `RESOURCE_LOCKED` / `RESOURCE_MISSING` / `VALIDATION_FAILED` / `UNKNOWN_ERROR`；非成功态时 `errorCode` 与 `status` 同值。
- 失败仍走 rc=1，但 stderr 带机读前缀：`[tgsearch] 失败: error_code=RESOURCE_LOCKED …`，调用方据此决定要不要重试。
- 会话库被占**必定秒级返回**：`open bolt` 只用 250ms 短探，占着就转快照；连读都不允许（对方 `FileShare.None`）则立刻报 `RESOURCE_LOCKED`，不等锁。
- 快照路径对原库零写入（单测按 SHA-256 比对）；`local` 模式是正常连接，Telegram 会写 session 状态，属既有的预期行为。

## 状态码单一来源与正文深校验（Phase62，2026-12-31）

- **状态码只在一处定义**：字符串字面量只在 `internal/evidence/status.go`；`cmd/tgsearch` 用 `evidence.Status*` 别名，`cmd/schemacheck` 调 `StatusCodes()/ReadModes()/MetaRequiredFields()`。**不要再从 markdown 表格里正则抽枚举**——抽不到会静默变成空集合，自查程序照样打印「通过」。
- **文档表格由代码生成**：改定义后 `go run ./cmd/schemacheck -print-tables` 重新生成表格；`go run ./cmd/schemacheck -check-docs` 逐格比对（不一致 rc=1）。文档改了但没同步代码，会当场失败而不是悄悄失效。
- **正文要深校验，不只是「JSON 合法」**：`internal/evidence/body.go` 的 `ValidateBody` 逐项验——`chatId/chatTitle/query/kind/total/scanned/hasMore/hits/meta` 的类型与必填、每条 hit 的 `id/text/date/groupedId/album`、album 里每条媒体的类型；整数字段写成字符串或小数一律判错。多页合并的 `pages`/`nextCursor` 是**可选**字段（直连正文没有），出现则验类型与 `hasMore` 自洽，见「旧模式翻页」一节。
- **头区与正文交叉对齐**：正文 `meta.status` 必须等于头区 `status`；成功态 `errorCode` 必须为 `null`，非成功态必须与 `status` 同值。两处不一致判 `VALIDATION_FAILED`，不许「头区写失败、正文写成功」被当成功。
- **计数口径用 eff 而不是 len(hits)**：相册展开会补出成员（Phase55 的正当行为），先扣掉 `albumExtra = Σ(len(album)-1)`，再判 `total>0 ⇒ eff≤total`、`len(hits)>0 ⇒ scanned>0`、`hasMore ⇒ total==0 或 eff<total`。直接比 `len(hits)` 会把正常相册整组判成矛盾。
- 深校验不过一律 `VALIDATION_FAILED`，`ReadSnapshot` 绝不会返回 `SUCCESS`。

## UI 与功能自查（Phase63，2026-12-31）

- **错误一律「文案 + 码 + 详情」**：后端把分类码挂到 `Task.ErrorCode`，单文件失败挂 `FileProgress.Code`，任务级码沿用「第一个失败文件的码」（批量全失败时别只留一句文案）。前端统一用 `components/ErrorAlert.tsx`，不要再裸写红条——`utils.errorMessage` 会把码拼成「文案（code）」，`errorParts` 反向拆出来。
- **不许「等于空白」**：列表加载失败必须留在界面上。历史坑：首屏 `chats.list` 失败写好的错误条，被首轮关键词 effect 的 `setError("")` 抹掉，左栏只剩「没有会话」。清错误只在关键词真的变化时做。
- **启动致命错误不许静默退出**：`main.go` 的 `fatalDialog`（正文由 `fatalText` 生成，单测断言「错误码/原因/怎么办/数据目录」四项）——GUI 下 stderr 没人看，`log.Fatalf` 等于「双击没反应」。kv.db 等待 90s→20s，占着就弹框说明并退出 1。
- **取消 = 明确放弃**：删 `.tmp` 并删断点记录（`keepOrDropPartial` 首判 `StatusCanceled`）。暂停/失败才保留断点。验的证据：真实 405 MB 视频下 8 秒后取消，`LEFTOVER_TMP 0`、目录残留 0 个、协程数两次一致（38）。
- **高 DPI 取证不依赖窗口截图**：CU 权限被占时，用 `@wailsio/runtime` 夹具替身 + vite + headless Chrome 渲染**真实组件与真实 style.css**，页面里挂度量（`docOverflowX/Y`、元素 rect、非祖孙重叠、被裁），三档 DPR 各出一图。比肉眼看截图更能判「有没有重叠/裁切」。
- **启退 20 次脚本**：`kvcheck`（store.OpenKVWithTimeout + Verify）预检 → 记录 sha256 → `Start-Process -WindowStyle Hidden`（`MainWindowHandle=0`，不抢桌面）→ EnumWindows 对 pid 所有窗口发 `WM_CLOSE` → 等退出（超时才强杀并计数）→ 查残留进程 → 再 kvcheck。20/20、forced=0、kvBad=0、residual=0 才算过。

## 任务卡失败组（Phase64，2026-12-31）

- **失败原因按 `error_code` 聚合**：任务卡在渲染前 `files.filter(status==="failed")` 聚合出 `{code,count}`，一行显示 `失败原因  not_found ×4  network ×1`；码为空统一显示 `unknown`。别再只留一句「失败 N 个」——批量失败时用户要靠码判断是网络还是缺源。
- **进度条不许「60% + 失败」混着说**：有失败项时进度条改灰底灰条（`.has-failed`/`.is-failed`），百分比文案写 `已完成 60%（失败 5）`，统计行末尾不再重复 `· 失败 N`。蓝色进度只表示「仍在正常推进」。
- **失败组按钮顺序**：`重试全部失败`（只有失败项时 `btn-primary`）→ `继续未完成`（`btn-ghost`）→ `打开目录` → `移除`。
- **`.task-actions` 必须有样式**：历史坑——该 class 完全没有 CSS，按钮 `inline-block` 挨着排，150% 缩放下「打开目录/移除」几乎贴住。现在是 `flex + gap:8px + margin-left:16px`，改动后回压 150% 量一次相邻间隙应为 8px。
- **`.task-dir` 用省略号 + title**：`max-width:420px; min-width:0`，全文留在 `title`。超长目录（>200 字符）不许把按钮挤出视野。

## 重试后的计数口径（Phase65，2026-12-31）

- **计数只有一个来源**：`recount(task)` 按 `task.Files` 的行状态数出 `Completed/Failed`，`onFileProgress` / `Pause` 都不再自己 ±1。写新逻辑时别再动这两个字段，否则「组头数字」和「行状态」会再次分叉。
- **切状态与重置行必须同一时刻**：`restart()` 在推第一帧快照前同步调 `prepareRunRowsLocked`（本轮行 → `pending`、清 `Error/Code`、重算 `Total/DownloadedBytes`、换掉 `snapshotDownloaded/fileSpeed/avgs`）。历史坑：重置放在 goroutine 里、还要等上一轮退出（最长 5 秒），界面先看到「下载中 + 上一轮的失败行」，就是「失败与下载中并存」。
- **组里已完成的文件要留在 `Files` 里**：`Total = max(len(Items), len(Files))`。旧代码 `task.Files = make(...)` 会把已完成的那行抹掉，组头从「完成 1/3」变成「完成 0/2」。
- **前端同口径**：`TasksPage.tsx` 的 `doneCount/failCount/totalCount` 从 `files` 推，不直接用 `task.completed/task.failed`；「重试全部失败」点下去禁用并显示「重试中…」，等后端快照变 `running/pending` 或 5 秒兜底再解锁。
- 回归测试：`internal/download/retry_counts_test.go`（第一帧快照 + 完整计数序列 + 失败与下载中不并存 + 临时文件/断点为 0）。

## 资源列表行信息与缺集口径（2027-01-01，v0.3.1 之后）

- **缺集判断只有一个实现**：`internal/searchindex/episodes.go`（纯函数，无 IO）。`DistinctEpisodes` 取真实集号，
  `MissingEpisodes` 只在 `[min,max]` 内算缺口（**最大集号之后不猜「还缺」**），`EpisodeGapSummary` 生成一句话：
  连续 ≥3 才并成 `7-9`，2 个连号逐条列（`3、4`），连号无缺口给「集号连号，不缺集」。
- **真实集号 < 2 个不做判断**（`missingJudgeMinEpisodes`）：否则「只有第 8 集」会被报成「缺 1-7」。
  此时 `missingSummary` 是**空串**，前端据此不显示缺口，不是「没算出」。
- **推测集不参与**：`guessed=1` 的行只用于展示与排序，既不计入「共 N 集」，也不算进缺集（与既有
  `EstablishedEpisodes` 同口径）。
- **列表行的三个新字段全部只读算出**（`internal/service/resources.go` 的 `enrichSeries`）：`totalSize`（`kind<>'photo'`
  的字节和）、`missingCount/missingSummary`、`sourceCount/sourceChannels`（最多预览 3 个，label 按
  title → username → 「频道 ID」兜底）。**三条按本页 id 集合的 IN 批量查询，不做 N+1**；详情与列表同一口径。
- **行内排版是「保一行」策略**：`≤1100 CSS px`（≈1440 窗口在 150% 缩放）把「最近」让位给「大小/来源」，
  来源名超宽只省略不换行（`overflow:hidden` 兜底）。改这几个类之前先跑一遍无头取证，见下条。
- **界面取证用 `.zzh` harness**：`vite` root 指 `.zzh`、`publicDir` 指回真实 `frontend/public`、`@wailsio/runtime`
  换成按 `Call.ByID` 数字 id 分派真库样本的替身；样本由一次性 `cmd/zzh-sampledump` 用**真 service 读真库副本**导出
  （手写假数据证明不了「真库上显示对不对」）。页面自己把度量画在截图里：`docOverflowX/Y`、逐元素越界数、
  角标被裁数、`photoSizeLabels`；`PASS/FAIL` 与数字同屏，headless Chrome `--dump-dom` 也能取到同一段文字。

## 卡住判定按「客户端可达时长」（2027-01-01）

- **判定只有一处**：`internal/searchindex/reachability.go`。`ClientUnreachable(err)` 认 `*net.DNSError`、
  `*net.OpError{Op:"dial"}`、`ECONNREFUSED/ENETUNREACH/EHOSTUNREACH`，外加少量文案兜底。
- **markers 刻意不含 `connection reset by peer` / `broken pipe`**：那是「连上了又断」，客户端可达，
  不能替服务端洗白。`OpError` 只认 `Op=="dial"`，read/write 阶段失败一律算服务端侧。
- **offline 不推进阶梯**：`recordSourceError` 的 offline 分支只写 `last_error_kind/last_error_at/updated_at`，
  不动 `retry_count` / `next_retry_at`，并追加一行 `maintenance_log(op=probe_offline, actor=system)`；
  其它错误照旧 1h/6h/24h/72h。`cmd/tgsearch` 的 `verdictOf` 用同一套常量，命令行与 GUI 不漏判。
- 回归测试：`internal/searchindex/reachability_test.go`（表测 9 例 + 连断网 4 次计数不动 + 服务端错误仍进阶梯 +
  混合场景按「可达失败」计数）。

## 端到端验收（Phase66，2026-12-31）

- **沙箱要跑真链路，只注入「分片从哪来」**：`download.Options.ChunkSource func(*Elem) ChunkSource`
  （`Manager.sourceFor`）；为 nil 走 Telegram。别在沙箱里另写一套下载循环——并发分片、连续前缀、
  断点、`.tmp → 改名`、校验都在 `fetchFile` 里，绕开它等于没验。
- **沙箱必须同时注入 `PartialStore`**：`keepOrDropPartial` 在 `m.partials == nil` 时会直接删 `.tmp`
  且不留断点记录，`ResumeUnfinished` 只能从头下——「断网续传」就变成假的。夹具用 `e2e.MemPartials`。
- **断点位置取断点记录，不要取临时文件长度**：后面的分片先落盘会把 `.tmp` 长度顶到全量，
  看起来「已下完」，实际中间有洞。证据用 `PartialRecord.Bytes` / `task.ResumeBytes`。
- **最后一片不足 `ChunkSize`**：分片源实现要按 `resp.ContentLength` 决定读多少，按 `limit` 读满
  就会 `unexpected EOF`（沙箱 8 条曾因此全灭）。
- **报错要带码**：`Progress.OnDone` 失败分支补 `state.Code = apperr.CodeOf(err)`，
  否则非 Telegram 错误到前端只有一句中文，破坏「文案 + 码 + 详情」。
- **验收命令**（无 GUI、全程命令行）：`go run ./cmd/e2e -mode gen|sandbox|real|scan|report`；
  证据落 `C:/Users/Public/e2e-tel-r10/`（`report.json`/`report.md`/`dl/`/`data-real/`）。
  判据：字节数与源一致、SHA-256 与源一致、ffprobe 时长 > 0 或图片可解码、状态 `completed`、
  `.tmp/.part` 归零、`kv.db` 前后可解析且键数不变；任一不达标退出码 1。

## 参考文档

- [skill/architecture.md](skill/architecture.md) — 分层与文件地图、数据流、SQLite 表结构、命名与环境变量。
- [skill/pitfalls.md](skill/pitfalls.md) — Phase 1–36 踩坑清单（现象 → 根因 → 修法），改相关模块前先看。
- [skill/build-and-verify.md](skill/build-and-verify.md) — 构建/测试/打包细节、真机沙箱 harness 模板、读库与排障配方。

## 发布回归（Phase67，2026-12-31）

发版前的四件事各有一条命令，别靠肉眼。证据目录例：`C:\Users\Public\release-r11\tel\`。

1) **启动计时**：`TD_GUI_BOOT_LOG=1` 启动 exe，阶段写进 `<数据目录>\startup.log`；
   `stage=chats-ready` 那一行的 `t=<ms>` 就是「进程创建 → 首屏列表数据到手」。判据 <8000ms。
   首屏失败会写 `chats-error code=<码>`，用来证伪「报错条被清空」。
2) **数据兼容**：先 `cp` 一份旧数据目录，`go run ./cmd/e2e -mode chats -data <副本>` 拿基线
   （首屏 50 条会话数/未读、全量 200、kv 键数、`idsDigest`），再用新 exe 指向另一份同源副本启动，
   比 `chats-ready` 的 `chats/unread/ids`。**未读会随时间漂**，锚点用 `idsDigest`（会话集合摘要）。
3) **三文件回归**：`go run ./cmd/e2e -mode regress -out <证据目录> -assets <素材目录> -dl <短路径下载目录>`。
   中文名/带空格/205 字符长名各一条；长名那条的 `dl` 必须用短路径，否则 260 会以「落盘失败」的形式
   冒充命名缺陷。
4) **真实会话只解析不下载**：`go run ./cmd/e2e -mode parse -links https://t.me/<频道>/<消息> -data <副本>`。

排他注意：真实 `kv.db` 常被 `tgsearch.exe`（追更脚本）独占并写入。要证明「exe 没写真实数据目录」，
先把 `TD_GUI_DATA_DIR` 指到副本再量 before/after；要查当前持有者，用重启管理器
（`RmGetList`）而不是猜——本项目实测返回 `29884 | tgsearch.exe`。

## 对外契约门禁（v0.3.1，2027-01-01）

tgsearch 的 flag 与输出 JSON 是追更管家（TM-03）的唯一接口，「旧字段一个字不动」以前只写在文档里。
现在把它做成可执行门禁：`go run ./cmd/schemacheck -check-contract`。

- **契约从源码抽，不跑二进制**：`internal/contract` 用 go/ast 读 `cmd/tgsearch/*.go`，抓三样——
  `flag.Xxx("name", …)` 注册的 flag 名（11 个旧 flag + 资源模式新增，当前 26 个）、带 `json` tag 的结构体字段
  （`outHit`/`outMedia`/`readMeta`/`searchOut`/`crawlOut`… 当前 15 个）、搜索正文 `map[string]any` 的键集
  （按函数名 `searchPayload` 定位，当前 11 个）。抽取只读、不触网，所以能进 CI 与门禁。
- **基线入库**：`internal/contract/baseline.json`。`-print-contract` 打印当前快照、`-write-contract` 重写基线、
  `-check-contract` 比对（差异逐条打印，rc=1）。
- **改契约的正确姿势**：改代码 → `-write-contract` → **同一次 commit** 带上 `baseline.json` 与契约登记稿
  （`docs/contracts/`）→ 跑门禁。只改代码不更新基线，门禁红；只改基线不改登记稿，人这边过不去。
- **`searchPayload` 这个函数名是门禁的锚**：`cmd/tgsearch/main.go` 里单条搜索的正文 map 必须留在这个函数里，
  改名或把 map 拆散会让抽取器报「没抽到正文键集」，门禁直接失败——这是故意的。
- **发版门禁脚本**：`scripts\release-check.ps1`（版本四处一致：`internal/version/version.go` /
  `README.md` 当前版本行 / `CHANGELOG.md` 最新一节 / 本文件的成品行；再跑 build + vet + test +
  `-check-docs` + `-check-contract`），`scripts\build.ps1 -Gate` 会在构建前调它，不过就不构建。
  负向实证：把基线里 `cursor` 与 `nextCursor` 删掉再跑，rc=1 且逐条报「flag 新增 / 正文新增键」；恢复即 rc=0。

## v0.3.0 双来源资源发现（Phase A 勘查 / Phase B 数据层，2026-12-31）

**别拿 GUI 的登录态做第二连接**：`session\kv.db` 的副本和原文件 auth key 相同，开第二个连接一样会把在线会话踢下线；
要探 Telegram 能力，用 tdl 自己的独立登录态 `C:\Users\黄东\.tdl\data\default`（bucket `default`，key `session`），
配 `storage.NewSession(kv,false)` + AppID 2040 / AppHash `b18441a1ff607e10a989891a5462e627`。
跑前先备份、跑后比 SHA，`tdl.exe` 进程数必须为 0。

**实测边界（H1，证据 `C:\Users\Public\phaseB\h1-result.txt`）**：
- 未加入的**广播频道**可直接读：`@durov` count=510 读到 504/510（10 页），`@telegram` 带 `document.id/size/mime/name`。
- 未加入的**群(megagroup)**不行：`@tdlibchat` count=137794 但消息 0 条 → `join_required`，不许自动加入。
- 无 accessHash 的私有 `t.me/c/<id>` 不行：`rpc 400 CHANNEL_INVALID` → `invalid`。

**数据层**：`internal/searchindex`（`model.go` 身份与枚举 / `schema.go` ddlV1 / `store.go` 读写 / `store_test.go` 15 测试），
库文件 `%APPDATA%\TelegramDownloader\search_index.db`（`appcfg.SearchIndexPath()`），与 `history.db` 分开以免抢写锁。

三层身份，**不许用 title+size+mime 的 SHA1 当媒体唯一标识**：
`content_key`= `doc:<DocumentID>`（唯一强关联）；`suspect_key`= `nm:<sha1(归一标题|size|mime)>` 只是**疑似标记**，
其索引故意不唯一、不据此合并删源；`episode_key`= `<归一标题>#S<n>E<n>` 只用于聚合展示；
`resource_sources` 是证据行，来源消失只 `alive=0`，**永不删行**。

状态列三套分开：`parse_status`（pending/parsed/skipped/failed）、
`resource_status`（discovered/parsed/accessible/downloadable/unavailable）、
`download_status`（none/queued/downloading/downloaded/failed）。

验收命令（纯命令行，不开 GUI）：

```powershell
$env:GOROOT='D:\tools\_toolchain\go-1.26.12'; $env:PATH='D:\tools\_toolchain\go-1.26.12\bin;'+$env:PATH
$env:GOTOOLCHAIN='local'; cd D:\tools\telegram-downloader
go test ./internal/searchindex/ -v -count=1
$env:SI_INIT_DIR='C:\Users\黄东\AppData\Roaming\TelegramDownloader'
go test ./internal/searchindex/ -run TestInitAtDataDir -v -count=1   # 真实目录建库+备份+恢复
```

**gofmt 口径**：全仓有 39 个历史文件不符合 `gofmt`（`build/ios/*`、`internal/download/advanced.go` 等），
验收只看**本轮改动/新增文件**是否 `gofmt -l` 为空，别顺手全仓格式化（会淹没 diff）。

方案全文：[PhaseA-v0.3.0-双来源影视资源发现-源码现状与技术实施方案.md](PhaseA-v0.3.0-双来源影视资源发现-源码现状与技术实施方案.md)、
[PhaseB-v0.3.0-资源发现索引库数据层.md](PhaseB-v0.3.0-资源发现索引库数据层.md)。

