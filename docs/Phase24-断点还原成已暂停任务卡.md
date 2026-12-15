# Phase24：断点还原成「已暂停」任务卡

## 背景

Phase23 之后，没下完的文件只出现在任务页底部单独一块「可续传」里：

- 重开客户端要逐个点「继续下载」，会话一多就是十来次点击；
- 那次点击会顺手把页面滚回顶部（`scrollTo({top:0, behavior:"smooth"})`），正在看的任务卡直接被顶走；
- 同一份进度在两处出现，看着像重复。

用户要求：删掉这个分类，重开客户端后直接点「全部继续」就能把所有没下完的接着下，点「继续下载」不许滚屏。

## 改动

### 后端：启动时把断点还原成普通任务卡

`internal/download/manager.go` 新增 `RestoreResumable() int`：

- 读断点表，按 `ChatID|Dir` 分组，一个会话一个目录一张卡；
- 任务 ID 规范成 `resume-<chatID>-<清洗后的目录>`，已存在同 ID 任务则跳过（幂等，重复调用不长第二张卡）；
- 状态直接是 `TaskPaused`，`Files` 逐条填 `Downloaded=断点字节 / Total=文件大小 / Status=StatusPaused`，汇总 `DownloadedBytes / TotalBytes / ResumeBytes`；
- 临时文件已丢失的断点顺手删记录（没续传价值，留着只会长出一张永远 0% 的卡）。

`main.go` 在设置服务之后、`application.New` 之前调用一次，所以窗口一打开任务页里就是「已暂停」卡。

### 后端：删暂停卡时连断点一起清掉

`Remove(taskID)` 原来只删内存里的任务，`paused` 的卡删掉后重开客户端又会从断点表长回来。现在删暂停任务时会调 `discardPartialsOf(items)`，按 `(chatID, messageID)` 匹配断点记录，删记录 + 删 `.tmp`。

### 前端：删掉「可续传」整块

`frontend/src/pages/TasksPage.tsx`：

- 移除 `partials` 状态、`pageRef`、3 秒轮询 `loadPartials`、`resume()`／`discard()`、`ownedKeys`／`visiblePartials` 以及整块「可续传」卡片；
- 空态判据改回 `tasks.length === 0`；
- 补一个只拉 `downloads.list()` 的挂载 effect，保证刚打开就能看到还原出来的卡。

滚屏跳动的来源（续传按钮里的 `scrollTo`）随整块一起消失，现在点「继续／全部继续」只在当前卡上改状态。

## 验证

新增两个单测（`internal/download/manager_test.go`，内存版 `PartialStore`）：

- `TestRestoreResumableGroupsPausedTasks`：4 条断点 → 按会话+目录还原成 2 张 `已暂停` 卡（其中一张 2 个条目、60/120 字节），临时文件已丢失的那条被清掉；再调一次返回 0，不会重复长卡。
- `TestRemovePausedTaskDropsPartials`：删掉暂停卡后断点记录与 `.tmp` 都被清掉，任务列表归零。

真机（独立数据目录，不动日常配置；用 `抖阴浏览器.apk`／`无极分享社10.0正式版.apk` 做样本）：

1. 勾 2 个文件下载到 43%（4.0 MB / 9.2 MB）点「全部暂停」，关掉客户端；
2. 重开 → 任务页直接出现一张「已暂停」卡，进度 4.0 MB / 9.2 MB、43%，页面里已经看不到「可续传」那一块；
3. 点「全部继续」→ 同一张卡变「下载中」，页面没有回滚，9 秒后到 9.2 MB / 9.2 MB「已完成」，完成 1/1。

证据：`docs/evidence/F24-重开客户端出现已暂停卡.png`、`F24-全部继续后原地续下完成.png`。

## 取舍

- 还原粒度是「会话 + 目录」一卡，而不是一文件一卡：一卡里能一次看全会话的进度，点一次「全部继续」就整组续上。要改成按文件只需换分组 key。
- 后端的 `ListPartials / ResumePartial / DiscardPartial` 与 `api.ts` 对应方法暂时保留（不再有 UI 调用），留着方便以后做「单独丢弃某个断点」；相关 CSS 也留着，无副作用。