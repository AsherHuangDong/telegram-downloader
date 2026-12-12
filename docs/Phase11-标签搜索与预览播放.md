# Phase11：点标签即刻搜索、图片放大、视频直接播放

这一轮只解决两件事：消息正文里的 `#标签` 点下去必须真的搜、并且搜出来的是真消息；图片点开能放大看清，视频点开能直接放。

## 一、能力映射

| 用户诉求 | 落地 | 实测 |
| --- | --- | --- |
| 点消息里的 #标签，要在「搜出真正的消息」上生效，而不是还停在原来的缩略图 | 前端 `searchTag()`：点标签立即清空旧结果、写入搜索框、直接发起会话内搜索（不再等 350ms 防抖）；后端 `SearchMessages` 增加「带 # 零命中 → 去掉 # 再搜一次」兜底 | 收藏夹里一条带 `#测试标签` 的消息，点标签后搜索框变为 `#测试标签`，状态为「命中 1 条 · 扫描 1 条」，结果是这条消息本身（缩略图 + 文件名 + 文案），不是旧列表 |
| 图片支持放大看 | 全屏 `MediaViewer`：滚轮 1.15×/次、`+/−` 按钮 1.25×/次、双击在 1×/2× 切换、「适应窗口」复位；放大后可按住拖动平移，范围 1×~8× | 640×640 图，点 `+` 两次后显示「156%」，画面按中心放大并裁到边缘外；再点「适应窗口」回到「100%」 |
| 视频支持播放 | `PlayerService` 起本地 HTTP 服务，`?inline=1` 走 `Content-Disposition: inline` + `Accept-Ranges: bytes`，前端用 `<video controls autoPlay>` 直接播 | 37.1MB / 464×848 / 3:07 的 mp4，打开后 0:06 正在播，进度条可拖；自造 640×360 / 4s 测试片播到 0:04/0:04 |
| 打开预览时要知道大小、分辨率、时长、日期 | `MediaViewer` 顶栏复用 `mediaMeta()`：`61.4 KB · 640×640 · 2026/12/13 04:41`（视频多一项 `· 0:04`） | 见证据图 |
| 预览里也能单独下载这一条 | 顶栏「下载」按钮走 `quickDownload([msg])`，与行内「下载」同一条链路 | 顶栏按钮存在且复用已有下载链路（落盘逻辑 Phase9 已验收） |

## 二、实现结构

### 点标签即搜

- `MessagePage.tsx`：`renderText(text, onTag)` 原本把 `#xxx` 渲染成 `.tag-link`，点击只 `setKeyword(tag)`，靠输入框的防抖 effect 去触发 `submitSearch()`——中间任何一次重渲染或状态错位都会让搜索停在旧结果上。
- 新增 `searchTag(tag)`：`setKeyword` + `setActiveKeyword` + 清空 `hits/cursor/scanned` + **立即** `runSearch()` + 把消息列表 `listRef` 滚回顶部；`onTag` 直接指向它。老的「输入即搜」防抖路径保留，供玩家手动打字用。
- `internal/telegram/search.go`：`SearchMessages` 先按原样搜（`searchGlobal` / `searchInChat`）；若 `len(page.Hits) == 0 && strings.HasPrefix(keyword, "#")` 且去掉 `#` 后非空，就去掉 `#` 再搜一次并优先返回那一页。原因是 Telegram 的服务端 `#标签` 是「话题实体」语义，本地频道大量 `#xxx` 只是普通文本，带 `#` 搜会零命中——这正是「点标签没反应、只剩旧缩略图」的根因之一。

### 本地预览 / 播放服务

- `internal/serve/serve.go`：`Start(port, entries)` 允许 `port == 0`，由系统分配空闲端口后回填；`handleFile` 支持 `?inline=1`——按扩展名给 `image/jpeg|png|webp|gif`、`video/mp4|webm|quicktime`、`audio/*`，并设 `Content-Disposition: inline`，仍保留 `Accept-Ranges: bytes`，交给 `http.ServeContent` 处理拖动进度。
- `internal/service/player.go`（新增）：`PlayerService.Open(chatID, messageID)` → `client.ResolveMedia` 落一个临时文件 → 用单条 `serve.Entry` 起服务（`Start(0, …)`）→ 返回 `ViewInfo{URL, Name, Size, Kind}`，URL 带 `?inline=1`；`Kind` 按扩展名判 photo / video / audio / other。`Stop()` 释放端口。
- `main.go`：注册 `playerService`，bindings 变为 12 services / 60 methods。
- `frontend/src/api.ts`：`player.open(chatId, messageId)` / `player.stop()`。

### 全屏预览组件

- `MediaViewer`：`openMedia(msg)` 按 `groups` 找到该消息所在行，取该行全部媒体，定位 index 后 `setViewer({msgs, index})`；`closeViewer()` 关面板并 `player.stop()`。
- 交互：Esc 关闭、`←/→` 上一条/下一条、`+/−` 缩放、滚轮缩放、双击 1×/2×、放大后拖拽平移、空白处点击关闭。
- 视频：`<video controls autoPlay>`；`onError` 给一句人话「这个编码 WebView 播不了（常见于 mkv/avi），点「下载」后用本地播放器看」。
- 格子与单图的入口统一：整格点击 = 打开预览；格子左上角的小复选框 = 勾选下载（`stopPropagation`，两者不再抢点击）；视频格与视频缩略图叠一个 ▶ 角标。

## 三、真机自测

环境：Windows 本机、真实账号 jam smith（DC5）、产物 `bin\telegram-downloader.exe`（50,746,368 字节）。

1. 全局标签搜索：左侧搜索框输入 `#哲学` → 「标签 #哲学 命中 12 条 · 扫描 12 条」，列表是真消息卡片（频道名 + 正文 + 文件名），不是旧的缩略图墙；输入 `#AI短剧` → 命中 50 条。
2. 造一条干净的中性测试消息：用「发送与上传 → 上传文件」把一张 640×640 壁纸传到收藏夹，说明文字写 `单图上传测试 #测试标签`。单文件上传 8s 成功（进度 `61.4 KB / 61.4 KB · 100%`、`成功 1 个`）。
3. 点标签：在收藏夹点这条消息里的 `#测试标签` → 会话内搜索框立刻变成 `#测试标签`，状态「命中 1 条 · 扫描 1 条」，结果就是这条消息本身。这直接对应「点了标签结果没变」的反馈。
4. 图片预览：点该消息缩略图 → 全屏预览，顶栏 `wall3.jpg / 61.4 KB · 640×640 · 2026/12/13 04:41 / − 100% + 适应窗口 下载 关闭`；点 `+` 两次 → `156%`，画面放大；「关闭」按钮可退出。
5. 视频播放：先用 ffmpeg 造一条 640×360、4s、带音轨的测试片，同样上传到收藏夹（说明文字 `#播放测试 视频预览`，338.3 KB，10s 内完成）。点它的缩略图 → 顶栏 `playtest.mp4 / 338.3 KB · 640×360 · 0:04 · 2026/12/13 04:50`，画面自动播放并停在 `0:04 / 0:04`，音量/全屏/更多按钮齐全。
6. 真实大视频：收藏夹里一条 37.1MB、464×848、3:07 的 mp4，点开即播（截图时 0:06 在放），说明长视频与竖屏视频同样走这条链路。

### 证据

- `docs/evidence/F11-标签点击即搜.png`（点 `#测试标签` 后「命中 1 条」与真消息卡片）
- `docs/evidence/F11-图片预览信息.png`（100%，顶栏大小/分辨率/日期）
- `docs/evidence/F11-图片放大156.png`（点两次 `+` 后 156%）
- `docs/evidence/F11-视频直接播放.png`（mp4 在应用内播放到 0:04/0:04）
- `docs/evidence/F11-上传测试媒体入收藏夹.png`（中性测试媒体落地，带 `#播放测试` 文案）

> 说明：中间还拿一个真实频道里的 37.1MB 竖屏短剧视频验证过「大文件能播」，但那条视频画面不适合入库，故只保留文字记录；入库证据全部是自造的中性素材。

## 四、取舍与已知限制

1. **一次只服务一条媒体**：`PlayerService.Open` 每次都重起一个服务、只挂一个 `Entry`。切到下一条时上一条的视频会立刻断流。要做到「相册里连播不断」需要改成按会话起一次服务、按需挂多条入口，等有真实需求再做。
2. **编码支持取决于 WebView2**：mp4（H.264/AAC）、webm 一般能播；mkv / avi / HEVC 常见组合播不了，会给明确提示并引导下载后用本地播放器。没有内嵌 ffmpeg 转码，因为那会把产物体积和内存翻几倍。
3. **临时文件仍落盘**：播放走的是下载到临时目录再本地服务，不是边下边播的流。1GB 级视频会先等落盘；后续可以改成「边下载边喂」的 `io.Pipe` 服务。
4. **点击背板关闭**：`.viewer-backdrop` 90% 黑，点空白处关闭、点顶栏与画面不关闭（`stopPropagation`）。放大拖拽时如果松手在画面外，会按住到 `mouseleave` 复位，不会误关。
5. **标签兜底是启发式**：只有「带 # 零命中」才去 # 重搜，命中结果不会再合并两次的结果集；`#` 在词中间（如 `a#b`）不当作标签。
6. **相册跨分页仍会断行**（Phase10 遗留），与本轮无关。
7. **多文件/合成相册上传仍卡在第二个文件**（Phase10 遗留，本轮只验证了单文件上传成功，未改动该路径）。