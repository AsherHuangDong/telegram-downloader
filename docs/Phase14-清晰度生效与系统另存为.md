# Phase14：视频清晰度真正切换 + 下载改走系统「另存为」

本轮处理两条反馈：① 切换分辨率后画质没有任何区别；② 下载不要再在客户端里自建「目录 + 文件名」表单，改成弹系统「另存为」（在文件目录里选路径、输文件名）。

## 一、能力映射

| 用户诉求 | 实现 | 证据 |
| --- | --- | --- |
| 切换清晰度画质没区别 | 根因是服务端 `mediaResolver` 只实现了 `ResolveMedia`，没实现 `serve.AltResolver`。`handleFile` 里 `s.resolver.(AltResolver)` 类型断言失败后**静默忽略** `?alt=`，永远返回主文件。补上 `ResolveAltMedia`，并加编译期断言 `var _ serve.AltResolver = mediaResolver{}` 防止回归 | `F14-清晰度接口生效.txt`（同一 URL 带 `?alt=` 返回 404 清晰度错误，不带返回 200/346421 字节） |
| 清晰度参数被忽略时没有任何提示 | alt 分支改为**先解析指定版本、再解析原文件**；解析器不支持时返回 501「当前服务不支持清晰度切换」，解析失败返回 404，不再退回主文件冒充成功 | 同上 |
| 不同清晰度可能连容器都不同（mp4/mkv），按主文件名给 Content-Type 会让 `<video>` 拒播 | alt 命中后 `name = media.Name`，Content-Type 跟着实际文件走 | 代码 |
| 切源后 WebView 可能复用旧缓冲 | `<video key={activeVariant || url}>`，切清晰度时重建元素 | 代码 |
| 下载别再在客户端里设置目录和文件名 | 删除 `dlDialog` 弹窗（目录输入 + 选择… + 文件名 + 开始下载），单文件下载直接调 Wails `app.Dialog.SaveFile()`；默认目录、原文件名预填，用户自己改 | `F14-系统另存为.png` |
| 按对话框选的路径原样落盘（不改名、不加后缀） | `download.ItemSpec` 新增 `TargetPath`；`prepareOne` 在指定路径时跳过命名模板、`UniquePath` 去重、`skip-same`、会话子目录，直接写 `<目标>.tdlpart` 再 rename 覆盖 | `F14-另存为完成.png` + 历史表记录 |
| 批量下载维持原行为 | 多选/相册仍走默认下载目录 + 原始文件名，不逐个弹窗 | 代码 |

## 二、实现结构

**后端**

- `internal/service/servelocal.go`：`mediaResolver` 补 `ResolveAltMedia(ctx, chatID, messageID, docID)`，转发到 `telegram.Client.ResolveAltMedia`；顶部加编译期断言，方法被删掉会直接编译失败。
- `internal/serve/serve.go`：`handleFile` 改成「有 `alt` 就只解析那一版」；解析器不支持返回 501、该版本失效返回 404；命中后用该版本自己的文件名决定 Content-Type。
- `internal/download/manager.go`：`ItemSpec.TargetPath`（`omitempty`）；`prepareOne` 里 `explicit := TargetPath != ""`，此时 `targetDir = filepath.Dir(TargetPath)`、`saveName = filepath.Base(TargetPath)`，目录不存在自动创建，临时文件按 `O_TRUNC` 打开（系统对话框已确认覆盖），完成后 rename 覆盖目标；`skip-same` 与子目录对显式路径不生效。
- `internal/service/download.go`：`DialogService.SaveFile(title, defaultDir, defaultName)`，`app.Dialog.SaveFile()` + `SetMessage/SetDirectory/SetFilename/CanCreateDirectories`（Wails v3.1.0 的 SaveFile 结构体没有 `SetTitle`，标题走 `SetMessage`）；用户取消返回空串 + nil。
- `wails3 generate bindings -clean -ts -i`：12 services / **63** methods / 54 models（新增 `DialogService.SaveFile`，`ItemSpec` 多一个 `targetPath`）。

**前端**

- `src/api.ts`：`dialogs.saveFile(title, defaultDir, defaultName)`，取消返回空串。
- `src/pages/MessagePage.tsx`：删掉 `dlDialog`/`dlBusy` 状态、`confirmSingleDownload`、`pickDialogDir` 与整段弹窗 JSX；新增 `saveOne(msg)` —— 弹系统另存为 → 拆出目录与文件名 → `onStartDownload(folder, [{..., targetPath: target}])` → toast「已加入下载队列：文件名」。消息行的「下载」、多选后只剩 1 个文件、播放器里的「下载」三条入口统一走它；相册/多选仍走默认目录。播放器 `<video>` 加 `key`。

## 三、真机自测

环境：本机 Windows，真实账号，`TD_GUI_DATA_DIR=D:\tools\moltbot\tmp\TDfresh\data`，默认下载目录 `C:\Users\黄东\Downloads\Telegram Desktop`。

- **系统另存为**：jam smith → `playtest.mp4` 行点「下载」，弹出 Windows「另存为」，目录为默认下载目录、文件名为 `playtest.mp4`，客户端内没有任何自建表单（`F14-系统另存为.png`）。
- **原样落盘**：把文件名改成 `sa-wall3.jpg` 保存 → 新建文件 `CreationTime 6:23:59`、62,849 字节，MD5 `601E1C4A…F5CD` 与源 `wall3.jpg` 完全一致；历史表记录 `message 4820 | wall3.jpg → sa-wall3.jpg | C:\Users\黄东\Downloads\Telegram Desktop\sa-wall3.jpg | completed`，没有被加 `(1)` 后缀、没有进子目录。
- **中文文件名**：同一张图另存为 `中文名-测试.jpg` → 62,849 字节，任务页显示「已完成 · 中文名-测试.jpg · 61.4 KB / 61.4 KB · 100%」并带「打开目录」（`F14-另存为完成.png`），说明中文/长路径经系统对话框回到后端无损。
- **取消不产生任务**：再次点「下载」后按 ESC → 行内 loading 立即消失，无新任务、无新文件。
- **清晰度链路**：`GET /dl/5805061762/4821/playtest.mp4?inline=1` → **200**、346,421 字节、`video/mp4`；同一路径改成 `?inline=1&alt=1` → **404**「无法解析该清晰度（可能已失效）」。修复前这条请求会静默返回 200 的原文件，这正是「切了画质没变化」的直接原因。
- **回归**：消息列表缩略图与浮层信息、`playtest.mp4` 应用内播放（04:04、原生控制条、无清晰度按钮因为该片确实没有 alt 版本）均正常。

## 四、取舍与已知限制

- **仍没有真实多清晰度样本可做「肉眼画质对比」**：`playtest.mp4`、摄徒日記、短剧频道的视频都没有 `alt_documents`。本轮能确证的是「`?alt=` 分支已经真的执行、并按 docID 解析」（404 语义只可能来自新分支），以及「同一 URL 不带 alt 时 200 且字节数正确」。真正的 1080p/720p 画面差异需要用你账号里那条有多清晰度的视频复验——请在你原来那条片子上再切一次，若仍无差异我再抓该片 docID 逐版本比对字节。
- **覆盖同名文件由系统对话框确认**：显式路径下我们直接覆盖，不再二次询问；Windows「另存为」本身会弹「是否替换」，所以不会静默丢文件。
- **显式路径不套命名模板/子目录/`skip-same`**：这是刻意的——用户已经在对话框里定好最终路径，任何二次加工都会违背选择。
- **批量仍然不弹窗**：多选或整条相册下载仍用默认目录 + 原始文件名，避免几十个文件逐个确认。