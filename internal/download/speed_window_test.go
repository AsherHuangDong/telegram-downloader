package download

import (
	"testing"
	"time"
)

// TestOnFileProgressSpeedWindow 验证连续分块后任务速度是窗口平均，而不是 0。
func TestOnFileProgressSpeedWindow(t *testing.T) {
	m := NewManager(Options{})
	const taskID = "task-speed"
	m.tasks[taskID] = &Task{
		ID:     taskID,
		Status: TaskRunning,
		Total:  1,
		Files: []FileProgress{
			{TaskID: taskID, ChatID: 1, MessageID: 2, Status: StatusDownloading},
		},
	}
	m.snapshotDownloaded[taskID] = make(map[string]int64)
	m.fileSpeed[taskID] = make(map[string]float64)

	var downloaded int64
	for i := 0; i < 12; i++ {
		downloaded += 300 * 1024 / 5 // 每 200ms 约 60 KB，即 300 KB/s
		m.onFileProgress(taskID, FileProgress{
			TaskID: taskID, ChatID: 1, MessageID: 2,
			Downloaded: downloaded, Total: 16 << 20,
			Speed: 300 * 1024, Status: StatusDownloading,
		})
		time.Sleep(200 * time.Millisecond)
	}

	task := m.tasks[taskID]
	if task.Speed < 200*1024 || task.Speed > 420*1024 {
		t.Fatalf("task speed = %.0f B/s, want about 300 KB/s", task.Speed)
	}
	if len(task.speedSamples) < 2 {
		t.Fatalf("speed samples = %d, want >= 2", len(task.speedSamples))
	}
}

// TestWindowSpeedSparseSamples 复现限速下载的真实样点分布：
// 一块要 3 秒多才落盘，最近的 4 秒窗口里只剩一个样点，速度也不能是 0。
func TestWindowSpeedSparseSamples(t *testing.T) {
	now := time.Now()
	samples := []speedSample{
		{Bytes: 6 << 20, At: now.Add(-6800 * time.Millisecond)},
		{Bytes: 7 << 20, At: now.Add(-3400 * time.Millisecond)},
		{Bytes: 8 << 20, At: now},
	}
	got := windowSpeed(samples, now)
	// 6.8 秒内进了 2 MB
	want := float64(2<<20) / 6.8
	if got < want*0.9 || got > want*1.1 {
		t.Fatalf("sparse windowSpeed = %.0f B/s, want about %.0f", got, want)
	}
}

// TestWindowSpeedHoldsBetweenChunks 两次落盘之间的几秒里，读数不能一秒一秒往下掉。
func TestWindowSpeedHoldsBetweenChunks(t *testing.T) {
	start := time.Now()
	samples := []speedSample{
		{Bytes: 10 << 20, At: start},
		{Bytes: 11 << 20, At: start.Add(3 * time.Second)},
	}
	first := windowSpeed(samples, start.Add(3*time.Second))
	for i := 1; i <= 3; i++ {
		now := start.Add(3*time.Second + time.Duration(i)*time.Second)
		got := windowSpeed(samples, now)
		if got != first {
			t.Fatalf("speed drifted from %.0f to %.0f after %ds idle", first, got, i)
		}
	}
	if first < 300*1024 || first > 380*1024 {
		t.Fatalf("speed = %.0f B/s, want about 341 KB/s", first)
	}
}

// TestWindowSpeedStalled 断流超过 6 秒后速度必须归零，不能一直挂着旧读数。
func TestWindowSpeedStalled(t *testing.T) {
	now := time.Now()
	samples := []speedSample{
		{Bytes: 1 << 20, At: now.Add(-12 * time.Second)},
		{Bytes: 2 << 20, At: now.Add(-8 * time.Second)},
	}
	if got := windowSpeed(samples, now); got != 0 {
		t.Fatalf("stalled windowSpeed = %.0f, want 0", got)
	}
	if got := windowSpeed(nil, now); got != 0 {
		t.Fatalf("empty windowSpeed = %.0f, want 0", got)
	}
	if got := windowSpeed([]speedSample{{Bytes: 9 << 20, At: now}}, now); got != 0 {
		t.Fatalf("single sample windowSpeed = %.0f, want 0", got)
	}
}

// TestOnFileProgressHighFrequency 复现不限速的场景：分块回调几十毫秒一次。
// 采样必须按时间稀疏化，否则窗口跨度不足 1 秒，界面会显示 0 B/s。
func TestOnFileProgressHighFrequency(t *testing.T) {
	m := NewManager(Options{})
	const taskID = "task-fast"
	m.tasks[taskID] = &Task{
		ID:     taskID,
		Status: TaskRunning,
		Total:  1,
		Files: []FileProgress{
			{TaskID: taskID, ChatID: 3, MessageID: 4, Status: StatusDownloading},
		},
	}
	m.snapshotDownloaded[taskID] = make(map[string]int64)
	m.fileSpeed[taskID] = make(map[string]float64)

	var downloaded int64
	// 每 10ms 约 3 KB（≈ 300 KB/s），跑 1.6 秒。
	for i := 0; i < 160; i++ {
		downloaded += 3 * 1024
		m.onFileProgress(taskID, FileProgress{
			TaskID: taskID, ChatID: 3, MessageID: 4,
			Downloaded: downloaded, Total: 64 << 20,
			Speed: 300 * 1024, Status: StatusDownloading,
		})
		time.Sleep(10 * time.Millisecond)
	}

	task := m.tasks[taskID]
	if task.Speed < 150*1024 || task.Speed > 450*1024 {
		t.Fatalf("high-frequency speed = %.0f B/s, want about 300 KB/s", task.Speed)
	}
	if len(task.speedSamples) > 12 {
		t.Fatalf("speed samples = %d, want throttled to ~8", len(task.speedSamples))
	}
}
