package download

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/iyear/tdl/core/tmedia"
)

// upsertPartials 复刻生产断点存储的语义：以 tmp_path 为唯一键 upsert，
// 且同一个临时文件的 bytes 只增不减（见 internal/store/partial.go）。
type upsertPartials struct {
	mu   sync.Mutex
	recs []PartialRecord
	seq  int64
}

func (p *upsertPartials) SavePartial(_ context.Context, rec PartialRecord) (int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.recs {
		if p.recs[i].TmpPath != rec.TmpPath {
			continue
		}
		if rec.Bytes < p.recs[i].Bytes && rec.Size == p.recs[i].Size {
			rec.Bytes = p.recs[i].Bytes
		}
		rec.ID = p.recs[i].ID
		p.recs[i] = rec
		return rec.ID, nil
	}
	p.seq++
	rec.ID = p.seq
	p.recs = append(p.recs, rec)
	return rec.ID, nil
}

func (p *upsertPartials) ListPartials(_ context.Context) ([]PartialRecord, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]PartialRecord(nil), p.recs...), nil
}

func (p *upsertPartials) DeletePartial(_ context.Context, id int64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	kept := p.recs[:0]
	for _, rec := range p.recs {
		if rec.ID != id {
			kept = append(kept, rec)
		}
	}
	p.recs = kept
	return nil
}

func (p *upsertPartials) DeletePartialByTmp(_ context.Context, tmpPath string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	kept := p.recs[:0]
	for _, rec := range p.recs {
		if rec.TmpPath != tmpPath {
			kept = append(kept, rec)
		}
	}
	p.recs = kept
	return nil
}

func (p *upsertPartials) first() (PartialRecord, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.recs) == 0 {
		return PartialRecord{}, false
	}
	return p.recs[0], true
}

// recorderSource 是可记录偏移的确定性分片来源：每次 Chunk 慢一点，
// 方便在下载途中按一次「暂停」。
type recorderSource struct {
	size int64
	mu   sync.Mutex
	offs []int64
}

func (r *recorderSource) payload(offset, limit int64) []byte {
	end := offset + limit
	if end > r.size {
		end = r.size
	}
	out := make([]byte, end-offset)
	for i := range out {
		out[i] = byte((offset+int64(i))*17 + 3)
	}
	return out
}

func (r *recorderSource) Chunk(_ context.Context, offset, limit int64) ([]byte, error) {
	time.Sleep(15 * time.Millisecond)
	r.mu.Lock()
	r.offs = append(r.offs, offset)
	r.mu.Unlock()
	return r.payload(offset, limit), nil
}

func (r *recorderSource) offsets() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int64(nil), r.offs...)
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

// anyDownloading 判断任务此刻是否处在「正在下载」的展示态。
// 只在这种帧上比进度才有意义：暂停/收尾那几帧本来就会归零。
func anyDownloading(task Task) bool {
	return task.Status == TaskRunning
}

// TestCancelThenResumeStartsFromZero 钉住取消的语义不被「暂停保留断点」改坏：
// 用户点「取消」是明确放弃，半截 .tmp 与断点记录都要消失，再点继续就从 0 开始。
func TestCancelThenResumeStartsFromZero(t *testing.T) {
	const size = 40 * ChunkSize

	dir := t.TempDir()
	media := &tmedia.Media{Name: "b.mp4", Size: size}
	src := &recorderSource{size: size}
	store := &upsertPartials{}

	m := NewManager(Options{
		Partial:     store,
		Resolver:    fakeResolver{media: media},
		ChunkSource: func(*Elem) ChunkSource { return src },
		Threads:     1,
		Limit:       1,
	})

	id, err := m.Start(context.Background(), dir, []ItemSpec{{ChatID: 1, ChatName: "A", MessageID: 20, OriginalName: "b.mp4"}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitFor(t, "下载出进度", 5*time.Second, func() bool {
		task, ok := m.Get(id)
		return ok && task.DownloadedBytes >= 6*ChunkSize
	})
	if err := m.Cancel(id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	waitFor(t, "任务进入已取消", 10*time.Second, func() bool {
		task, ok := m.Get(id)
		return ok && task.Status == TaskCanceled
	})
	// 取消后收尾会把 .tmp 与断点一起清掉，等它安静下来
	waitFor(t, "取消后断点清空", 10*time.Second, func() bool {
		recs, _ := store.ListPartials(context.Background())
		for _, rec := range recs {
			if _, err := os.Stat(rec.TmpPath); err == nil {
				return false
			}
		}
		return len(recs) == 0
	})

	beforeResume := len(src.offsets())
	// 取消过的任务走「继续未完成」这条入口（ResumeTask 只接受「已暂停」）。
	if err := m.ResumeUnfinished(context.Background(), id); err != nil {
		t.Fatalf("ResumeUnfinished: %v", err)
	}
	waitFor(t, "下载完成", 30*time.Second, func() bool {
		task, ok := m.Get(id)
		return ok && (task.Status == TaskCompleted || task.Status == TaskFailed)
	})
	task, _ := m.Get(id)
	if task.Status != TaskCompleted {
		t.Fatalf("取消后重下应当完成，实际 status=%s err=%s", task.Status, task.Error)
	}
	after := src.offsets()
	if len(after) <= beforeResume {
		t.Fatalf("取消后重下没有分片请求")
	}
	if got := after[beforeResume]; got != 0 {
		t.Fatalf("取消后重下应从 0 开始，实际首个分片偏移 %d", got)
	}
	got, err := os.ReadFile(filepath.Join(dir, "b.mp4"))
	if err != nil {
		t.Fatalf("读最终文件: %v", err)
	}
	if len(got) != int(size) || !bytes.Equal(got, src.payload(0, size)) {
		t.Fatalf("最终文件长度/内容不对：len=%d want=%d", len(got), size)
	}
}

// 继续之后必须从已落盘的断点续传，进度条不能归零重来。
func TestPauseResumeKeepsProgress(t *testing.T) {
	const size = 40 * ChunkSize

	dir := t.TempDir()
	media := &tmedia.Media{Name: "a.mp4", Size: size}
	src := &recorderSource{size: size}
	store := &upsertPartials{}

	var (
		mu        sync.Mutex
		minAfter  int64 = -1 // 继续之后观察到的最小已下载字节
		seenPause bool
	)

	m := NewManager(Options{
		Partial:     store,
		Resolver:    fakeResolver{media: media},
		ChunkSource: func(*Elem) ChunkSource { return src },
		Threads:     1,
		Limit:       1,
		Notify: func(task Task, fp *FileProgress) {
			mu.Lock()
			defer mu.Unlock()
			if !seenPause {
				return
			}
			// 只看「下载中」的快照：暂停/收尾那几帧的 0 不算数。
			if fp != nil && fp.Status == StatusDownloading {
				if minAfter < 0 || task.DownloadedBytes < minAfter {
					minAfter = task.DownloadedBytes
				}
			}
		},
	})

	id, err := m.Start(context.Background(), dir, []ItemSpec{{ChatID: 1, ChatName: "A", MessageID: 10, OriginalName: "a.mp4"}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	// 下到足够多再暂停
	waitFor(t, "下载出进度", 5*time.Second, func() bool {
		task, ok := m.Get(id)
		return ok && task.DownloadedBytes >= 6*ChunkSize
	})
	if err := m.Pause(id); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	waitFor(t, "任务进入已暂停", 10*time.Second, func() bool {
		task, ok := m.Get(id)
		return ok && task.Status == TaskPaused
	})

	task, _ := m.Get(id)
	pausedBytes := task.DownloadedBytes
	if pausedBytes <= 0 {
		t.Fatalf("暂停时已下载字节 = %d，应当 > 0", pausedBytes)
	}
	// 等这一轮真正收尾完：断点落库、行不再是「下载中」、库里的字节数稳定下来。
	// 不等干净就去点继续，测的就不是用户场景（用户点暂停后总要看一眼再点继续）。
	var (
		recBytes   int64
		lastChange time.Time
	)
	waitFor(t, "暂停收尾完成", 15*time.Second, func() bool {
		rec, ok := store.first()
		if !ok || rec.Bytes <= 0 {
			return false
		}
		task, ok := m.Get(id)
		if !ok || task.Status != TaskPaused {
			return false
		}
		for _, f := range task.Files {
			if f.Status == StatusDownloading || f.Status == StatusPending {
				return false
			}
		}
		if rec.Bytes != recBytes {
			recBytes = rec.Bytes
			lastChange = time.Now()
			return false
		}
		return time.Since(lastChange) > 400*time.Millisecond
	})
	// 收尾完成后界面上停在的数字，就是用户点「继续」前看到的进度。
	if task, ok := m.Get(id); ok && task.DownloadedBytes > pausedBytes {
		pausedBytes = task.DownloadedBytes
	}
	t.Logf("暂停时：任务进度 %d B，断点记录 %d B", pausedBytes, recBytes)
	beforeResume := len(src.offsets())

	mu.Lock()
	seenPause = true
	mu.Unlock()

	// 从「点继续」这一刻开始持续采样任务进度，抓最难看的那一帧：
	// 用户在界面上看到的数字如果掉到断点以下（尤其是 0），就是他说的「进度没了」。
	stopSample := make(chan struct{})
	sampleDone := make(chan struct{})
	go func() {
		defer close(sampleDone)
		for {
			select {
			case <-stopSample:
				return
			default:
			}
			if task, ok := m.Get(id); ok {
				mu.Lock()
				if fp := anyDownloading(task); fp && (minAfter < 0 || task.DownloadedBytes < minAfter) {
					minAfter = task.DownloadedBytes
				}
				mu.Unlock()
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()

	if err := m.ResumeTask(id); err != nil {
		t.Fatalf("ResumeTask: %v", err)
	}

	waitFor(t, "任务重新跑起来", 10*time.Second, func() bool {
		task, ok := m.Get(id)
		return ok && task.Status == TaskRunning
	})
	waitFor(t, "下载完成", 30*time.Second, func() bool {
		task, ok := m.Get(id)
		return ok && (task.Status == TaskCompleted || task.Status == TaskFailed)
	})
	close(stopSample)
	<-sampleDone

	task, _ = m.Get(id)
	if task.Status != TaskCompleted {
		t.Fatalf("继续后应当完成，实际 status=%s err=%s", task.Status, task.Error)
	}

	after := src.offsets()
	if len(after) <= beforeResume {
		t.Fatalf("继续之后没有任何分片请求：before=%d after=%d", beforeResume, len(after))
	}
	firstAfter := after[beforeResume]

	mu.Lock()
	low := minAfter
	mu.Unlock()
	if low >= 0 && low < pausedBytes {
		t.Fatalf("继续之后进度条掉到 %d B（暂停时 %d B），用户看到的就是「进度没了」", low, pausedBytes)
	}
	if firstAfter == 0 {
		t.Fatalf("继续之后第一个分片偏移是 0：整文件重下了（断点 %d B）", recBytes)
	}

	got, err := os.ReadFile(filepath.Join(dir, "a.mp4"))
	if err != nil {
		t.Fatalf("读最终文件: %v", err)
	}
	if len(got) != int(size) || !bytes.Equal(got, src.payload(0, size)) {
		t.Fatalf("最终文件长度/内容不对：len=%d want=%d", len(got), size)
	}
	t.Logf("续传 ok：断点 %d B，继续首个分片偏移 %d，续传后最小进度 %d B", recBytes, firstAfter, low)
}
