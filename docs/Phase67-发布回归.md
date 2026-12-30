# Phase67：发布回归（0.2.4）

本轮不换赛道，只做「这个 exe 到底能不能发」的回归：用当前 HEAD 重 build，把冷启动、数据兼容、
三个沙箱文件、真实会话解析四件事各量一遍，证据落 `C:\Users\Public\release-r11\tel\`。

版本号 0.2.3 → **0.2.4**（`internal/version/version.go` 唯一一处）。

## 1. 构建

| 项 | 值 |
|---|---|
| 产物 | `bin\telegram-downloader.exe` |
| 字节数 | 51,292,160 |
| 构建时间 | 2026-12-31 05:48:21 |
| SHA-256 | `CAFD7C2C7D6D8DE9CE351A055EF7FFEE9BAC554758C78DDCDEFEE3197CABF864` |
| 命令 | `go build -tags production -trimpath -buildvcs=false -ldflags="-w -s -H windowsgui" -o bin/telegram-downloader.exe .` |

前端没有改，直接复用上一轮 `frontend/dist`；本轮只动 Go，所以没跑 `npm run build`。

## 2. 启动计时：为什么要在 main 里埋点

「8 秒内出会话列表」这种判据，靠掐表看窗口是量不准的：窗口一出来，列表可能还在 RPC 里。
所以加了个 `internal/boot` 包，只在 `TD_GUI_BOOT_LOG=1` 时把阶段写进 `<数据目录>\startup.log`：

```
2026-12-31T05:48:27.095 t=93ms   stage=config-loaded dataDir=… version=0.2.4
2026-12-31T05:48:27.103 t=102ms  stage=storage-open
2026-12-31T05:48:27.116 t=115ms  stage=app-built
2026-12-31T05:48:27.751 t=750ms  stage=connected
2026-12-31T05:48:28.438 t=1436ms stage=chats-ready chats=50 unread=23395 ids=226767651e696471
```

计时起点是包初始化时刻（离进程创建最近），`chats-ready` 打在 `ChatService.ListChats` 的**首屏那一次**
（`offset==0 && search==""`）成功后——前端的列表就是拿这份数据渲染的，所以它比 `app.Run()` 更接近用户
真正看到列表的时刻。失败时打的是 `chats-error`（带 `code`/`err`），用来证伪「首屏报错条被清空」。

四条样本：**1436 / 1439 / 1425 / 1433 ms**，判据 8000ms，过。
一次紧接 kill 后立刻重启的样本是 4892ms（`connected` 前就花了 4226ms，Telegram 握手），仍 <8s；
这是网络握手，不是本次改动引入的。

截图这件事踩了个坑：WebView2 窗口用 `CopyFromScreen` 抓的是**屏幕那块矩形**，窗口被别的窗口挡住时
抓回来的是挡住它的那个程序（第一次抓到的是编辑器窗口，看着像「空白首屏」，其实是抓错对象）。
改用 `PrintWindow(PW_RENDERFULLCONTENT)` 直接问窗口要画面，拿到的是真列表（`shot-list.png`，
50 条会话、未读徽标齐全、没有报错条）。以后抓 WebView2 一律先 PrintWindow，屏幕拷贝只当兜底。

## 3. 数据兼容：口径先对齐，再比数

第一次比的时候是 50 vs 84，看着像不兼容，其实是**口径不同**：前端首屏就是 `list(0, 50, "")`，
我拿 200 条去比当然对不上。改成两边都量「首屏 50」和「全量 200」两档：

| 口径 | 旧数据副本（未跑新 exe） | 同一副本（新 exe 跑过） |
|---|---|---|
| 首屏 50 会话数 | 50 | 50 |
| 首屏未读 | 23395 | 23395 |
| 全量 200 会话/未读 | 84 / 23764 | 84 / 23764 |
| kv.db 键数 | 183 | 183 |
| 会话集合摘要 | `226767651e696471` | `226767651e696471` |

未读数是活的：几分钟内就漂了 7 条（23375→23382→23395）。拿它当唯一锚点会把「服务端来了新消息」
误判成「数据不兼容」。所以补了 `telegram.ChatIDsDigest`：会话 ID 升序拼起来取 SHA-256 前 16 位，
只跟「哪些会话」有关，跟顺序、跟未读都无关。启动日志里的 `ids=` 与 CLI 基线一致，才是真·同一批会话。

## 4. 沙箱三个文件（中文 / 空格 / 200+ 字符）

| 用例 | 文件名 | 字符数 | 源字节 | 落盘字节 | SHA-256(前16) | 进度 | 耗时 |
|---|---|---|---|---|---|---|
| G1 | 回归-第01集.mp4 | 11 | 262,644 | 262,644 | `aff16fc99391ddd3` | 100% | 0.10s |
| G2 | 回归 第02集 带空格.mp4 | 15 | 355,633 | 355,633 | `6410dc0f07443035` | 100% | 0.10s |
| G3 | 超长文件名回归…-第03集.mp4 | 205 | 4,082,307 | 4,082,307 | `2260bde7316e091a` | 100% | 0.10s |

3/3 完成，逐字节一致，下载目录残留 0 个文件（`regress.json` 里 `leftovers: null`）。
超长名那一条刻意做到 205 字符：`dl` 目录刻意放在 `C:\Users\Public\release-r11\dl`（短路径），
因为 `全路径 = 目录 + 205 + ".tmp"` 一旦摸到 260 就会变成「落盘失败」，那是另一类缺陷，
不该混进发布回归里。

## 5. 真实会话（只解析不下载）

`https://t.me/mtdjai8/46981` → 会话 `AI短剧|黄果短剧`（3918995486）／消息 46981
→ `TG@TGHUB.mp4`，16,520,151 B，document，0.69s。没有入队、没有落盘。

## 6. kv.db：被改的不是我们

本轮开始时真实 `kv.db` 是 `C9E1629E…`，中途变成 `B658C51C…`、又变过一次。这个必须查清，
否则「原 kv 前后 SHA 不变」这条判据我没法签字。用重启管理器（`RmGetList`）查 `%APPDATA%\TelegramDownloader\session\kv.db`
的持有者，答案是：

```
29884 | tgsearch.exe | RmConsole
```

写它的是**追更脚本 tgsearch.exe**（用户自己的定时/手动搜索），不是本工具。旁证：把 exe 的
`TD_GUI_DATA_DIR` 指到数据目录副本后，隔离实测「启动前 == 停掉后」三次（含完整冷启动+截图那次），
真实 kv 的 SHA 与 mtime 都没动；而副本里的 kv 每次都会变（那边才是新 exe 在写）。

结论：新 exe 不碰真实数据目录；那条判据在同机有 tgsearch 跑着的窗口里不可能成立，
测量时应先确认 tgsearch 不在跑。

## 7. 只读接口

`localapi.json 存在 = False`，本轮没有打开、也没有改默认值。

## 8. 本轮改动的文件

- `internal/boot/boot.go`（新）：`Enabled/SetDir/Mark/Elapsed/Snapshot`，env 关着时零副作用。
- `internal/boot/boot_test.go`（新）：关着不写文件、开着按行写、`k=v` 齐全。
- `main.go`：`main-enter` / `config-loaded` / `storage-open` / `app-built` / `connected` / `connect-failed`。
- `internal/service/chat.go`：首屏 `chats-ready`（会话数、未读、集合摘要）／`chats-error`（码+文案）。
- `internal/telegram/chats.go`：`ChatIDsDigest`。
- `internal/telegram/chats_digest_test.go`（新）：摘要与顺序、未读无关；集合变了摘要必须变。
- `cmd/e2e/release67.go`（新）+ `cmd/e2e/main.go`：`-mode regress|parse|chats` 三个验收入口。
- `internal/version/version.go`：0.2.3 → 0.2.4。
