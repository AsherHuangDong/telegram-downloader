package download

import (
	"testing"
	"time"
)

// TestOnFileProgressTaskSpeedMatchesFiles 验证任务速度与各文件速度口径一致：
// 两个文件各按 1.5 MB/s 落盘，任务速度就该接近 3 MB/s，
// 而不是「文件几兆、合计几百 K」（两套窗口各算各的时候就会出现）。
func TestOnFileProgressTaskSpeedMatchesFiles(t *testing.T) {
	m := NewManager(Options{})
	const taskID = "task-speed"
	m.tasks[taskID] = &Task{
		ID:     taskID,
		Status: TaskRunning,
		Total:  2,
		Files: []FileProgress{
			{TaskID: taskID, ChatID: 1, MessageID: 2, Status: StatusDownloading},
			{TaskID: taskID, ChatID: 1, MessageID: 3, Status: StatusDownloading},
		},
	}
	m.snapshotDownloaded[taskID] = make(map[string]int64)
	m.fileSpeed[taskID] = make(map[string]float64)

	// 每 100ms 每个文件 150 KB，合计 3 MB/s，跑 2 秒。
	var a, b int64
	for i := 0; i < 20; i++ {
		a += 150 * 1024
		b += 150 * 1024
		m.onFileProgress(taskID, FileProgress{
			TaskID: taskID, ChatID: 1, MessageID: 2,
			Downloaded: a, Total: 32 << 20,
			Speed: 1.5 * 1024 * 1024, Status: StatusDownloading,
		})
		m.onFileProgress(taskID, FileProgress{
			TaskID: taskID, ChatID: 1, MessageID: 3,
			Downloaded: b, Total: 32 << 20,
			Speed: 1.5 * 1024 * 1024, Status: StatusDownloading,
		})
		time.Sleep(100 * time.Millisecond)
	}

	task := m.tasks[taskID]
	const want = 3 * 1024 * 1024 // 3 MB/s
	if task.Speed < want*0.8 || task.Speed > want*1.2 {
		t.Fatalf("task speed = %.0f B/s, want about %.0f B/s", task.Speed, float64(want))
	}
	// 任务速度应大体等于两个文件速度之和，界面才不会自相矛盾。
	sum := task.Files[0].Speed + task.Files[1].Speed
	if task.Speed < sum*0.7 || task.Speed > sum*1.3 {
		t.Fatalf("task speed = %.0f, sum of files = %.0f, want them consistent", task.Speed, sum)
	}
}

// TestOnFileProgressStalledDropsToZero 验证断流后任务速度会落到 0，不挂着旧读数。
func TestOnFileProgressStalledDropsToZero(t *testing.T) {
	m := NewManager(Options{})
	const taskID = "task-stall"
	m.tasks[taskID] = &Task{
		ID:     taskID,
		Status: TaskRunning,
		Total:  1,
		Files: []FileProgress{
			{TaskID: taskID, ChatID: 9, MessageID: 1, Status: StatusDownloading},
		},
	}
	m.snapshotDownloaded[taskID] = make(map[string]int64)
	m.fileSpeed[taskID] = make(map[string]float64)

	m.onFileProgress(taskID, FileProgress{
		TaskID: taskID, ChatID: 9, MessageID: 1,
		Downloaded: 4 << 20, Total: 32 << 20, Status: StatusDownloading,
	})
	if m.tasks[taskID].Speed <= 0 {
		t.Fatalf("speed right after bytes = %.0f, want > 0", m.tasks[taskID].Speed)
	}

	// 直接跨过一个完整窗口：桶里没有新字节，速率必须归零。
	task := m.tasks[taskID]
	if got := task.meter.Rate(time.Now().Add(speedMeterWindow + time.Second)); got != 0 {
		t.Fatalf("stalled rate = %.1f B/s, want 0", got)
	}
}

// TestOnFileProgressHighFrequency 复现不限速的场景：分块回调几十毫秒一次。
// 读数要稳定在真实速率附近，不能再出现「跑得飞快却显示 0」或夸大。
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
	// 桶数受 200ms 粒度约束：1.6 秒最多 9 个桶，不该无限增长。
	if len(task.meter.buckets) > 12 {
		t.Fatalf("speed buckets = %d, want throttled by 200ms buckets", len(task.meter.buckets))
	}
}
