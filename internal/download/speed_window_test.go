package download

import (
	"testing"
	"time"
)

// TestOnFileProgressTaskSpeedMatchesFiles 验证任务速度与各文件速度同口径：
// 两个文件各按 1.5 MB/s 落盘，任务速度就是两者之和（和终端 tdl 的 overall speed 一样）。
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
	// 任务速度必须严格等于两个文件速度之和，界面上才不会自相矛盾。
	sum := task.Files[0].Speed + task.Files[1].Speed
	if diff := task.Speed - sum; diff > 1 || diff < -1 {
		t.Fatalf("task speed = %.0f, sum of files = %.0f, want them equal", task.Speed, sum)
	}
}

// TestOnFileProgressStalledDecays 验证断流后速度按「累计平均」慢慢往下走，
// 而不是跳到 0（终端里也是这样），ETA 跟着变长。
func TestOnFileProgressStalledDecays(t *testing.T) {
	m := NewManager(Options{})
	const taskID = "task-stall"
	m.tasks[taskID] = &Task{
		ID:         taskID,
		Status:     TaskRunning,
		Total:      1,
		TotalBytes: 32 << 20,
		Files: []FileProgress{
			{TaskID: taskID, ChatID: 9, MessageID: 1, Status: StatusDownloading},
		},
	}
	m.snapshotDownloaded[taskID] = make(map[string]int64)
	m.fileSpeed[taskID] = make(map[string]float64)

	// 真实链路里 OnAdd 会先来一条 0 字节的事件，速度基线建在这里。
	m.onFileProgress(taskID, FileProgress{
		TaskID: taskID, ChatID: 9, MessageID: 1,
		Downloaded: 0, Total: 32 << 20, Status: StatusDownloading,
	})
	m.onFileProgress(taskID, FileProgress{
		TaskID: taskID, ChatID: 9, MessageID: 1,
		Downloaded: 4 << 20, Total: 32 << 20, Status: StatusDownloading,
	})
	task := m.tasks[taskID]
	before := task.Speed
	if before <= 0 {
		t.Fatalf("speed right after bytes = %.0f, want > 0", before)
	}

	// 十秒没有新字节：累计平均值被拉长，应该明显变小但仍为真实平均值。
	m.refreshSpeeds(task, time.Now().Add(10*time.Second))
	if task.Speed <= 0 || task.Speed >= before {
		t.Fatalf("stalled speed = %.0f, want decayed from %.0f but still positive", task.Speed, before)
	}
	if task.ETA <= 0 {
		t.Fatalf("stalled eta = %.0f, want > 0", task.ETA)
	}
}

// TestOnFileProgressHighFrequency 复现不限速的场景：分块回调几十毫秒一次。
// 读数要稳定在真实速率附近，不能夸大。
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
	if task.Speed < 240*1024 || task.Speed > 360*1024 {
		t.Fatalf("high-frequency speed = %.0f B/s, want about 300 KB/s", task.Speed)
	}
}

// TestOnFileProgressResumeRebases 验证续传（下载过的文件从断点重新开跑）时，
// 速度基线按断点重建，不会把断点前那一大坨字节算成一秒的速度。
func TestOnFileProgressResumeRebases(t *testing.T) {
	m := NewManager(Options{})
	const taskID = "task-resume"
	m.tasks[taskID] = &Task{
		ID:     taskID,
		Status: TaskRunning,
		Total:  1,
		Files: []FileProgress{
			{TaskID: taskID, ChatID: 5, MessageID: 6, Downloaded: 50 << 20, Status: StatusPaused},
		},
	}
	m.snapshotDownloaded[taskID] = map[string]int64{progressKey(5, 6): 50 << 20}
	m.fileSpeed[taskID] = make(map[string]float64)

	// 继续下载：从 50 MB 起步，先来个 0 增量的事件建立基线。
	m.onFileProgress(taskID, FileProgress{
		TaskID: taskID, ChatID: 5, MessageID: 6,
		Downloaded: 50 << 20, Total: 200 << 20, Status: StatusDownloading,
	})
	if got := m.tasks[taskID].Files[0].Speed; got > 1<<20 {
		t.Fatalf("resume speed = %.0f B/s, want near 0 right after resume", got)
	}

	m.onFileProgress(taskID, FileProgress{
		TaskID: taskID, ChatID: 5, MessageID: 6,
		Downloaded: 52 << 20, Total: 200 << 20, Status: StatusDownloading,
	})
	if got, want := m.tasks[taskID].Files[0].Speed, float64(2<<20); got < want*0.8 || got > want*1.2 {
		t.Fatalf("resume speed = %.0f B/s, want about %.0f B/s (only the new bytes)", got, want)
	}
}
