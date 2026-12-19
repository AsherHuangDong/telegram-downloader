package download

import "time"

// 速度口径与 tdl 终端进度条保持一致：累计字节 ÷ 起算到现在的时长。
//
// tdl 的终端进度用 jedib0t/go-pretty 的 progress.Tracker 渲染，它的速度就是
// 「当前累计值 ÷ 从开始到现在的时长」（render.go 的 renderTrackerStatsSpeed：
// t.Value() / time.Since(t.timeStart)），每次刷新重算一次。因为是全程平均，
// 单块数据迟一点到、一次突发快一点，只会让它轻微挪动，不会像窗口平均那样
// 上下跳；总字节和总用时都是真实的，所以读数本身也是准的。
//
// 之前这里用「最近 5 秒窗口」，读数会随着分块到达的节奏抖；改成累计平均后，
// 文件速度 = 已达字节 / 用时，任务速度 = 各在跑文件速度之和，两个数字天然自洽，
// ETA 也用同一个速度算，界面上再不会出现「两文件各 1.9 MB/s、合计 807 KB/s」。
type speedAverage struct {
	// base 是起算时的字节数。续传时不是 0，不能把续传前已下载的部分算进速度。
	base int64
	// start 是起算时刻。
	start time.Time
}

// Reset 从 at 时刻、已下载 downloaded 字节处开始计时。
func (a *speedAverage) Reset(at time.Time, downloaded int64) {
	a.base = downloaded
	a.start = at
}

// Rate 返回平均速度（字节/秒）。
func (a *speedAverage) Rate(downloaded int64, now time.Time) float64 {
	if a.start.IsZero() {
		return 0
	}
	done := downloaded - a.base
	if done <= 0 {
		return 0
	}
	elapsed := now.Sub(a.start)
	// 起步不到 1 秒按 1 秒算：终端那边也是不足 1 秒先不显示速度，
	// 否则分母极小，几十毫秒落一块就会算出几倍的假峰值。
	if elapsed < time.Second {
		elapsed = time.Second
	}
	return float64(done) / elapsed.Seconds()
}
