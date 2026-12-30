# Phase65：重试后计数与进度条、文件行同一口径

第九轮。只改「点『重试全部失败』之后那几百毫秒」的展示口径：组头「完成 x/y · 失败 n」、进度条、文件行状态三者必须说同一件事。

## 问题是怎么来的

`restart()` 里先把任务切成 `running` 并**立刻推一帧快照**（为了不让界面卡在「失败」上），但把「这一轮的行重置 + 计数清零」放在 goroutine 里，而且要先等上一轮真正退出（最多 5 秒）。于是界面先收到：

```
状态：下载中     行：还是上一轮的「失败」     计数：失败 2
```

等 goroutine 跑到才变成正常状态。中间这段就是「失败与下载中并存」，也是用户看到的「进度和计数不同步」。

另外，旧代码在 goroutine 里把 `task.Files` 整个清空重建：

```go
task.Files = make([]FileProgress, 0, len(items))
task.Total = len(items)      // 3 个文件的组，重试 2 条 → 组头变「完成 0/2」
```

已完成的那个文件被从组里抹掉，组头分母直接从 3 变 2，回头再对不上。

## 改法

1. **计数只有一个来源**：新增 `recount(task)`，`Completed/Failed` 一律按 `task.Files` 的行状态重新数。`onFileProgress` 里原来的 `Completed++ / Failed--` 那套增量逻辑整段删掉，`Pause` 改行状态后也补一次 `recount`。于是「组头数字 = 行状态统计」是恒等式，不可能再各说各话。
2. **行与计数在切状态的同一时刻重置**：新增 `prepareRunRowsLocked`，在 `restart()` 推第一帧快照**之前**同步执行：
   - 本轮要跑的行 → `pending`、`Downloaded=0`、清 `Speed/ETA/Error/Code/Note`；
   - 组里已完成的文件原样保留（它们本来就是这一组的一部分）；
   - `Total = max(len(Items), len(Files))`，分母不再缩水；
   - `DownloadedBytes` 按留下的行重算（已完成的那份仍算数），并把 `snapshotDownloaded / fileSpeed / avgs` 一起换掉，否则「字节不能倒退」的保护会把重试的行钳在旧字节上。
3. goroutine 里不再 `make` 新 `Files`，只补「老任务卡里缺行」的兜底（补一条 `pending` 空行），并保留 `mergeItems` 让整批条目还在。
4. **前端同口径 + 防连点**：`TasksPage.tsx` 的计数改成从 `files` 推（`doneCount/failCount/totalCount`），后端算一遍、前端再算一遍，旧快照也不至于显示矛盾；「重试全部失败」点下去立刻禁用并显示「重试中…」，后端快照一到（`running/pending`）或 5 秒兜底才解锁，防止连点排出两次重试。

## 断言测试（internal/download/retry_counts_test.go）

- `TestRetryFailedPushesBalancedSnapshot`：真实走 `RetryFailed`，从 `Notify` 抓第一帧「下载中」快照，断言 `完成 1/3 · 失败 0`、三行里两行 `pending`。
- `TestRetryCountsSequenceFollowsRows`：3 文件组（1 成功 2 失败）→ 重试 → 逐帧校验「组头失败数 = 行里失败数」「组头完成数 = 行里完成数」「失败与下载中不并存」「完成+失败 ≤ 总数」，最后断言目录里没有残留临时文件、断点表 0 条。

实测序列：

```
完成 1/3 · 失败 2（重试前）
→ 完成 1/3 · 失败 0（点重试后）
→ 完成 1/3 · 失败 0（b 下载中）
→ 完成 2/3 · 失败 0（b 完成）
→ 完成 2/3 · 失败 0（c 下载中）
→ 完成 3/3 · 失败 0（c 完成）
```

第一档是 `1/3` 而不是 `0/3`：组里那个已完成的文件行还在、还显示「已完成」，组头写 0 才是不同口径；`3/3` 这个终点也只有在它被计入时才成立。

## 截图（C:\Users\Public\ui-tel-r9\）

- `r9-tasks-retrying-dpr1.png`：点下去后按钮变「重试中…」并禁用（探针度量 `重试中… disabled=true`，「继续未完成」同时禁用）。
- `r9-tasks-afterretry-dpr1.png` / `r9-tasks-afterretry-dpr15.png`：重试生效后的整组——`下载中 3 个文件`、`完成 1/3`，1 行已完成 + 1 行下载中 + 1 行排队中，**没有「失败」字样**。
