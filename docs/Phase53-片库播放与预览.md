# Phase53：片库搜索结果的播放与预览

日期：2026-12-29　版本：`v0.2.1`

## 需求

片库（Library）里搜到的媒体，之前只能勾选下载——想知道「这条到底是什么」必须先下到本地。
现在要求：**在片库里直接看**，视频/音频能播、图片能预览，不用先下载。

## 做法

复用已有的「本地流式预览服务」，不新增后端接口：

- 后端 `PlayerService.Open(chatID, messageID)`（`internal/service/player.go`）本来就按「会话 + 消息」解析媒体，
  返回本地 HTTP 地址（`/dl/<chatId>/<msgId>/<name>?inline=1`）；视频走 Range 边下边播，还带 Telegram 的
  alt 清晰度（`variants`）。片库结果每条都带 `chatId` / `messageId`，正好是这套入参。
- 前端把消息页那套浮层抽成共用组件 `frontend/src/components/MediaViewer.tsx`：
  - 图片：原图 + 滚轮/按钮缩放、双击放大、拖动、适应窗口；
  - 视频：`<video controls autoplay>`，多清晰度可切；
  - 音频：居中播放盒 + `<audio controls autoplay>`；
  - 其它（zip / pdf / mkv 等）：提示「不能预览，点下载后用本地程序打开」；
  - 键盘：Esc 关闭、←/→ 切条、+/- 缩放；浮层头有「‹ 上一个 / 下一个 ›」，按当前列表顺序翻。
- 片库页（`frontend/src/pages/LibraryPage.tsx`）：
  - 每行加「播放」（视频/音频）或「预览」（图片）按钮；缩略图本身也可点，悬停显示 ▷；
  - 相册折叠行点缩略图 = 看这一组的第一项；
  - 浮层里的「下载」把这一条按默认目录入队（走同一条 `onStartDownload`，与勾选下载一致）；
  - 行点击仍然是勾选，按钮和缩略图都 `stopPropagation`，不会误选。
- 样式复用 `.viewer-*`，新增 `.library-thumb-hit` / `.library-view-btn` / `.viewer-audio-box`；
  `frontend/index.html` 的 `style.css?v=` 42 → 43（WebView 缓存）。

## 真机证据（2026-12-29，真账号「AI短剧|黄果短剧」chatId 3918995486）

临时工具 `cmd\tdplay`（验完已删）走与片库相同的入参 `PlayerService.Open` → HTTP 取 128 KB：

| 消息 | 类型 | 大小 | HTTP | Content-Type | 字节 |
| --- | --- | --- | --- | --- | --- |
| 44113 `金鳞岂是池中物黄果版2.mp4` | video | 405,843,274 | **206**（`bytes 0-131071/405843274`） | `video/mp4` | 131,072 |
| 40216 `《金鳞岂是池中物黄果版》第1集.jpg` | photo | 214,358 | **206**（`bytes 0-131071/214358`） | `image/jpeg` | 131,072 |

视频那条还返回了 4 个 alt 清晰度（浮层里显示为切换按钮）。整个过程中磁盘上没有任何下载产物，
说明播放/预览确实走的是直传流，不是「先下再播」。

## 测试与构建

- `npx tsc --noEmit` → 0
- `go build ./...` → 0；`go vet ./...` → 0
- `go test -count=1 ./internal/service/` → ok（另跑 download / store / telegram / localapi 全 ok）
- `wails3 task build` → `bin\telegram-downloader.exe` 51,269,120 B（2026-12-29 14:38）
- 重启客户端后 `Get-Process telegram-downloader` 在跑；`localapi.json 存在=False`（只读接口仍关闭）

## 已知边界

- WebView 的编码支持有限：mkv / avi / 部分 opus 播不了会提示「点下载后用本地播放器」，不静默失败。
- 片库的「播放」只认 Telegram 上还在的消息；若原消息被删，`Open` 报错会显示在浮层里。
- 消息页仍用它自己的浮层实现（行为一致），后续可以再收敛到 `MediaViewer`，避免两份逻辑漂移。
