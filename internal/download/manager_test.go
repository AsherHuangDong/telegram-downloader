package download

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/iyear/tdl/core/tmedia"
)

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
	if task.DownloadedBytes != 60 {
		t.Fatalf("task downloaded = %d bytes, want 60", task.DownloadedBytes)
	}

	m.onFileProgress(taskID, FileProgress{
		TaskID: taskID, ChatID: 10, MessageID: 7,
		Downloaded: 50, Total: 50, Status: StatusCompleted,
	})
	task = m.tasks[taskID]
	if task.Completed != 1 || task.Files[0].Status != StatusCompleted {
		t.Fatalf("completed state was not retained: %+v", task)
	}
	if task.DownloadedBytes != 70 {
		t.Fatalf("updated task downloaded = %d bytes, want 70", task.DownloadedBytes)
	}
}

// TestSpeedAverageMatchesTerminal 复现 tdl 终端进度条的口径：速度 = 累计字节 ÷ 用时。
//
// 终端那边不会因为某一块来晚了就掉到 0，也不会因为一次突发冲到峰值，
// 所以读数又稳又准；这里用固定时刻验证同一套算法。
func TestSpeedAverageMatchesTerminal(t *testing.T) {
	now := time.Now()

	// 4 秒下了 4 MB → 1 MB/s。
	var avg speedAverage
	avg.Reset(now.Add(-4*time.Second), 0)
	if got, want := avg.Rate(4<<20, now), float64(1<<20); got < want*0.99 || got > want*1.01 {
		t.Fatalf("average rate = %.0f B/s, want about %.0f B/s", got, want)
	}

	// 续传：基线是断点字节，只算本轮真正跑出来的量。
	var resumed speedAverage
	resumed.Reset(now.Add(-2*time.Second), 20<<20)
	if got, want := resumed.Rate(24<<20, now), float64(2<<20); got < want*0.99 || got > want*1.01 {
		t.Fatalf("resumed rate = %.0f B/s, want about %.0f B/s", got, want)
	}

	// 起步不到 1 秒：分母按 1 秒兜底，不能拿几十毫秒算出几倍假峰值。
	var fresh speedAverage
	fresh.Reset(now.Add(-100*time.Millisecond), 0)
	if got := fresh.Rate(2<<20, now); got > 2<<20 {
		t.Fatalf("fresh rate = %.0f B/s, want capped by the 1s floor", got)
	}

	// 本轮没有新字节：直接 0，不除零。
	var idle speedAverage
	idle.Reset(now.Add(-10*time.Second), 5<<20)
	if got := idle.Rate(5<<20, now); got != 0 {
		t.Fatalf("idle rate = %.1f B/s, want 0", got)
	}

	// 没起算过也是 0。
	var empty speedAverage
	if got := empty.Rate(1<<20, now); got != 0 {
		t.Fatalf("empty rate = %.1f B/s, want 0", got)
	}
}

// TestRetryFailedReusesTask 验证「重试失败项」留在原任务卡里，不再新建任务。
func TestRetryFailedReusesTask(t *testing.T) {
	m := NewManager(Options{})
	const id = "task-retry"
	done := make(chan struct{})
	close(done)

	m.tasks[id] = &Task{
		ID:      id,
		Dir:     t.TempDir(),
		Status:  TaskFailed,
		Total:   2,
		Failed:  1,
		runDone: done,
		Items:   []ItemSpec{{ChatID: 1, MessageID: 10, OriginalName: "a.jpg"}, {ChatID: 1, MessageID: 11, OriginalName: "b.jpg"}},
		Files:   []FileProgress{{ChatID: 1, MessageID: 10, Status: StatusCompleted}, {ChatID: 1, MessageID: 11, Status: StatusFailed}},
	}
	m.order = []string{id}

	if err := m.RetryFailed(context.Background(), id); err != nil {
		t.Fatalf("RetryFailed: %v", err)
	}
	if len(m.order) != 1 || m.order[0] != id {
		t.Fatalf("order = %v, want the original task only", m.order)
	}
	if got := m.tasks[id]; got.Status != TaskRunning {
		t.Fatalf("status = %s, want running", got.Status)
	}

	// 重启流程会先把「这一轮要跑的行」重置成排队中、计数按行重算，再在 goroutine 里装回条目。
	// （这里没有注入下载连接，run 会立刻以「连接未就绪」收尾，所以只看条目与计数口径。）
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		task := m.tasks[id]
		if len(task.runItems) == 1 && task.Total == 2 {
			if task.runItems[0].MessageID != 11 {
				t.Fatalf("retried item = %+v, want message 11", task.runItems[0])
			}
			// 整批条目要留着：同卡里另一个文件之后再点重试还得找得到它。
			if len(task.Items) != 2 {
				t.Fatalf("items = %+v, want the whole batch kept", task.Items)
			}
			// 组里已完成的那一行也要留着，否则组头会写成「完成 0/1」，和行状态对不上。
			if len(task.Files) != 2 {
				t.Fatalf("files = %+v, want both rows kept（含已完成的那一行）", task.Files)
			}
			if task.Completed != 1 {
				t.Fatalf("completed = %d, want 1", task.Completed)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("retry did not rebuild items: %+v", m.tasks[id])
}

// TestResumeAllResumesEveryPausedTask 验证「全部继续」会把每个暂停的任务都拉起来。
func TestResumeAllResumesEveryPausedTask(t *testing.T) {
	m := NewManager(Options{})
	ids := []string{"t1", "t2", "t3"}
	for i, id := range ids {
		done := make(chan struct{})
		close(done)
		m.tasks[id] = &Task{
			ID:      id,
			Dir:     t.TempDir(),
			Status:  TaskPaused,
			Total:   1,
			runDone: done,
			Items:   []ItemSpec{{ChatID: int64(i + 1), MessageID: 1, OriginalName: "x.jpg"}},
			Files:   []FileProgress{{ChatID: int64(i + 1), MessageID: 1, Status: StatusPaused}},
		}
		m.order = append(m.order, id)
	}

	if got := m.ResumeAll(); got != len(ids) {
		t.Fatalf("ResumeAll = %d, want %d", got, len(ids))
	}
	for _, id := range ids {
		if st := m.tasks[id].Status; st == TaskPaused {
			t.Fatalf("task %s still paused after ResumeAll", id)
		}
	}
}

// memPartials 是 PartialStore 的内存实现，给断点还原的测试用。
type memPartials struct {
	recs []PartialRecord
	seq  int64
}

func (p *memPartials) SavePartial(ctx context.Context, rec PartialRecord) (int64, error) {
	p.seq++
	rec.ID = p.seq
	p.recs = append(p.recs, rec)
	return rec.ID, nil
}

func (p *memPartials) ListPartials(ctx context.Context) ([]PartialRecord, error) {
	return append([]PartialRecord(nil), p.recs...), nil
}

func (p *memPartials) DeletePartial(ctx context.Context, id int64) error {
	kept := p.recs[:0]
	for _, rec := range p.recs {
		if rec.ID != id {
			kept = append(kept, rec)
		}
	}
	p.recs = kept
	return nil
}

func (p *memPartials) DeletePartialByTmp(ctx context.Context, tmpPath string) error {
	kept := p.recs[:0]
	for _, rec := range p.recs {
		if rec.TmpPath != tmpPath {
			kept = append(kept, rec)
		}
	}
	p.recs = kept
	return nil
}

// TestRestoreResumableGroupsPausedTasks 验证重开客户端后，
// 磁盘上的断点会按「会话 + 目录」还原成普通的「已暂停」任务卡，
// 这样「全部继续」一条命令就能把它们全拉起来，不用逐个点。
func TestRestoreResumableGroupsPausedTasks(t *testing.T) {
	dir := t.TempDir()
	tmp := func(name string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("write tmp: %v", err)
		}
		return path
	}

	store := &memPartials{recs: []PartialRecord{
		{ID: 1, ChatID: 10, ChatName: "A", MessageID: 100, FileName: "a.mp4", Dir: "C:/dl", TmpPath: tmp("1.tmp"), Bytes: 50, Size: 100},
		{ID: 2, ChatID: 10, ChatName: "A", MessageID: 101, FileName: "b.mp4", Dir: "C:/dl", TmpPath: tmp("2.tmp"), Bytes: 10, Size: 20},
		{ID: 3, ChatID: 11, ChatName: "B", MessageID: 200, FileName: "c.mp4", Dir: "C:/dl2", TmpPath: tmp("3.tmp"), Bytes: 1, Size: 2},
		{ID: 4, ChatID: 12, ChatName: "C", MessageID: 300, FileName: "gone.mp4", Dir: "C:/dl3", TmpPath: filepath.Join(dir, "missing.tmp")},
	}}
	m := NewManager(Options{Partial: store})

	if got := m.RestoreResumable(); got != 2 {
		t.Fatalf("RestoreResumable = %d, want 2", got)
	}
	tasks := m.List()
	if len(tasks) != 2 {
		t.Fatalf("tasks = %d, want 2", len(tasks))
	}
	for _, task := range tasks {
		if task.Status != TaskPaused {
			t.Fatalf("task %s status = %s, want paused", task.ID, task.Status)
		}
	}
	first := tasks[0]
	if first.Total != 2 || first.DownloadedBytes != 60 || first.TotalBytes != 120 {
		t.Fatalf("grouped task = %+v, want 2 items / 60 of 120", first)
	}
	if len(first.Files) != 2 || first.Files[0].Status != StatusPaused {
		t.Fatalf("files = %+v, want 2 paused entries", first.Files)
	}
	// 临时文件已经不在的那条断点应该被顺手清掉。
	if len(store.recs) != 3 {
		t.Fatalf("partials left = %d, want 3", len(store.recs))
	}

	// 再跑一次不能把同一批断点重复还原成第二张卡。
	if got := m.RestoreResumable(); got != 0 {
		t.Fatalf("second RestoreResumable = %d, want 0", got)
	}
	if got := len(m.List()); got != 2 {
		t.Fatalf("tasks after second restore = %d, want 2", got)
	}
}

// TestRemovePausedTaskDropsPartials 验证删掉「已暂停」的卡会连断点一起清掉，
// 否则重开客户端它又会长回来。
func TestRemovePausedTaskDropsPartials(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "1.tmp")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("write tmp: %v", err)
	}
	store := &memPartials{recs: []PartialRecord{
		{ID: 1, ChatID: 10, MessageID: 100, FileName: "a.mp4", Dir: "C:/dl", TmpPath: path, Bytes: 5, Size: 10},
	}}
	m := NewManager(Options{Partial: store})
	if got := m.RestoreResumable(); got != 1 {
		t.Fatalf("RestoreResumable = %d, want 1", got)
	}
	id := m.List()[0].ID
	if err := m.Remove(id); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if len(store.recs) != 0 {
		t.Fatalf("partials left = %d, want 0", len(store.recs))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("tmp file still there: %v", err)
	}
	if got := len(m.List()); got != 0 {
		t.Fatalf("tasks = %d, want 0", got)
	}
}

// TestRetryFileQueuesWhileRunning 验证任务还在下载时点「重试此文件」不会报错，
// 而是排进队列并立刻把该行标成「排队中」——否则前端只能弹一句看不到的提示，
// 用户以为按钮坏了。
func TestRetryFileQueuesWhileRunning(t *testing.T) {
	m := NewManager(Options{})
	const id = "task-running"
	m.tasks[id] = &Task{
		ID:      id,
		Dir:     t.TempDir(),
		Status:  TaskRunning,
		Total:   2,
		Failed:  1,
		runDone: make(chan struct{}),
		Items: []ItemSpec{
			{ChatID: 1, MessageID: 10, OriginalName: "a.jpg"},
			{ChatID: 1, MessageID: 11, OriginalName: "b.jpg"},
		},
		Files: []FileProgress{
			{ChatID: 1, MessageID: 10, Status: StatusCompleted},
			{ChatID: 1, MessageID: 11, Status: StatusFailed},
		},
	}
	m.order = []string{id}
	// onFileProgress 会写这两张按任务分组的表，正常流程由 Add/startRun 建好。
	m.snapshotDownloaded[id] = make(map[string]int64)
	m.fileSpeed[id] = make(map[string]float64)

	if err := m.RetryFile(context.Background(), id, 1, 11); err != nil {
		t.Fatalf("RetryFile while running: %v", err)
	}
	task := m.tasks[id]
	if len(task.retryQueue) != 1 || task.retryQueue[0].MessageID != 11 {
		t.Fatalf("retryQueue = %+v, want message 11", task.retryQueue)
	}
	if task.Status != TaskRunning {
		t.Fatalf("status = %s, want running", task.Status)
	}
	var row *FileProgress
	for i := range task.Files {
		if task.Files[i].MessageID == 11 {
			row = &task.Files[i]
		}
	}
	if row == nil || row.Status != StatusPending {
		t.Fatalf("row = %+v, want pending", row)
	}
}

// TestRetryFileRejectsUnknownFile 验证文件不在任务里时给出明确错误。
func TestRetryFileRejectsUnknownFile(t *testing.T) {
	m := NewManager(Options{})
	const id = "task-nofile"
	m.tasks[id] = &Task{ID: id, Dir: t.TempDir(), Status: TaskFailed, Items: []ItemSpec{{ChatID: 1, MessageID: 10}}}
	m.order = []string{id}
	if err := m.RetryFile(context.Background(), id, 9, 99); err == nil {
		t.Fatal("RetryFile on unknown file: want error")
	}
}

// TestMergeItemsKeepsWholeBatch 验证单文件重试不会把整批条目挤掉：
// 之前 restart 直接把 Items 换成「只重试的那一条」，同卡里另一个失败文件
// 再点重试就报「任务里没有这个文件」，前端只把错误塞进页头，看着就是没反应。
func TestMergeItemsKeepsWholeBatch(t *testing.T) {
	base := []ItemSpec{{ChatID: 1, MessageID: 10}, {ChatID: 1, MessageID: 11}}
	got := mergeItems(base, []ItemSpec{{ChatID: 1, MessageID: 11}, {ChatID: 1, MessageID: 12}})
	if len(got) != 3 || got[2].MessageID != 12 {
		t.Fatalf("mergeItems = %+v, want 10,11,12", got)
	}
	if len(base) != 2 {
		t.Fatalf("mergeItems changed the input slice: %+v", base)
	}
}

// TestRetryFileFindsItemAfterSingleRetry 验证重试过一条之后，另一条仍然能找到。
func TestRetryFileFindsItemAfterSingleRetry(t *testing.T) {
	m := NewManager(Options{})
	const id = "task-twise"
	done := make(chan struct{})
	close(done)
	m.tasks[id] = &Task{
		ID:       id,
		Dir:      t.TempDir(),
		Status:   TaskFailed,
		runDone:  done,
		runItems: []ItemSpec{{ChatID: 1, MessageID: 11}},
		Items:    []ItemSpec{{ChatID: 1, MessageID: 10}, {ChatID: 1, MessageID: 11}},
		Files: []FileProgress{
			{ChatID: 1, MessageID: 10, Status: StatusFailed},
			{ChatID: 1, MessageID: 11, Status: StatusFailed},
		},
	}
	m.order = []string{id}
	m.snapshotDownloaded[id] = make(map[string]int64)
	m.fileSpeed[id] = make(map[string]float64)

	if err := m.RetryFile(context.Background(), id, 1, 10); err != nil {
		t.Fatalf("RetryFile on the other failed file: %v", err)
	}
}

// TestFinishIgnoresSupersededRun 验证旧一轮迟到的收尾不会改任务状态。
//
// 之前「暂停后马上点重试」时，旧一轮会以「已取消」收尾把新任务打回已取消，
// 界面上看起来就是「点重试反而把任务取消了」。现在每轮带序号，旧序号一律作废。
func TestFinishIgnoresSupersededRun(t *testing.T) {
	m := NewManager(Options{})
	const id = "task-seq"
	done := make(chan struct{})
	close(done)
	m.tasks[id] = &Task{
		ID:      id,
		Status:  TaskRunning,
		runSeq:  5,
		runDone: done,
		Files:   []FileProgress{{ChatID: 1, MessageID: 10, Status: StatusPending}},
		Items:   []ItemSpec{{ChatID: 1, MessageID: 10, OriginalName: "a.jpg"}},
	}

	m.finish(id, 4, TaskCanceled, "下载已取消")
	if got := m.tasks[id].Status; got != TaskRunning {
		t.Fatalf("status after stale finish = %s, want running (stale run must be ignored)", got)
	}

	// 旧一轮的 pending 结算也不能把行改成已取消。
	m.settlePending(id, 4, StatusCanceled, "下载已取消")
	if got := m.tasks[id].Files[0].Status; got != StatusPending {
		t.Fatalf("row status after stale settle = %s, want pending", got)
	}

	// 旧一轮的进度上报同样丢弃。
	m.emitFile(id, 4, FileProgress{ChatID: 1, MessageID: 10, Status: StatusCanceled})
	if got := m.tasks[id].Files[0].Status; got != StatusPending {
		t.Fatalf("row status after stale progress = %s, want pending", got)
	}

	// 当前这一轮的收尾照常生效。
	m.finish(id, 5, TaskFailed, "下载失败")
	if got := m.tasks[id].Status; got != TaskFailed {
		t.Fatalf("status after current finish = %s, want failed", got)
	}
}

// TestRestartInvalidatesPreviousRun 验证 restart 会立刻作废上一轮序号，
// 这样即便旧一轮还卡在网络读里，它的「已取消 / 已暂停」也落不到任务卡上。
func TestRestartInvalidatesPreviousRun(t *testing.T) {
	m := NewManager(Options{})
	const id = "task-restart-seq"
	prevDone := make(chan struct{})
	m.tasks[id] = &Task{
		ID:      id,
		Dir:     t.TempDir(),
		Status:  TaskPaused,
		runSeq:  2,
		runDone: prevDone,
		pausing: true,
		Items:   []ItemSpec{{ChatID: 1, MessageID: 10, OriginalName: "a.jpg"}},
		Files:   []FileProgress{{ChatID: 1, MessageID: 10, Status: StatusPaused}},
	}
	m.order = []string{id}

	if err := m.RetryFile(context.Background(), id, 1, 10); err != nil {
		t.Fatalf("RetryFile on paused task: %v", err)
	}
	if got := m.tasks[id].runSeq; got <= 2 {
		t.Fatalf("runSeq = %d, want > 2 (previous run must be invalidated)", got)
	}
	// 旧一轮这时再收尾，不能把刚拉起来的任务改回已取消。
	m.finish(id, 2, TaskCanceled, "下载已取消")
	if got := m.tasks[id].Status; got == TaskCanceled {
		t.Fatal("stale run cancelled the task that was just restarted")
	}
	close(prevDone)
}

// TestResumeUnfinishedPicksEveryUnfinishedRow 验证兜底入口：
// 任务停在「已取消」时，只要还有没下完的行（失败/取消/暂停），都能带断点接着下。
func TestResumeUnfinishedPicksEveryUnfinishedRow(t *testing.T) {
	m := NewManager(Options{})
	const id = "task-unfinished"
	done := make(chan struct{})
	close(done)
	m.tasks[id] = &Task{
		ID:      id,
		Dir:     t.TempDir(),
		Status:  TaskCanceled,
		runDone: done,
		Items: []ItemSpec{
			{ChatID: 1, MessageID: 10, OriginalName: "a.jpg"},
			{ChatID: 1, MessageID: 11, OriginalName: "b.jpg"},
			{ChatID: 1, MessageID: 12, OriginalName: "c.jpg"},
			{ChatID: 1, MessageID: 13, OriginalName: "d.jpg"},
		},
		Files: []FileProgress{
			{ChatID: 1, MessageID: 10, Status: StatusCompleted},
			{ChatID: 1, MessageID: 11, Status: StatusCanceled},
			{ChatID: 1, MessageID: 12, Status: StatusFailed},
			{ChatID: 1, MessageID: 13, Status: StatusPaused},
		},
	}
	m.order = []string{id}

	if err := m.ResumeUnfinished(context.Background(), id); err != nil {
		t.Fatalf("ResumeUnfinished: %v", err)
	}
	if got := m.tasks[id].Status; got != TaskRunning {
		t.Fatalf("status = %s, want running", got)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		task := m.tasks[id]
		if len(task.runItems) == 3 {
			done := map[int]bool{}
			for _, it := range task.runItems {
				done[it.MessageID] = true
			}
			for _, want := range []int{11, 12, 13} {
				if !done[want] {
					t.Fatalf("runItems = %+v, want message %d included", task.runItems, want)
				}
			}
			if done[10] {
				t.Fatalf("completed file was re-queued: %+v", task.runItems)
			}
			if len(task.Items) != 4 {
				t.Fatalf("items = %+v, want the whole batch kept", task.Items)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("unfinished rows were not queued: %+v", m.tasks[id])
}

// TestResumeUnfinishedRejectsAllCompleted 验证全部下完时给明确提示，而不是白跑一轮。
func TestResumeUnfinishedRejectsAllCompleted(t *testing.T) {
	m := NewManager(Options{})
	const id = "task-alldone"
	m.tasks[id] = &Task{
		ID:     id,
		Status: TaskCompleted,
		Items:  []ItemSpec{{ChatID: 1, MessageID: 10}},
		Files:  []FileProgress{{ChatID: 1, MessageID: 10, Status: StatusCompleted}},
	}
	if err := m.ResumeUnfinished(context.Background(), id); err == nil {
		t.Fatal("ResumeUnfinished on a finished task: want error")
	}
}

// TestDrainRetryQueueKeepsQueueWhilePaused 验证暂停时不会把排队中的重试条目吞掉，
// 继续之后这些点击过「重试」的文件还能接着跑。
func TestDrainRetryQueueKeepsQueueWhilePaused(t *testing.T) {
	m := NewManager(Options{})
	const id = "task-queue-paused"
	m.tasks[id] = &Task{
		ID:         id,
		Dir:        t.TempDir(),
		Status:     TaskPaused,
		runSeq:     3,
		pausing:    true,
		retryQueue: []ItemSpec{{ChatID: 1, MessageID: 11, OriginalName: "b.jpg"}},
		Items:      []ItemSpec{{ChatID: 1, MessageID: 11, OriginalName: "b.jpg"}},
	}
	m.drainRetryQueue(id, 3)
	if got := len(m.tasks[id].retryQueue); got != 1 {
		t.Fatalf("retryQueue = %d, want the queued retry kept while paused", got)
	}

	// 旧一轮收尾时不接管队列，交给新一轮处理。
	m.tasks[id].Status = TaskFailed
	m.drainRetryQueue(id, 2)
	if got := len(m.tasks[id].retryQueue); got != 1 {
		t.Fatalf("retryQueue = %d, want kept for the newer run", got)
	}
}

// TestRestoreResumableKeepsTasksSeparate 验证重启后按任务 ID 还原任务卡：
// 同一个会话、同一个目录里分别下的两个文件，不能因为重启就被合并成一张卡。
func TestRestoreResumableKeepsTasksSeparate(t *testing.T) {
	dir := t.TempDir()
	tmp := func(name string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("write tmp: %v", err)
		}
		return path
	}
	store := &memPartials{recs: []PartialRecord{
		{ID: 1, TaskID: "task-a", ChatID: 10, ChatName: "A", MessageID: 100, FileName: "a.mp4", Dir: "C:/dl", TmpPath: tmp("1.tmp"), Bytes: 5, Size: 10},
		{ID: 2, TaskID: "task-b", ChatID: 10, ChatName: "A", MessageID: 101, FileName: "b.mp4", Dir: "C:/dl", TmpPath: tmp("2.tmp"), Bytes: 5, Size: 10},
		{ID: 3, TaskID: "task-a", ChatID: 10, ChatName: "A", MessageID: 102, FileName: "c.mp4", Dir: "C:/dl", TmpPath: tmp("3.tmp"), Bytes: 5, Size: 10},
	}}
	m := NewManager(Options{Partial: store})

	if got := m.RestoreResumable(); got != 2 {
		t.Fatalf("RestoreResumable = %d, want 2 cards (one per task)", got)
	}
	sizes := map[int]int{}
	for _, task := range m.List() {
		if task.Status != TaskPaused {
			t.Fatalf("task %s status = %s, want paused", task.ID, task.Status)
		}
		sizes[len(task.Items)]++
	}
	if sizes[2] != 1 || sizes[1] != 1 {
		t.Fatalf("card sizes = %v, want one 2-file card and one 1-file card", sizes)
	}

	// 再跑一次不能生成重复的卡，ID 也要稳定。
	before := len(m.List())
	ids := map[string]bool{}
	for _, task := range m.List() {
		ids[task.ID] = true
	}
	if got := m.RestoreResumable(); got != 0 || len(m.List()) != before {
		t.Fatalf("second RestoreResumable = %d, cards = %d, want 0 / %d", got, len(m.List()), before)
	}
	if !ids["resume-"+shortHash("task-a")] {
		t.Fatalf("restored ids = %v, want a stable resume-<hash> id", ids)
	}
}

// TestFailedWithNoBytesKeepsResumableCard 验证「一个字节都没下到就失败」时
// 断点和空 .tmp 都要留下：重启后任务卡能还原成「已暂停」，而不是整条消失。
func TestFailedWithNoBytesKeepsResumableCard(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "a.mp4.tmp")
	if err := os.WriteFile(tmp, nil, 0o600); err != nil {
		t.Fatalf("write tmp: %v", err)
	}
	store := &memPartials{}
	m := NewManager(Options{Partial: store})
	e := &Elem{
		Media:     &tmedia.Media{Size: 100},
		SaveName:  "a.mp4",
		TmpPath:   tmp,
		TaskID:    "task-1",
		ChatID:    1,
		ChatName:  "A",
		MessageID: 10,
	}
	m.keepOrDropPartial(e, FileProgress{Status: StatusFailed})

	if len(store.recs) != 1 {
		t.Fatalf("partials = %d, want 1", len(store.recs))
	}
	if _, err := os.Stat(tmp); err != nil {
		t.Fatalf("tmp should stay: %v", err)
	}
	m2 := NewManager(Options{Partial: store})
	if got := m2.RestoreResumable(); got != 1 {
		t.Fatalf("RestoreResumable = %d, want 1", got)
	}
}

// TestCancelWithNoBytesDropsPartial 验证用户主动取消（0 字节）时不留垃圾。
func TestCancelWithNoBytesDropsPartial(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "b.mp4.tmp")
	if err := os.WriteFile(tmp, nil, 0o600); err != nil {
		t.Fatalf("write tmp: %v", err)
	}
	store := &memPartials{recs: []PartialRecord{{ID: 1, TmpPath: tmp, ChatID: 1, MessageID: 11}}}
	m := NewManager(Options{Partial: store})
	e := &Elem{
		Media: &tmedia.Media{Size: 100}, SaveName: "b.mp4", TmpPath: tmp,
		TaskID: "task-2", ChatID: 1, MessageID: 11,
	}
	m.keepOrDropPartial(e, FileProgress{Status: StatusCanceled})

	if len(store.recs) != 0 {
		t.Fatalf("partials = %d, want 0", len(store.recs))
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("tmp should be removed: %v", err)
	}
}

// fakeResolver 给不需要网络的 prepare 测试用。
type fakeResolver struct {
	media *tmedia.Media
}

func (f fakeResolver) ResolveMedia(ctx context.Context, chatID int64, messageID int) (*tmedia.Media, error) {
	return f.media, nil
}

// TestPrepareRecordsPartialBeforeAnyByte 验证文件刚开工（0 字节）就落一条断点：
// 这样「点了下载、还没下到数据就关掉客户端」也不会把任务弄丢。
func TestPrepareRecordsPartialBeforeAnyByte(t *testing.T) {
	dir := t.TempDir()
	store := &memPartials{}
	m := NewManager(Options{
		Partial:  store,
		Resolver: fakeResolver{media: &tmedia.Media{Name: "a.mp4", Size: 4096}},
	})
	task := &Task{
		ID:    "task-1",
		Dir:   dir,
		Items: []ItemSpec{{ChatID: 1, ChatName: "A", MessageID: 10, OriginalName: "a.mp4"}},
	}

	elems, err := m.prepare(context.Background(), task, 1)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(elems) != 1 {
		t.Fatalf("elems = %d, want 1", len(elems))
	}
	defer elems[0].Close()

	if len(store.recs) != 1 {
		t.Fatalf("partials = %d, want 1（开工就要落库）", len(store.recs))
	}
	rec := store.recs[0]
	if rec.Bytes != 0 || rec.Size != 4096 || rec.TmpPath != elems[0].TmpPath {
		t.Fatalf("断点内容不对: %+v", rec)
	}
	if rec.TaskID != "task-1" || rec.MessageID != 10 {
		t.Fatalf("断点归属不对: %+v", rec)
	}
}

// TestClearFinishedKeepsPausedTasks 验证「清理已结束」只删完成/失败/取消，
// 已暂停的任务卡和它的断点都要留着——否则等于把用户没下完的东西直接删掉。
func TestClearFinishedKeepsPausedTasks(t *testing.T) {
	dir := t.TempDir()
	pausedTmp := filepath.Join(dir, "a.mp4.tmp")
	if err := os.WriteFile(pausedTmp, []byte("xx"), 0o600); err != nil {
		t.Fatalf("write tmp: %v", err)
	}
	failedTmp := filepath.Join(dir, "b.mp4.tmp")
	if err := os.WriteFile(failedTmp, []byte("xx"), 0o600); err != nil {
		t.Fatalf("write tmp: %v", err)
	}
	store := &memPartials{recs: []PartialRecord{
		{ID: 1, TaskID: "task-paused", ChatID: 10, ChatName: "A", MessageID: 100, FileName: "a.mp4", Dir: dir, TmpPath: pausedTmp, Bytes: 2, Size: 10},
		{ID: 2, TaskID: "task-failed", ChatID: 10, ChatName: "A", MessageID: 101, FileName: "b.mp4", Dir: dir, TmpPath: failedTmp, Bytes: 2, Size: 10},
	}}
	m := NewManager(Options{Partial: store})
	if got := m.RestoreResumable(); got != 2 {
		t.Fatalf("RestoreResumable = %d, want 2", got)
	}

	// 把其中一张卡改成已失败，另一张保持 paused。
	m.mu.Lock()
	for _, task := range m.tasks {
		if task.ID == "resume-"+shortHash("task-failed") {
			task.Status = TaskFailed
		}
	}
	m.mu.Unlock()

	if got := m.ClearFinished(); got != 1 {
		t.Fatalf("ClearFinished = %d, want 1（只清已失败的）", got)
	}
	list := m.List()
	if len(list) != 1 || list[0].Status != TaskPaused {
		t.Fatalf("剩余任务 = %+v, want 一张已暂停的卡", list)
	}
	if len(store.recs) != 1 || store.recs[0].TaskID != "task-paused" {
		t.Fatalf("断点 = %+v, want 只留 task-paused", store.recs)
	}
	if _, err := os.Stat(pausedTmp); err != nil {
		t.Fatalf("暂停任务的临时文件不该被删: %v", err)
	}
	if _, err := os.Stat(failedTmp); !os.IsNotExist(err) {
		t.Fatalf("已失败任务的临时文件应一起清掉: %v", err)
	}
}
