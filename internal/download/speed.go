package download

import "time"

// 速度口径统一在这里算：文件速度和任务速度都来自同一套「按 200ms 桶累加、取最近几秒平均」，
// 不再一边用 250ms 瞬时 EMA、一边用 10 秒累计窗口。之前两种口径并存，出现过
// 「两个文件各显示 1.9 MB/s、任务合计只有 807 KB/s」「进度条百分比也跟着偏」。
const (
	// speedBucket 是字节增量的落桶粒度。
	speedBucket = 200 * time.Millisecond
	// speedMeterWindow 是算平均速度的回看窗口。
	//
	// 限速下载时一个 1 MB 分块可能要三四秒才落盘，窗口太短会只剩一两个桶，
	// 读数在 0 和峰值之间来回跳；5 秒既覆盖住一次落盘，又能在一秒内变两次。
	speedMeterWindow = 5 * time.Second
)

// speedBucketState 是一个桶里累计的增量。
type speedBucketState struct {
	at    time.Time
	bytes int64
}

// speedMeter 把字节增量按时间分桶，据此算最近 speedMeterWindow 的平均速度。
type speedMeter struct {
	buckets []speedBucketState
	lastAt  time.Time
}

// Add 记一笔增量。
func (m *speedMeter) Add(delta int64, at time.Time) {
	if delta < 0 {
		delta = 0
	}
	m.lastAt = at

	slot := at.Truncate(speedBucket)
	if n := len(m.buckets); n > 0 && m.buckets[n-1].at.Equal(slot) {
		m.buckets[n-1].bytes += delta
		return
	}
	m.buckets = append(m.buckets, speedBucketState{at: slot, bytes: delta})
	m.trim(at)
}

// trim 丢掉窗口外的桶。
func (m *speedMeter) trim(now time.Time) {
	cut := 0
	for cut < len(m.buckets) && now.Sub(m.buckets[cut].at) > speedMeterWindow+speedBucket {
		cut++
	}
	if cut > 0 {
		m.buckets = append(m.buckets[:0], m.buckets[cut:]...)
	}
}

// Rate 返回最近窗口内的平均速度（字节/秒）。
func (m *speedMeter) Rate(now time.Time) float64 {
	if len(m.buckets) == 0 {
		return 0
	}
	// 一个窗口都没收到新字节，说明断流了，直接归零，别挂着旧读数。
	if m.lastAt.IsZero() || now.Sub(m.lastAt) > speedMeterWindow {
		return 0
	}

	var sum int64
	oldest := time.Time{}
	for _, b := range m.buckets {
		if now.Sub(b.at) <= speedMeterWindow+speedBucket {
			if oldest.IsZero() {
				oldest = b.at
			}
			sum += b.bytes
		}
	}
	if sum <= 0 || oldest.IsZero() {
		return 0
	}

	// 分母取「窗口内最早一块到现在的时长」：刚起速或刚续传时只有一两块，
	// 用满 5 秒当分母会把真实速度压掉一半；同时又给 1 秒下限，
	// 避免只有 200ms 数据时算出一个夸张的峰值。
	span := now.Sub(oldest)
	if span > speedMeterWindow {
		span = speedMeterWindow
	}
	if span < time.Second {
		span = time.Second
	}
	return float64(sum) / span.Seconds()
}

// Reset 在续传、暂停后继续等场景清空历史，避免把暂停期间的间隔算进平均。
func (m *speedMeter) Reset(at time.Time) {
	m.buckets = m.buckets[:0]
	m.lastAt = at
}
