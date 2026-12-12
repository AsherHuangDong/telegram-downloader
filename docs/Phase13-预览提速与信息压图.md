# Phase13：预览提速、信息压图、搜索命中头像与视频清晰度

本轮处理 4 条反馈：单文件信息压在缩略图上、左栏搜索结果改显示会话头像、视频播放支持清晰度切换、图片加载慢/滑动卡死。

## 一、能力映射

| 用户诉求 | 实现 | 证据 |
| --- | --- | --- |
| 单个文件信息直接显示在缩略图上，不占底部一行 | 单图/单视频消息里去掉底部 `.media-row`，文件名 + 大小 + 分辨率 + 时间压到图上的 `.media-overlay` | `F13-媒体浮层信息.png` |
| 左栏搜索结果不要消息缩略图，要频道/群聊头像 | `HitAvatar` 用 `chats.avatar(chatId)` 真实头像，44px 圆形；头像取不到才回落到 📢 | `F13-搜索命中会话头像.png` |
| 视频播放支持选择分辨率（有就选，没有就算了） | `AltDocs()` 按「宽×高」去重（同一分辨率只留体积最小的，剔掉原画与同分辨率版本），标签用真实分辨率 `1920×1080` 而不是固定的 `720p`；播放器顶部按钮自动换行，不挤占「下载/关闭」 | `F13-应用内播放.png`（该测试片无多清晰度，按钮按设计不出现）；去重与排序由 `alt_test.go` 覆盖 |
| 图片加载太慢、黑屏久、滑动卡顿 | ① 新增 `/thumb/` 缩略图端点，只取 Telegram 已生成的照片缩略尺寸；② 消息列表不再挂 `<video>`；③ 缩略图并发限 6、内存缓存 800 条；④ `useInView` 懒加载 + 离开视口卸载 `<img>`，把解码内存压在可见范围 | 实测见下 |
| 搜索框清空按钮 | 修掉左栏搜索框宽度溢出面板导致按钮画在面板外、点不到的 bug（固定 300px），静态资源加 `?v=` 破除 WebView2 缓存 | `F13-搜索框清空按钮.png` |

## 二、实现结构

**后端**

- `internal/telegram/thumb.go`：`MediaThumbBytes(ctx, chatID, messageID, maxW)`，在照片的 `m/s/x/y/w` 与文档 `thumbs` 里挑「不小于 maxW 的最小尺寸」；只接受 `*tg.PhotoSize` 且 `Size>0`，避免 stripped/path 占位尺寸取出非图片字节（那会导致回落原图、黑屏数秒）；单张上限 2MB。
- `internal/telegram/alt.go`：`AltDocs()` 读 `alt_documents`，按「宽×高」去重（同一分辨率只留体积最小的一个）、剔掉原画自己以及与主文件同分辨率的版本、按像素数从大到小排；标签直接用真实分辨率 `1920×1080`，拿不到尺寸才退回体积；`ResolveAltMedia()` 按 docID 还原 `tmedia.Media`，文件名优先用 `DocumentAttributeFilename`。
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
- **清晰度列表按「宽×高」归并**：Telegram 的 `alt_documents` 会把同一分辨率的不同编码各列一条，界面上原本会出现 `1080p / 1080p / 720p / 720p …` 和一堆「其它」。现在同分辨率只留体积最小的一个、剔掉原画与同分辨率版本，按钮直接显示 `1920×1080` 这样的真实分辨率，选中后标题行会显示这一版的实际体积，按钮过多时自动换行不压到操作按钮。
- **缺少真实多清晰度样本可复验**：`playtest.mp4` 与短剧频道的视频都没有 `alt_documents`，只验证了「无变体不显示」这条路径；去重、排序、标签规则由 `internal/telegram/alt_test.go` 覆盖（含重复分辨率、原画自身、与主文件同分辨率、无尺寸四种情况）。
- **缩略图上限 2MB、并发 6**：极端大图会回落到原图预览；并发调高会拖慢 Telegram 侧限速，保持保守值。