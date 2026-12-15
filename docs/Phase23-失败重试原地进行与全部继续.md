# Phase23 失败重试留在原任务 + 全部继续要继续全部

## 背景

上一批把「暂停 / 继续」做成了原地重启，但重试还留着老实现：

- `Manager.RetryFailed` / `RetryFile` 都是把失败条目重新 `enqueue`，返回一个新任务 ID，
  于是点一次重试就多一张任务卡。用户点两三次就会堆出好几张内容相同的卡片，
  原来的失败卡还挂在上面，看起来像「重试没生效」。
- 「全部暂停」之后再点「全部继续」，后端只按 `TaskPaused` 逐个 `ResumeTask`，
  偶发失败会被静默跳过（只统计成功数），界面上也没有任何提示，
  于是部分任务一直停在「已暂停」，用户看到的就是「没有继续所有的」。

## 改动

### 后端 `internal/download/manager.go`

- 抽出 `restart(taskID, items)`：同一个任务 ID、同一张任务卡，只把 items 这批文件再跑一遍。
  内部按 `ResumeTask` 原有的顺序执行——先把状态切成「下载中」并推快照，
  再等上一轮 `runDone` 退出（最多 5 秒）、扫磁盘断点、重建 `Items/Files`、
  `limiter.Reset()`、`startRun`。暂停继续与失败重试现在共用这一条路径。
- `RetryFailed` / `RetryFile` 改为调用 `restart`，返回值从「新任务 ID」变成 `error`：
  不再新建任务卡，重试后卡片原地变成「下载中」，失败文件数也随之重新统计。
- `ResumeAll` 对逐个 `ResumeTask` 的失败做一次 150ms 后的补试，
  「全部继续」不会再漏掉一时半会没拉起来的任务；返回的是实际继续成功的数量。
- `windowSpeed` 补一条判定：最新样点如果已经老过整个窗口（10 秒），速度直接归零，
  不再拿很久以前的样点算出一个「看起来还在跑」的读数。

### 服务层与绑定

`DownloadService.RetryFailed / RetryFile` 返回值改为 `*ErrorPayload`，
重新生成 `frontend/bindings/.../downloadservice.ts`；`frontend/src/api.ts` 改用 `unwrapVoid`。

### 前端 `frontend/src/pages/TasksPage.tsx`

- 重试（整卡重试 / 单文件重试）先乐观把该卡切成「下载中」，
  并清掉 `lastKnown` 里记的旧百分比——否则会显示上一轮失败前的进度。
- 「全部继续」若实际继续数与本地看到的暂停数不一致，直接提示
  「还有 N 个任务没能继续，请再点一次「全部继续」」，不再默默跳过。

### 测试

- 新增 `TestRetryFailedReusesTask`：失败任务重试后 `order` 仍只有原任务，
  状态回到 `running`，条目重建为「只剩失败的那一条」。
- 新增 `TestResumeAllResumesEveryPausedTask`：3 个暂停任务点「全部继续」后全部离开 `paused`，
  返回值为 3。
- 修掉 `speed_window_test.go` 里没跟上的 `windowSpeed` 调用（多了一个 `current` 参数），
  并把「分块之间读数不跳变」的断言改成现在的语义：窗口内平滑衰减、不为 0，
  样点老过窗口才归零。

## 验证

真机（`bin\telegram-downloader.exe`，2026/12/15 21:49 构建）：

1. 把下载目录指到一个禁止写入的目录，发起 2 个 apk 的下载 → 任务卡「失败 2 个文件」。
2. 连续点 3 次单文件「重试此文件」→ 侧边「下载任务」徽标始终是 **1**，
   卡片原地变成「1 个文件 / 完成 0/1 · 失败 1」，没有再冒出新的任务卡。
   `docs/evidence/F23-重试三次仍是同一张卡.png`
3. 正常目录下重新发起 2 个 apk（限速 300 KB/s）→ 跑到 30% 点「全部暂停」，
   卡片变「已暂停」；点「全部继续」→ 同一张卡回到「下载中」，
   最后「已完成 2/2 100% 29.6 MB」，全程只有一张卡。
   `F23-全部暂停.png`、`F23-全部继续.png`、`F23-继续后同一张卡跑完.png`

`go build ./...`、`go test ./internal/download/ ./internal/telegram/`、`npx tsc --noEmit` 均通过。

## 已知取舍

- 重试后任务卡的条目会被替换成「本次要重试的那几条」，已完成的文件不再显示在这张卡上
  （文件本身还在磁盘上）。这是为了让进度条与失败数只统计本轮，
  想按原样再下一次请走「重新发起下载」。
- 继续后的一瞬间速度会有一次突发（限速令牌桶在 `limiter.Reset()` 之后补足），
  随后回落到设定上限，不影响实际进度。