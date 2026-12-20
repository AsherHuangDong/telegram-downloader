# Phase33：重启不再合并任务卡 + 下载目录可自定义（不再弹文件管理器）

本轮两个反馈：

1. 「重启有时候会出现任务合并，之前本来是单独下载的文件，后面继续下载后，就开始合并到一个任务了」
2. 「链接与导出那里，单个文件和批量下载都需要打开文件管理器，支持自定义下载目录」

---

## 一、重启后任务卡被合并

### 根因

断点还原一直是按 `会话 ID + 下载目录` 分组的（Phase24 为了少刷出一堆零散卡片这么设计）。
所以只要两个文件是同一个会话、下到同一个目录——哪怕当初是两次独立的下载、两张任务卡——重启后都会被并成一张。

### 改法

- 断点记录里带上任务 ID：`download.PartialRecord.TaskID`，落库时由 `partialOf` 从 `Elem.TaskID` 写入。
- SQLite `download_partial` 新增 `task_id` 列；`history.go` 里用新增的 `ensureColumn`（查 `PRAGMA table_info` 后 `ALTER TABLE`）做就地迁移，迁移版本记为 3，老库直接升，不需要删库。
- `service/partial_adapter.go` 双向透传 `TaskID`，store 层 `SavePartial` / `ListPartials` 读写该列。
- `Manager.RestoreResumable` 的分组键改成**任务 ID**，一个原任务还原成一张卡、条目数不变。
- 还原出来的任务 ID 稳定为 `resume-<sha1 前 5 字节 hex>`（新加 `shortHash`），所以重启多次也不会每次换 ID、更不会重复建卡。

### 老数据的边界

老版本写下的断点没有 `task_id`。这部分仍按「会话 + 目录」合并还原（`legacy|chatID|dir` 分组），否则一升级就会炸出几十张单文件卡。
只有**新版本写入的断点**才按任务分开。想彻底分干净，把旧的未完成任务跑完或取消一次即可。

### 验证

- 单测：`TestRestoreResumableKeepsTasksSeparate`（两个任务 + 一条重复条目 → 还原 2 张卡、各自 1 条、再跑一次不重复建卡、ID 稳定）；store 的 `TestSavePartialUpsertsByTmpPath` 增加 `task_id` 落库断言。
- 真机（沙箱数据目录 + 复用登录态）：同一会话、同一目录分两次各下一个文件，下到 1 MB 后暂停，然后新建 `Manager` 模拟重启：

```
任务 task-1-97600 条目 1-2.mp4
任务 task-2-97600 条目 1-4.mp4
重启还原任务数 = 2
  卡 resume-0759d6d29b：1 个条目 已下载=3.0 MB
  卡 resume-a7d657d27e：1 个条目 已下载=2.0 MB
PASS
```

---

## 二、下载目录可自定义，不再每次弹系统文件管理器

排查后发现，「每次弹另存为」的真正来源是**消息页**（`MessagePage.tsx` 的 `saveOne()`：单条下载、只勾 1 个、播放器里下载、相册单条快捷下载），链接与导出页其实早就不弹了。两个页面一起收拾：

### 消息页

- `saveOne(msg, customName, askPath)`：默认**直接下到当前下载目录**，不再走 `dialogs.saveFile`；只有名字真改过才带 `customName`。
- `start()`：删掉「只选 1 个就另存为」的分支，统一落到 `dir || defaultDir`（顺手修掉了原来写反的 `defaultDir || dir`）。
- 相册的 `quickDownload` 单条同样直接下目录。
- 行内新增「另存为」小按钮（`MessageRow.onSaveAs`，仅在单条媒体时出现），需要挑路径才点它，走系统窗口。

### 链接与导出页

- 下载目录用 `localStorage` 持久化（键 `td.link.dir`），重启后仍是上次的目录。
- 输入框可以直接打字输路径，也可以点「浏览…」选目录。
- 提示文案写明：单条下载和批量下载都不会再弹系统窗口。

---

## 三、构建与自测

- `go build ./...` 通过；`wails3 task build` 出 `bin/telegram-downloader.exe`（2026/12/20 12:33:09，50,907,648 字节）；`npx tsc --noEmit` 无错；`go test ./internal/download/ ./internal/store/ ./internal/telegram/` 全绿。
