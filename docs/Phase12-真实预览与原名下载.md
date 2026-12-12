# Phase12：搜索结果与消息同构、真实媒体预览、原名下载

这一轮把「看得见的内容」和「落盘的文件名」都对齐到用户直觉：列表里看到的就是真实媒体，不是服务器缩略图；下载下来的就是原名，不是 `5123099938165731331.jpg`；单个下载先问目录和文件名，批量下载走默认目录但同样保留原名。

## 一、能力映射

| 用户诉求 | 落地方式 | 状态 |
| --- | --- | --- |
| 搜索结果的消息格式和普通消息一致 | 左栏全局命中卡片改成与消息行同构：真实预览（64px）+ 会话名 + 文案 + 原文件名 + 大小/分辨率 | 已完成 |
| 消息里的图片/视频不用缩略图 | 删除 `ChatService.Thumb` 的 data URI 缩略图路径，改为 `<img>/<video>` 直接请求本地 HTTP 服务的原文件（`?inline=1`） | 已完成 |
| 单条消息里显示真实大图、文案在图下 | 单文件消息渲染 260px 宽、按原始宽高比的 `.media-single` 预览，点开仍是全屏 `MediaViewer` | 已完成 |
| 文件名显示原文件名 | 新增 `internal/telegram/names.go`：`prettyName` 只把「主体全数字」的名字（照片 `<photoID>.jpg`、无属性文档 `<docID>.<ext>`）换成 `photo_2026-03-26_13-16-20.jpg` 这类可读名，其余一律原样保留 | 已完成 |
| 单文件下载先选目录 + 输文件名 | 单文件「下载」弹窗（保存目录 + 文件名，默认原名），`选择…` 调系统目录选择器，回车即提交 | 已完成 |
| 批量下载用默认目录、保留原名 | 批量路径统一取 `defaultDir`，`customName` 留空 → `download.ResolveSaveName` 回落到原始名；只有用户手动改过名字才传自定义名 | 已完成 |
| 清空搜索框 | `.input-clear` 从「压在输入框上的绝对定位」改成真实占位的行内按钮（原来点不到），鼠标点击与 Esc 都可用 | 已完成 |

## 二、实现结构

**后端**

- `internal/telegram/names.go`（新）：`prettyName(raw, media, date, mime)` 判「主体全数字」→ 按类型生成 `photo_/video_/audio_/voice_/sticker_/gif_/file_` + `2006-01-02_15-04-05`；`extFromMime` 兜底扩展名。`messageView` 统一走它，历史与搜索因此同时生效。
- `internal/serve/serve.go`：新增 `StartIdle(port)`（允许零登记项、已跑则复用）与 `URLFor(base, chatID, messageID, name)`；`handleFile` 本来就按 URL 现场解析，所以预览不需要预先登记。
- `internal/service/player.go`：`PlayerService` 改成进程内共享服务 —— `ensure()` 起一次 `StartIdle(0)`，`URL()` 直接给出 `?inline=1` 地址供 `<img>/<video>` 使用，`Open()` 复用同一服务返回 `ViewInfo`，`Stop()` 才真正关闭。

**前端**

- `api.ts`：新增 `player.url(chatId, messageId, name)`。
- `MessagePage.tsx`：`MediaPreview` 替换 `MediaThumb`（模块级 `previewUrlCache` 缓存地址）；单文件消息用 `.media-single` 大图 + 文案在下；新增 `dlDialog/dlBusy`、`confirmSingleDownload`、`pickDialogDir`；`quickDownload` 单文件走弹窗、多文件走默认目录 + 原名；`start()`、`confirmBatch`、`previewChat` 全部改用 `defaultDir || dir`。
- `ChatListPage.tsx`：`HitPreview` + `hitUrlCache` 给命中卡渲染真实预览（视频用 `<video src=url#t=0.1 preload=metadata>` 出首帧），命中行改为「预览盒子 + 会话/时间 + 文案 + 文件行」。
- `style.css`：`.media-preview`、`.media-single`、`.hit-preview-box/.hit-preview/.hit-play`、`.input-with-button`，以及把左栏清空按钮改成行内按钮的覆盖规则。

## 三、真机自测

构建链：`go build ./...` → `wails3 generate bindings -clean -ts -i`（12 services / 61 methods）→ `npm run build` → `wails3 task build` → 重启 `bin\telegram-downloader.exe`。

1. 左栏输入 `#测试标签`：`标签 #测试标签 命中 1 条 · 扫描 1 条`，命中卡显示墙纸原图的 64px 预览 + `单图上传测试 #测试标签` + `wall3.jpg 61.4 KB · 640×640`（`F12-搜索命中消息样式.png`）。
2. 同一搜索下 `#播放测试`：命中卡显示视频首帧（彩条）+ ▶ + `playtest.mp4 338.3 KB · 640×360`。
3. 打开收藏夹：视频消息直接显示首帧 260px 宽、文案在图下、文件行 `playtest.mp4 338.3 KB·640×360·0:04`；图片消息显示完整原图 `wall3.jpg 61.4 KB·640×640`（`F12-消息真实预览.png`）。
4. 点该消息的「下载」：弹出「下载文件」，副标题 `wall3.jpg · 61.4 KB · 640×640 · 2026/12/13 04:41`，保存目录 `C:\Users\黄东\Downloads\Telegram Desktop`，文件名预填 `wall3.jpg`（`F12-单文件下载弹窗.png`）。
5. 文件名改成 `wall3-改名.jpg` → 开始下载：提示 `下载完成：1 个文件 → …Telegram Desktop`，磁盘上是 `wall3-改名.jpg`（62,849 字节，`F12-改名下载完成.png`）。
6. 勾选视频 + 图片两条消息 → 底部「开始下载」：提示 `下载完成：2 个文件 → …Telegram Desktop`，磁盘上得到 `playtest.mp4`（346,421 字节）与 `wall3.jpg`（62,849 字节），文件名都是原名（`F12-批量下载原名.png`）。
7. 左栏搜索 `古典` 时命中卡里的图片类消息（短剧海报、版画）都显示真实图片与 `photo_2025-03-3… 354.5 KB · 800×674` 这类元信息；点命中卡跳到对应会话并定位到该条消息。
8. 点搜索框右侧 `×` 立即清空并回到全部会话（此前该按钮压在被绝对定位的输入框上点不到，已改为行内按钮）。

## 四、取舍与已知限制

- **预览体积换清晰度**：消息列表现在直接拉原文件的首屏数据（HTTP Range），图片大时首帧会先黑一下再出图；这是「不用缩略图」的代价，换来的是所见即所得。同一进程内地址按 `chatId:messageId` 缓存，滚动不会重复请求。
- **可读名的边界**：只有「主体全数字」的名字才会被替换。真实叫 `wall3.jpg`、`IMG_0001.JPG` 的保持原样；照片在 Telegram 里本就没有文件名，`photo_2026-03-26_13-16-20.jpg` 是由上传时间生成的可读名，不是随机串。
- **相册仍是三列格子**：多文件消息沿用 Phase10 的格子布局（横向最多 3 个、保持纵横比），格子里的图同样是真实媒体；相册跨分页仍可能被拆成两行（老限制）。
- **批量下载不弹目录框**：按需求批量只走默认目录；要换目录请在设置里改默认目录，或在单文件弹窗里改。
- 旧版本已下载的音视频仍留着 `5424894130275871409.jpg` 这类数字名，属于历史文件，不会自动重命名。