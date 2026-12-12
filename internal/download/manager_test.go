package download

import "testing"

func TestFailedItemsPicksOnlyFailedEntries(t *testing.T) {
	items := []ItemSpec{
		{ChatID: 1, MessageID: 10, OriginalName: "a.jpg"},
		{ChatID: 1, MessageID: 11, OriginalName: "b.jpg"},
		{ChatID: 2, MessageID: 10, OriginalName: "c.jpg"},
	}
	byKey := make(map[string]ItemSpec, len(items))
	for _, it := range items {
		byKey[progressKey(it.ChatID, it.MessageID)] = it
	}

	files := []FileProgress{
		{ChatID: 1, MessageID: 10, Status: StatusCompleted},
		{ChatID: 1, MessageID: 11, Status: StatusFailed},
		{ChatID: 2, MessageID: 10, Status: StatusCanceled},
	}
	got := failedItems(files, byKey)
	if len(got) != 1 || got[0].MessageID != 11 || got[0].OriginalName != "b.jpg" {
		t.Fatalf("failedItems = %+v, want only message 11", got)
	}

	// 会话 + 消息 ID 必须成对匹配：ChatID 不同不能算同一个条目。
	files = []FileProgress{{ChatID: 3, MessageID: 11, Status: StatusFailed}}
	if got = failedItems(files, byKey); len(got) != 0 {
		t.Fatalf("failedItems = %+v, want empty for unknown chat", got)
	}
}

func TestOnFileProgressKeepsChatScopedFileSnapshots(t *testing.T) {
	m := NewManager(Options{})
	const taskID = "task-1"
	m.tasks[taskID] = &Task{
		ID:         taskID,
		Status:     TaskRunning,
		Total:      2,
		TotalBytes: 100,
		Files: []FileProgress{
			{TaskID: taskID, ChatID: 10, MessageID: 7, Status: StatusPending},
			{TaskID: taskID, ChatID: 20, MessageID: 7, Status: StatusPending},
		},
	}
	m.snapshotDownloaded[taskID] = make(map[string]int64)
	m.fileSpeed[taskID] = make(map[string]float64)

	m.onFileProgress(taskID, FileProgress{
		TaskID: taskID, ChatID: 10, MessageID: 7,
		Downloaded: 40, Total: 50, Speed: 5, Status: StatusDownloading,
	})
	m.onFileProgress(taskID, FileProgress{
		TaskID: taskID, ChatID: 20, MessageID: 7,
		Downloaded: 20, Total: 50, Speed: 2, Status: StatusDownloading,
	})

	task := m.tasks[taskID]
	if len(task.Files) != 2 {
		t.Fatalf("got %d file snapshots, want 2", len(task.Files))
	}
	if task.Files[0].Downloaded != 40 || task.Files[1].Downloaded != 20 {
		t.Fatalf("file snapshots = %+v, want 40 and 20 downloaded", task.Files)
	}
	if task.DownloadedBytes != 60 || task.Speed != 7 {
		t.Fatalf("task totals = %d bytes at %.1f B/s, want 60 bytes at 7 B/s", task.DownloadedBytes, task.Speed)
	}

	m.onFileProgress(taskID, FileProgress{
		TaskID: taskID, ChatID: 10, MessageID: 7,
		Downloaded: 50, Total: 50, Status: StatusCompleted,
	})
	task = m.tasks[taskID]
	if task.Completed != 1 || task.Files[0].Status != StatusCompleted {
		t.Fatalf("completed state was not retained: %+v", task)
	}
	if task.DownloadedBytes != 70 || task.Speed != 2 {
		t.Fatalf("updated task totals = %d bytes at %.1f B/s, want 70 bytes at 2 B/s", task.DownloadedBytes, task.Speed)
	}
}
