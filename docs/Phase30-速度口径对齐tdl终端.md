# Phase30：速度口径对齐 tdl 终端（累计字节 ÷ 用时）

## 用户反馈

Phase29 改成「200ms 桶 + 最近 5 秒平均」后，用户仍然觉得不对：**他用 tdl CLI 在终端里下载时，速度很稳、进度条也准**，要求按终端那套算法来算。

## 终端到底怎么算的

tdl 的终端进度条不是自己写的，用的是 `jedib0t/go-pretty/v6/progress`，tdl 只负责把字节数喂进 `tracker.SetValue()`。速度由库里算：

```go
// go-pretty progress/render.go: renderTrackerStatsSpeed
timeTaken := time.Since(t.timeStart)
speed := float64(t.Value()) / timeTaken.Seconds()
```

也就是 **累计已下载字节 ÷ 从开始到现在的时长**，每次刷新（约 100～500ms）用当时的值和时长重算一遍。ETA 同样是 `elapsed × 剩余百分比 / 已完成百分比`，等价于「剩余字节 ÷ 这个平均速度」。

这套算法的特点正好对上用户的体感：

- 分母是全部用时，不会因为某一块来晚了就归零；
- 分子是全部字节，不会因为一次突发就冲到峰值；
- 所以读数一路平滑地收敛到真实均值，稳定且准确；
- 任务总速度 = 各文件速度之和（tdl 的 overall speed 就是把活跃 tracker 的 `Value()/elapsed` 加起来）。

Phase29 的 5 秒滑窗虽然不抖了，但本质还是「近期速度」，网络一停顿就会往下掉、一恢复就弹回去，和终端看到的不是一回事。

## 改动

### 1. `speed.go`：`speedMeter` → `speedAverage`

```go
type speedAverage struct {
    base  int64      // 起算时的字节数（续传不是 0）
    start time.Time  // 起算时刻
}
func (a *speedAverage) Rate(downloaded int64, now time.Time) float64
```

- `Rate = (downloaded - base) / (now - start)`；
- 起步不足 1 秒按 1 秒算（终端也是不足 1 秒不显示速度），避免几十毫秒落一块算出几倍假峰值；
- 本轮没有新字节直接 0，不除零。

### 2. 文件级（`download.go`）

`Proc` 里 `meters` → `avgs map[string]*speedAverage`，在 `OnAdd` 用当时的字节数（续传就是断点）建基线，`OnDownload` 每次取 `Rate`。

### 3. 任务级（`manager.go`）

- `Task.meter speedMeter` → `Task.avgs map[string]*speedAverage`，每个文件一条基线，按「会话:消息」索引；
- 基线在这个文件第一次进入 `downloading` 时建立（续传、暂停后继续、失败重试都按当时字节重建），所以不会把断点前那几十兆算成一秒的速度；
- 新增 `refreshSpeeds(task, now)`：逐个在跑文件算 `Rate`，**任务速度 = 各文件速度之和**，ETA = 剩余 ÷ 这个和；
- 进度事件里调用一次，`monitorLoop` 心跳每秒也用新的 `now` 调一次——网络停了，速度会像终端那样一点点往下走，而不是停在旧数字上（心跳因此从读锁改成写锁）。

界面上「文件几兆、合计几百 K」这种自相矛盾从结构上消失了：任务速度就是那几个加起来的。

## 真机验证（两文件并发，真实账号）

```
  秒  任务速度    磁盘/秒    文件速度之和  磁盘累计
   8   1.28MB/s   7.34MB/s      1.28MB/s  12.58MB/s
  11   1.76MB/s   1.05MB/s      1.76MB/s  16.78MB/s
  20   0.90MB/s   0.00MB/s      0.90MB/s  16.78MB/s   ← 网络停，速度缓慢回落
  23   1.16MB/s   6.29MB/s      1.16MB/s  29.36MB/s   ← 恢复，重新爬升
  35   1.00MB/s   0.00MB/s      1.00MB/s  33.55MB/s
最后一份快照：任务 1000271 B/s，文件之和 1000271 B/s，差 0 B/s
```

- 「文件速度之和」与「任务速度」逐秒完全相等（差 0 B/s），不再打架；
- 结束时磁盘共 33.55 MB、耗时约 34 秒，即 0.99 MB/s，界面 1.00 MB/s，误差 1%；
- 磁盘增量是「每 7 秒来一大块」的突发（Telegram 侧限速），以前按窗口算就会在这两种状态之间来回跳；现在读数是一条平滑曲线，和终端里看到的一样。

单测（`go test ./internal/download/` 全绿）：

- `TestSpeedAverageMatchesTerminal`：4 秒 4 MB → 1 MB/s；续传基线只算新字节；起步 1 秒兜底；无新字节为 0。
- `TestOnFileProgressTaskSpeedMatchesFiles`：两文件各 1.5 MB/s → 任务 3 MB/s，且**严格等于**两者之和。
- `TestOnFileProgressStalledDecays`：断流后速度按累计平均缓慢下降、仍为正，ETA 变长（不再跳到 0）。
- `TestOnFileProgressHighFrequency`：10ms 一块 3 KB → ≈300 KB/s，不夸大。
- `TestOnFileProgressResumeRebases`：续传只统计新下的字节（50 MB 起步 + 2 MB 新数据 → ≈2 MB/s，不会算成 52 MB/s）。

## 构建

- `go build ./...`、`npx tsc --noEmit`、`go test ./internal/download/ ./internal/telegram/` 全通过；
- `wails3 task build` → `bin/telegram-downloader.exe`（2026/12/19 19:12:05，50,894,848 字节）。

## 与 Phase29 的关系

Phase29 那条「5 秒滑动窗口」的路线被这一版取代：`speed.go` 里的 `speedMeter`、200ms 桶、窗口常量全部删除，只保留 `speedAverage`。Phase29 文档保留作为过程记录，结论以本文为准。
