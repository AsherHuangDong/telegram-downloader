package download

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// newRetryFixture 造一张「1 成功 2 失败」的 3 文件任务卡：重试后计数与行状态必须同一口径。
func newRetryFixture(t *testing.T, id string) (*Manager, string) {
	t.Helper()
	store := &memPartials{}
	m := NewManager(Options{Partial: store})
	dir := t.TempDir()
	done := make(chan struct{})
	close(done)
	m.tasks[id] = &Task{
		ID:         id,
		Dir:        dir,
		Status:     TaskFailed,
		Total:      3,
		TotalBytes: 300,
		Completed:  1,
		Failed:     2,
		runDone:    done,
		Items: []ItemSpec{
			{ChatID: 1, MessageID: 10, OriginalName: "a.jpg"},
			{ChatID: 1, MessageID: 11, OriginalName: "b.jpg"},
			{ChatID: 1, MessageID: 12, OriginalName: "c.jpg"},
		},
		Files: []FileProgress{
			{ChatID: 1, MessageID: 10, Name: "a.jpg", Status: StatusCompleted, Downloaded: 100, Total: 100},
			{ChatID: 1, MessageID: 11, Name: "b.jpg", Status: StatusFailed, Total: 100,
				Error: "连接被重置", Code: apperr.CodeNetwork},
			{ChatID: 1, MessageID: 12, Name: "c.jpg", Status: StatusFailed, Total: 100,
				Error: "文件不存在", Code: apperr.CodeNotFound},
		},
	}
	m.order = []string{id}
	return m, dir
}

// countOf 把任务卡的计数打成「完成 x/y · 失败 n」，测试输出直接贴这行。
func countOf(task *Task) string {
	return fmt.Sprintf("完成 %d/%d · 失败 %d", task.Completed, task.Total, task.Failed)
}

// checkCounts 断言「组头计数 = 文件行状态」，且不允许失败与下载中并存。
func checkCounts(t *testing.T, step string, task *Task) {
	t.Helper()
	failedRows, doneRows, downloading := 0, 0, 0
	for _, f := range task.Files {
		switch f.Status {
		case StatusFailed:
			failedRows++
		case StatusCompleted:
			doneRows++
		case StatusDownloading:
			downloading++
		}
	}
	if failedRows != task.Failed {
		t.Fatalf("%s: 组头失败 %d，行里失败 %d（不同口径）", step, task.Failed, failedRows)
	}
	if doneRows != task.Completed {
		t.Fatalf("%s: 组头完成 %d，行里完成 %d（不同口径）", step, task.Completed, doneRows)
	}
	if downloading > 0 && failedRows > 0 {
		t.Fatalf("%s: 失败 %d 与下载中 %d 并存", step, failedRows, downloading)
	}
	if task.Completed+task.Failed > task.Total {
		t.Fatalf("%s: 完成 %d + 失败 %d 超过总数 %d", step, task.Completed, task.Failed, task.Total)
	}
}

// TestRetryFailedPushesBalancedSnapshot 验证点「重试全部失败」后推出去的第一帧快照
// 就已经是「计数归零、行排队中」，不会先推一帧「下载中 + 上一轮的失败数」。
func TestRetryFailedPushesBalancedSnapshot(t *testing.T) {
	frames := make(chan Task, 16)
	store := &memPartials{}
	m := NewManager(Options{
		Partial: store,
		Notify: func(task Task, fp *FileProgress) {
			if fp != nil {
				return
			}
			select {
			case frames <- task:
			default:
			}
		},
	})
	const id = "task-snapshot"
	dir := t.TempDir()
	done := make(chan struct{})
	close(done)
	m.tasks[id] = &Task{
		ID: id, Dir: dir, Status: TaskFailed, Total: 3, TotalBytes: 300, Completed: 1, Failed: 2,
		runDone: done,
		Items: []ItemSpec{
			{ChatID: 1, MessageID: 10, OriginalName: "a.jpg"},
			{ChatID: 1, MessageID: 11, OriginalName: "b.jpg"},
			{ChatID: 1, MessageID: 12, OriginalName: "c.jpg"},
		},
		Files: []FileProgress{
			{ChatID: 1, MessageID: 10, Name: "a.jpg", Status: StatusCompleted, Downloaded: 100, Total: 100},
			{ChatID: 1, MessageID: 11, Name: "b.jpg", Status: StatusFailed, Total: 100, Code: apperr.CodeNetwork},
			{ChatID: 1, MessageID: 12, Name: "c.jpg", Status: StatusFailed, Total: 100, Code: apperr.CodeNotFound},
		},
	}
	m.order = []string{id}

	if err := m.RetryFailed(context.Background(), id); err != nil {
		t.Fatalf("RetryFailed: %v", err)
	}

	var got *Task
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case f := <-frames:
			if f.Status == TaskRunning {
				frame := f
				got = &frame
			}
		default:
			time.Sleep(5 * time.Millisecond)
		}
		if got != nil {
			break
		}
	}
	if got == nil {
		t.Fatalf("没有收到「下载中」快照")
	}
	t.Logf("第一帧快照：%s", countOf(got))
	if got.Total != 3 {
		t.Fatalf("总数 = %d，want 3（整组 3 个文件，不能变成只算重试的 2 个）", got.Total)
	}
	if got.Failed != 0 {
		t.Fatalf("重试后第一帧仍报失败 %d，want 0", got.Failed)
	}
	if got.Completed != 1 {
		t.Fatalf("重试后第一帧完成 %d，want 1（已完成的那个文件还在组里）", got.Completed)
	}
	checkCounts(t, "第一帧", got)
}

// TestRetryCountsSequenceFollowsRows 跑完整的计数序列并逐个校验口径。
//
// 这里不走后台 run（没有下载连接，run 会立刻以「连接未就绪」收尾，把行刷成失败），
// 而是直接用 restart 里同一段同步逻辑 + 进度事件驱动，好让序列可复现。
func TestRetryCountsSequenceFollowsRows(t *testing.T) {
	const id = "task-seq"
	m, dir := newRetryFixture(t, id)
	task := m.tasks[id]
	steps := []string{countOf(task) + "（重试前）"}
	checkCounts(t, "重试前", task)

	retried := failedItems(task.Files, map[string]ItemSpec{
		progressKey(1, 10): {ChatID: 1, MessageID: 10, OriginalName: "a.jpg"},
		progressKey(1, 11): {ChatID: 1, MessageID: 11, OriginalName: "b.jpg"},
		progressKey(1, 12): {ChatID: 1, MessageID: 12, OriginalName: "c.jpg"},
	})
	if len(retried) != 2 {
		t.Fatalf("重试条目数 = %d，want 2", len(retried))
	}

	// 点「重试全部失败」的同步部分：行重置 + 计数重算，和 restart 里完全一致。
	m.mu.Lock()
	m.prepareRunRowsLocked(id, task, retried, nil)
	m.mu.Unlock()
	steps = append(steps, countOf(task)+"（点重试后）")
	checkCounts(t, "点重试后", task)
	if task.Failed != 0 {
		t.Fatalf("点重试后失败数仍为 %d，want 0", task.Failed)
	}
	if task.Completed != 1 {
		t.Fatalf("点重试后完成数 = %d，want 1", task.Completed)
	}
	for _, f := range task.Files {
		if f.ChatID == 1 && (f.MessageID == 11 || f.MessageID == 12) && f.Status != StatusPending {
			t.Fatalf("重试的行状态 = %s，want pending", f.Status)
		}
	}

	emit := func(messageID int, status string, downloaded int64, label string) {
		m.onFileProgress(id, FileProgress{
			TaskID: id, ChatID: 1, MessageID: messageID,
			Name: fmt.Sprintf("%d.jpg", messageID), Total: 100, Downloaded: downloaded,
			Status: status,
		})
		steps = append(steps, fmt.Sprintf("%s %s", label, countOf(task)))
		checkCounts(t, label, task)
	}
	emit(11, StatusDownloading, 40, "b 下载中")
	emit(11, StatusCompleted, 100, "b 完成")
	emit(12, StatusDownloading, 40, "c 下载中")
	emit(12, StatusCompleted, 100, "c 完成")

	t.Logf("计数序列：%s", strings.Join(steps, " → "))

	if task.Completed != 3 || task.Failed != 0 || task.Total != 3 {
		t.Fatalf("收尾计数 = %s，want 完成 3/3 · 失败 0", countOf(task))
	}
	if task.DownloadedBytes != 300 {
		t.Fatalf("已下载字节 = %d，want 300", task.DownloadedBytes)
	}
	// 进度条按行重算的基数也得对上：三行都完成，整组字节 = 300。
	if got := task.DownloadedBytes; got != task.TotalBytes {
		t.Fatalf("进度条 %d / %d 不一致", got, task.TotalBytes)
	}

	// 临时文件与断点清零：目录里不许留 .tmp / .part，断点表里也不许有记录。
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读目录: %v", err)
	}
	left := make([]string, 0, len(entries))
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if len(left) != 0 {
		t.Fatalf("下载目录残留 %v，want 空", left)
	}
	recs, err := m.partials.ListPartials(context.Background())
	if err != nil {
		t.Fatalf("列出断点: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("断点记录残留 %d 条，want 0", len(recs))
	}
}
