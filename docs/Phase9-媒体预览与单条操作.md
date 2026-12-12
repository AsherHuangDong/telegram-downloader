# Phase 9：媒体预览、单条下载/转发、#标签搜索

这一轮补齐三件「消息列表里就该有」的事：**看得见**（每条图片/视频带缩略图、大小、分辨率、时长）、
**单条能动手**（每条自己就能下载、能转发，不用先勾选再按右下角）、**按标签找**（`#标签` 在会话里点就在该会话搜，
手敲就在全局搜所有带该标签的消息）。所有结论都来自真实账号（5805061762）在真实会话上的点击，没有模拟数据。

## 一、能力映射

| 能力 | 入口 | 后端 | 状态 |
| --- | --- | --- | --- |
| 缩略图预览 | 消息行左侧 56px 缩略图（图片/视频/文件封面） | `chats.thumb(chatId, messageId)` → `ChatService.Thumb` → `MediaThumb` | 完成 |
| 尺寸/时长 | 附件卡片内「354.5 KB · 800×674 · 2025/03/30 18:25」 | `MessageMedia.Width/Height/Duration` | 完成 |
| 单条下载 | 消息行右侧「下载」 | `downloads.start`（单条 `ItemSpec`） | 完成 |
| 单条转发 | 消息行右侧「转发」→ 弹窗 | `send.forward`（`forward` / `copy`） | 完成 |
| 会话内标签搜索 | 正文里的 `#标签` 可点 → 填入会话内搜索框 | `messages.search`（服务端按词搜索） | 完成 |
| 全局标签搜索 | 手敲 `#标签` 到会话页搜索框 | `messages.searchGlobal` | 完成 |

## 二、实现结构

后端：

- `internal/telegram/preview.go`（新增）
  - `MediaThumb(ctx, chatID, messageID)`：只取**服务器已经生成过**的缩略图，不自己解码原图。
    照片按 `m → s → x → 最大` 取第一个可用尺寸，文件（含视频封面）走 `document.thumbs`。
  - 取图走 `upload.getFile`，分片 64KB、总量上限 512KB（`thumbMaxBytes`）；够用就停，宁可糊一点也不拖慢列表。
  - 结果按 `chatID:messageID` 存 `Client.thumbCache`，带 `thumbMu` 互斥；条目超过 600 条整体重建，避免长会话把内存吃满。
  - `thumbLocation` 按类型组 `InputPhotoFileLocation` / `InputDocumentFileLocation`；`mediaDims` 从 `Photo.sizes`
    最大尺寸或 `DocumentAttributeVideo/ImageSize/Audio` 取宽高与时长；`hasThumb` 判断有没有可取的封面。
  - `Hashtags()` 也留在这里（按 `#` 前缀 + 字母数字下划线提取），当前前端用正则直接渲染，暂未走 RPC。
- `internal/telegram/messages.go`：`MessageMedia` 增加 `Width/Height/Duration/HasThumb`，`messageView` 一并填充。
- `internal/telegram/client.go`：`Client` 增加 `thumbMu` / `thumbCache`。
- `internal/service/chat.go`：新增 `Thumb(chatID int64, messageID int) (string, *ErrorPayload)`，
  直接返回 `data:image/jpeg;base64,...`，前端当 `src` 用，不落盘、不进缓存目录。

前端：

- `api.ts`：`chats.thumb(chatId, messageId)`。
- `MessagePage.tsx`
  - 模块级 `thumbCache`（同一进程内切会话再回来不重复拉）+ `<MediaThumb>` 组件：加载失败 **600ms 后重试一次**，
    仍失败才显示 🚫 占位。
  - `mediaMeta()` 拼「大小 · 宽×高 · 时长 · 上传时间」，按可得字段自动省略。
  - `TAG_RE = /(#[\p{L}\p{N}_]+)/gu` + `renderText()`：正文里的标签渲染成可点 span（`stopPropagation`，
    不触发整行选中），点了等于把该标签填进会话内搜索框 → 输入即搜 → 在该会话内搜这个标签。
  - `MessageRow` 右侧新增 `.message-side`：「下载」「转发」两个小按钮 + 时间。`quickDownload` 直接拿这一条
    组 `ItemSpec` 调 `downloads.start`，跟右下角批量下载互不影响；下载中按钮显示「…」，完成后底部提示
    「下载完成：1 个文件 → 目录」。
  - 转发弹窗：目标会话留空 = 收藏夹，也可填 `@用户名` / 会话 ID；模式 `转发（保留来源）` / `复制（不显示来源）`。
- `ChatListPage.tsx`：搜索框内容以 `#` 开头时，分隔条文案改成「标签 #哲学 命中 12 条 · 扫描 12 条」/「正在搜索标签 …」。
- `style.css`：`.message-side/.message-actions/.btn-xs/.media-thumb/.media-thumb-empty/.tag-link/.toast-inline/.modal-*`。

## 三、真机自测

按真实操作顺序记录，均为点击后截图：

1. 打开「古典音乐与哲学」(`@musicanphilosophy`)，下拉框切「图片」：6 条 jpg 全部出缩略图，
   卡片显示 `354.5 KB · 800×674 · 2025/03/30 18:25`。`F9-媒体预览与信息.png`
2. 点第一条右侧「下载」：按钮变「…」，底部提示「下载完成：1 个文件 → C:\Users\黄东\Downloads\Telegram Desktop」，
   文件确实落盘。`F9-单条下载完成.png`
3. 点同一条「转发」：弹窗显示「古典音乐与哲学 · 消息 875 · 5424894130275871409.jpg」，
   目标留空直接转发 → 收藏夹顶部出现该条转发（2026/12/13 03:40）。`F9-转发弹窗.png`、`F9-转发到收藏夹.png`
4. 会话内点正文里的 `#加班密键`：搜索框变成 `#加班密键`，「命中 5 条 · 扫描 5 条」，结果是该会话内的消息。
   `F9-标签搜索会话内.png`
5. 回会话列表手敲 `#哲学`：分隔条「标签 #哲学 命中 12 条 · 扫描 12 条」，下面跨会话命中。
   `F9-标签搜索全局.png`
6. 视频行同样有封面与 `41.9 MB · 1080×1920 · 1:03` 这类信息（黄瓜漫剧会话实测，内容不宜留证，未截图入库）。

## 四、自测中修掉的问题

- **`tg.NotEmptyPhotoSize` 没有 `GetW/GetH`**：一开始按统一接口取宽高，`go build` 直接报错。
  改成 `sizeDims()` 对 `*tg.PhotoSize` / `*tg.PhotoCachedSize` 分别类型断言，缺字段就返回 0，UI 自动省略。
- **有一条照片的封面一直加载失败**：服务端这条消息的缩略图首次 `upload.getFile` 会短暂 `FILE_REFERENCE_EXPIRED` /
  空响应。加了 600ms 重试一次后稳定出来，验证图里那条 `52.1 KB · 800×206` 现在能正常显示。
- **标签点击会顺带勾选消息**：标签 span 没拦事件，点一下整行被选中。加 `stopPropagation` 后只填搜索框。

## 五、取舍与已知限制

- **缩略图只用服务器已有的**：Telegram 对每条媒体都有预览尺寸，直接取最快；不为了「更清楚」去下载原图解码，
  否则一页 20 条就是几十 MB 流量。
- **缩略图不落盘**：只在内存缓存（上限 600 条），重启后重新拉。列表滚得快时体感仍是即时，因为服务端侧已缓存。
- **标签搜索是「按词搜」不是「精确标签搜」**：全局侧走 Telegram 服务端 `messages.searchGlobal`，
  服务端会做分词/模糊匹配——实测 `#巴赫` 会捎带命中含「巴勒斯坦」的文本。要严格「只匹配完整标签」，
  得改成先按词拉大页、再用 `Hashtags()` 本地过滤，代价是翻页变慢，这一轮没做。
- **`copy` 模式仍受话题限制**：往论坛型群组的话题里复制，`copy` 不会自动落进指定话题，`forward` 正常。
- **单条下载写入的是当前「目录」设置**，不是每条单独问路径；要换目录走底部「更换目录」。