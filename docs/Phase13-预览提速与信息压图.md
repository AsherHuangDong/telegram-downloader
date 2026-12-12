# Phase13：预览提速、信息压图、搜索命中头像与视频清晰度

本轮处理 4 条反馈：单文件信息压在缩略图上、左栏搜索结果改显示会话头像、视频播放支持清晰度切换、图片加载慢/滑动卡死。

## 一、能力映射

| 用户诉求 | 实现 | 证据 |
| --- | --- | --- |
| 单个文件信息直接显示在缩略图上，不占底部一行 | 单图/单视频消息里去掉底部 `.media-row`，文件名 + 大小 + 分辨率 + 时间压到图上的 `.media-overlay` | `F13-媒体浮层信息.png` |
| 左栏搜索结果不要消息缩略图，要频道/群聊头像 | `HitAvatar` 用 `chats.avatar(chatId)` 真实头像，44px 圆形；头像取不到才回落到 📢 | `F13-搜索命中会话头像.png` |
| 视频播放支持选择分辨率（有就选，没有就算了） | `alt.go` 读 `MessageMediaDocument.AltDocuments`，`/file/...?alt=<docID>` 切源，播放器顶部渲染 `viewer-qualities` 按钮；无变体时整行不渲染 | `F13-应用内播放.png`（该测试片无多清晰度，按钮按设计不出现） |
| 图片加载太慢、黑屏久、滑动卡顿 | ① 新增 `/thumb/` 缩略图端点，只取 Telegram 已生成的照片缩略尺寸；② 消息列表不再挂 `<video>`；③ 缩略图并发限 6、内存缓存 800 条；④ `useInView` 懒加载 + 离开视口卸载 `<img>`，把解码内存压在可见范围 | 实测见下 |
| 搜索框清空按钮 | 修掉左栏搜索框宽度溢出面板导致按钮画在面板外、点不到的 bug（固定 300px），静态资源加 `?v=` 破除 WebView2 缓存 | `F13-搜索框清空按钮.png` |

## 二、实现结构

**后端**

- `internal/telegram/thumb.go`：`MediaThumbBytes(ctx, chatID, messageID, maxW)`，在照片的 `m/s/x/y/w` 与文档 `thumbs` 里挑「不小于 maxW 的最小尺寸」；只接受 `*tg.PhotoSize` 且 `Size>0`，避免 stripped/path 占位尺寸取出非图片字节（那会导致回落原图、黑屏数秒）；单张上限 2MB。
- `internal/telegram/alt.go`：`AltDocs()` 读清晰度变体，标签取短边 `%dp`；`ResolveAltMedia()` 按 docID 还原 `tmedia.Media`，文件名优先用 `DocumentAttributeFilename`。
- `internal/telegram/msgcache.go`：原始消息 10 分钟 / 4000 条缓存，`ListMessages` 翻页时预热，缩略图与清晰度解析改走 `rawMessageAt`，避免每张图一次 RPC。
- `internal/serve/serve.go`：`/thumb/<chat>/<msg>?w=` 端点（内存缓存 800 条、`max-age=604800`、并发信号量 6、失败打日志）；`/file/` 增加 `?alt=` 分支。
- `internal/service/player.go`：`Thumb()` 暴露给前端；`Open()` 在视频时填充 `ViewInfo.Variants`。

**前端**

- `MessagePage.tsx`：`thumbUrlCache` 先取缩略图，失败再回落原文件/首帧；`useInView`（rootMargin 800px）返回 `{ref, visible, seen}`，`visible=false` 时不渲染 `<img>/<video>`（离屏卸载，回来靠缓存秒出）；单图消息用 `.media-overlay` 压信息；`MediaViewer` 顶部按 `variants` 渲染清晰度按钮。
- `ChatListPage.tsx`：命中卡改 `HitAvatar` + 文案 + 原文件名/大小/分辨率。
- `style.css`：`.media-frame/.media-overlay/.media-rename-row/.hit-avatar/.viewer-qualities`；搜索框宽度固定与清空按钮定位修正。
- `index.html`：`/style.css?v=15`，避免 WebView2 复用旧 CSS（本次调试中被这个缓存误导过一轮）。

## 三、真机自测

环境：本机 Windows，真实账号，`TD_GUI_DATA_DIR=D:\tools\moltbot\tmp\TDfresh\data`。

- 收藏夹 `@jam_smith` 三条消息：视频首帧 + 图片均带右下角浮层（文件名 / 大小 / 分辨率 / 时间），文案在图下方，底部不再单独占一行。
- 冷启动打开该会话约 7 秒内 3 张图全部出图；切走再切回，1.5 秒内全部出图（缩略图缓存命中）。
- 进程常驻内存 53MB（浏览十余个频道后），滚动文本长频道无卡顿。
- 左栏输入 `#测试标签`：命中 1 条，卡片左侧是 jam smith 的真实头像，右侧文案与 `wall3.jpg 61.4 KB·640×640`；点命中右侧直接打开该会话，不跳转。
- 点开 `playtest.mp4`：应用内播放，带原生控制条；该文件无多清晰度，故不显示清晰度按钮。
- 左栏搜索框输入「ab」出现 ×，点 × 清空；会话内搜索框输入「测试」命中 2 条，点 × 同样清空并回到普通列表。

## 四、取舍与已知限制

- **首图冷启动仍需数秒**：第一次取某张图的缩略尺寸要走一次 Telegram `getFile`，之后进内存缓存。没有再往下做本地磁盘缓存，避免引入失效与清理逻辑；如果后面仍有明显等待，优先加磁盘缓存而不是放弃缩略图。
- **离屏卸载的代价**：滚回上方会重新解码，但走的是内存/浏览器缓存，不会重新请求；换来的是长列表不吃内存。
- **清晰度切换缺少多清晰度样本**：实现按 `AltDocuments` 走，测试素材（`playtest.mp4`、37MB 短剧）都没有变体，只在「无变体不显示按钮」这条路径上验过；有变体的切换逻辑待有真实多清晰度视频时复验。
- **缩略图上限 2MB、并发 6**：极端大图会回落到原图预览；并发调高会拖慢 Telegram 侧限速，保持保守值。