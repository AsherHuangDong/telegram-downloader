# Phase32：「重试此文件」不再把任务打成已取消，并补上「继续未完成」兜底

## 用户反馈

「点击重试此文件，有时会出现取消下载任务。我需要一个兜底的方案：没有下载完的，需要重试的依然可以继续下载。」

## 根因：旧一轮的收尾迟到，把新任务覆盖成了「已取消」

下载任务每一轮都跑在独立 goroutine 里，收尾分三步：`finalize`（关文件、留断点、写行状态）→ `settlePending`（排队中的行落终态）→ `finish`（任务状态落地）。

暂停时 `Pause` 先置 `pausing=true`、状态改「已暂停」，再 `cancel()` 打断这一轮。问题在于：**用户手快，暂停还没收完就点了「重试此文件」**，`restart` 立刻把任务切回「下载中」并把 `pausing` 清成 false。旧一轮这时候才走到收尾，`abortResult` 一看 `pausing == false`，判成「取消」，于是：

- 行状态被 `finalize` 写成「已取消」；
- 排队中的行被 `settlePending` 结算成「已取消」；
- 任务卡被 `finish(TaskCanceled)` 写成「已取消」。

当时唯一的保护是 `resuming` 布尔量，而且只拦「已暂停」一种收尾，拦不住「已取消」。网络读卡住时旧一轮可能拖过 `restart` 的 5 秒等待，甚至在新一轮跑起来之后才收尾，于是表现为「有时」出现。

## 改法：每轮领一个序号，旧序号一律作废

- `Task.runSeq`：`startRun` 每起一轮加一；`restart` 在把状态切回「下载中」的同一把锁里**立刻加一**，让上一轮当场失效。
- `finalize / settlePending / finish / emitFile` 都带上本轮序号：不是最新一轮就直接丢弃（`finalize` 仍会关句柄、留断点，供新一轮续传，只是不写任务状态与历史）。
- 删掉 `resuming` 这个靠猜的布尔量，判定只认序号。
- `drainRetryQueue` 先判断状态再取队列：暂停/取消时不再把「排队中」的重试条目无声吞掉。

## 兜底：继续未完成

- 新增 `ResumeUnfinished(taskID)`：收集任务里**所有非已完成**的条目（失败、已取消、已暂停、排队中），带上磁盘断点原地重跑，已完成的文件不重复下载。
- 单文件 `RetryFile` 接受失败/已取消/已暂停三种行；已完成的行直接拒绝并说明「已经下载完成，无需重试」，避免覆盖成品。
- 任务页：任意终态只要有没下完的行，就出现主按钮「**继续未完成**」；「只重试失败项」保留为次要按钮。行内按钮对失败行显示「重试此文件」，对已取消/已暂停行显示「继续此文件」——以前只认「失败」，任务被打成已取消后界面上就再也找不到继续的入口。

## 验证

单测（`go test ./internal/download/`，全绿）：

- `TestFinishIgnoresSupersededRun`：旧序号 `finish(TaskCanceled)`、旧序号 `settlePending`、旧序号进度上报全部被丢弃，当前序号照常落地；
- `TestRestartInvalidatesPreviousRun`：暂停中点重试后 `runSeq` 立刻递增，旧一轮再收尾也改不回已取消；
- `TestResumeUnfinishedPicksEveryUnfinishedRow`：已取消任务里「已完成 + 已取消 + 失败 + 已暂停」四行，只重跑后三行，整批条目保留；
- `TestResumeUnfinishedRejectsAllCompleted`：全部完成时给明确错误；
- `TestDrainRetryQueueKeepsQueueWhilePaused`：暂停/旧序号都不吞队列。

真机（真实账号两个频道文件，37 MB + 短剧视频）：

```
暂停前：状态=running 已下载=3.0 MB
暂停→重试 之后：状态=running 已下载=4.0 MB     ← 8 秒内没有出现「已取消」
取消后：已下载=4.0 MB
继续后：状态=running 已下载=7.0 MB            ← 从断点续，不是从 0
PASS
```

`go build ./...`、`npx tsc --noEmit`、`wails3 task build` 均通过，exe 已更新（2026/12/20 10:56，50,903,552 字节）。

## 边界

- 单文件重试之后，任务卡只显示这一轮跑的那一行（原有行为）；想一次把所有没下完的拉起来，用「继续未完成」。
- 「继续未完成」按磁盘断点续传，若断点文件已被清理，该行会退化成整文件重下。
