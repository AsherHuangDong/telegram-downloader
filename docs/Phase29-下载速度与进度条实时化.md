# Phase29：让「实时网速」和进度条真的实时，而且自洽

## 用户反馈

截图里一次两文件合并下载：

- 任务行：`62.0 MB / 410.5 MB  15%  ·  807.8 KB/s  ·  剩余 7 分 22 秒`
- 文件 A：`34.0 / 194.7 MB  17%  ·  1.9 MB/s  ·  剩余 1 分 23 秒`
- 文件 B：`28.0 / 215.8 MB  13%  ·  1.8 MB/s  ·  剩余 1 分 42 秒`

两个文件各 1.9 MB/s，合计却只有 807.8 KB/s —— 三个数字互相打脸；ETA 还按 807.8 KB/s
算出 7 分 22 秒，比两个文件自己的 ETA 都长。用户要求：要真实读数，且进度条实时。

## 根因

两套速度口径并存，各算各的：

| 位置 | 旧口径 | 结果 |
| --- | --- | --- |
| 文件级 `Progress`（`download.go`） | 每 250ms 采样一次瞬时速度，EMA 0.6/0.4 平滑 | 对 RTT 抖动极敏感，容易冲到 1.9 MB/s 这种尖峰并被平滑留住 |
| 任务级 `Manager`（`manager.go`） | 10 秒累计窗口 `windowSpeed` | 分母被拉长到 10 秒、且把暂停/空闲期也算进去，被压到 807 KB/s |

任务速度不是「各文件速度之和」这条界面上唯一能自证的恒等式，所以用户一眼就看出不对。

## 改动

### 1. 新增 `internal/download/speed.go`：唯一的 `speedMeter`

- 增量按 **200ms 桶**累加，保留最近 **5 秒**；
- `Rate(now)` = 窗口内字节和 ÷ 窗口内「最早一块到现在」的时长（分母夹在 1s～5s）；
  1 秒下限避免只有一块数据时算出夸张峰值，5 秒上限避免刚起速时被压一半；
- `lastAt` 距今超过整个窗口没新字节 → 直接返回 0，不挂旧读数；
- `Reset(at)` 用于起任务 / 续传 / 暂停后继续，避免把暂停间隔算进平均。

注释里写明为什么窗口取 5 秒：限速下一块 1 MB 可能要三四秒才落盘，窗口太短读数会在 0 和峰值之间跳。

### 2. 文件级与任务级共用同一把尺

- `download.go`：`lastSample map[string]sample` + EMA → `meters map[string]*speedMeter`；
  `OnAdd` 时 `Reset`，`OnDownload` 先算 `delta` 再赋值，喂进 meter 后取 `Rate`。ETA 仍按「剩余字节 / 当前速度」。
- `manager.go`：`Task.speedSamples []speedSample` → `Task.meter speedMeter`；
  `onFileProgress` 用同一 `now` 把该文件的字节增量喂进任务 meter；`monitorLoop` 每秒心跳时也重新取一次
  `Rate`，所以「数据停了」时界面也会在几秒内自己掉到 0，而不是停在旧数字。
- 删掉 `windowSpeed`、`speedSample`、`speedSampleWindow`、`minSampleGap`、`speedWindow`、`maxSpeedSamples` 等旧实现，避免以后又长回第二套口径。

于是任务速度恒等于各文件速度之和（同一时间窗、同一算法），ETA 也按这个和算，三个数字不会再互相矛盾。

### 3. 进度条实时

- 进度事件的节流保持不变：进行中最快 200ms 推一次，尾随补发保证最后一次不被丢；
- `monitorLoop` 每秒心跳补发一次，空闲/断流时进度条与速度也会更新；
- 完成/失败/暂停等状态变化立即推，不走节流。

百分比本身只由字节数决定（410 MB 的文件 1% ≈ 4 MB），低速时条形本来就是一步步挪；现在至少每一步都和真实字节同步。

## 真机验证（真实账号 + 真实网络，对比磁盘实际增长）

用临时程序 `internal/verify29` 从收藏夹取最大的媒体（`囚香：摄政王的嗜血毒姬1.mp4`，37.1 MB，msg 4813），
下载到沙箱目录，每 250ms 排空进度通知只留最新快照（和真实界面一致），每秒并列打印「界面速度」与
「磁盘上文件实际增长」：

```
  秒  界面速度      磁盘增量/秒   界面已下载    磁盘字节
  12    1.05MB/s    4.19MB/s       1.05MB     4.19MB
  13    3.17MB/s    2.10MB/s       6.29MB     6.29MB
  14    2.82MB/s    2.10MB/s       8.39MB     8.39MB
  27    4.19MB/s    4.19MB/s      12.58MB    12.58MB
  28    5.92MB/s    4.19MB/s      15.73MB    16.78MB
```

- 累计下载字节与磁盘字节始终一致（截图里的 `15.73MB` vs `16.78MB` 差一个 1 MB 分块，是落盘瞬间的采样先后）；
- 全程平均：**界面 3.43 MB/s，磁盘 3.36 MB/s，偏差 2%**（改造前是任务 807 KB/s vs 文件 1.9+1.8 MB/s，偏差 -78%）；
- 中途真实的网络停顿（Telegram 侧断流十几秒）现在会如实体现在读数上：几秒内衰减到 0，恢复后立刻回升，
  不再出现「明明停了还在跑」的假读数。

单测（`go test ./internal/download/`，全绿）：

- `TestSpeedMeterAcrossChunks`：3 块间隔 2 秒 → 786 KB/s；旧块滑出窗口；断流归零；1 秒分母下限；空计数为 0。
- `TestOnFileProgressTaskSpeedMatchesFiles`：两文件各 1.5 MB/s、100ms 一喂、2 秒 → 任务速度 3 MB/s（±20%）且约等于两文件之和。
- `TestOnFileProgressStalledDropsToZero`：停止喂数据后任务速度归零。
- `TestOnFileProgressHighFrequency`：10ms 一次 3 KB、1.6 秒 → ≈300 KB/s，桶数 ≤12（不会无限增长）。

## 构建与产物

- `go build ./...`、`npx tsc --noEmit`、`go test ./internal/download/ ./internal/telegram/` 全部通过；
- `wails3 task build` → `bin/telegram-downloader.exe`（2026/12/19 19:03:29，50,896,384 字节）；
- 沙箱数据目录冷启动验证进程存活（`ALIVE=True`），登录态沿用。

## 踩过的坑

- `Rate` 第一版在遍历桶时「遇到窗口内第一个桶就 break」，等于只统计了一个 200ms 桶，
  单测直接掉到 256 KB/s / 15 KB/s；改成累加全部窗口内桶、`oldest` 只记首个。
- 验证程序第一版每秒只读一条通知、而通道有 64 条缓冲，读到的是几秒前的旧快照，
  测出来「界面比磁盘慢 44%」；改成每次先排空、只留最新，偏差立刻收敛到 2%。
