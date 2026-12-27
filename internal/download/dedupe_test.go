package download

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iyear/tdl/core/tmedia"
)

// fakeHistory 同时实现 HistoryWriter 与 ExistingLookup（秒传查找）。
type fakeHistory struct {
	// rows 记录所有写入。
	rows []fakeHistoryRow
	// byDoc 模拟「历史里已有的同一份文件」。
	byDoc map[int64][]string
}

type fakeHistoryRow struct {
	ChatID    int64
	MessageID int
	DocID     int64
	FileName  string
	SavedAs   string
	Path      string
	Size      int64
	Status    string
	Note      string
}

func (f *fakeHistory) Append(ctx context.Context, taskID string, chatID int64, chatName string,
	messageID int, docID int64, fileName, savedAs, path string, size int64, status, errMsg string) error {
	f.rows = append(f.rows, fakeHistoryRow{
		ChatID: chatID, MessageID: messageID, DocID: docID,
		FileName: fileName, SavedAs: savedAs, Path: path, Size: size,
		Status: status, Note: errMsg,
	})
	return nil
}

func (f *fakeHistory) PathsByDoc(ctx context.Context, docID int64, size int64, limit int) ([]string, error) {
	return f.byDoc[docID], nil
}

// fakeDocResolver 是会返回内容标识的解析器。
type fakeDocResolver struct {
	media *tmedia.Media
	docID int64
}

func (f fakeDocResolver) ResolveMedia(ctx context.Context, chatID int64, messageID int) (*tmedia.Media, error) {
	return f.media, nil
}

func (f fakeDocResolver) ResolveDocID(ctx context.Context, chatID int64, messageID int) (int64, error) {
	return f.docID, nil
}

// TestPrepareDedupesExistingFile 验证「同一份文件本地已有」时不再创建下载元素：
// 直接完成、硬链接到目标目录、历史里记一句秒传。
func TestPrepareDedupesExistingFile(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	size := int64(8192)

	src := filepath.Join(srcDir, "a.mp4")
	if err := os.WriteFile(src, bytes.Repeat([]byte("v"), int(size)), 0o644); err != nil {
		t.Fatalf("write src: %v", err)
	}

	h := &fakeHistory{byDoc: map[int64][]string{777: {src}}}
	m := NewManager(Options{
		Resolver: fakeDocResolver{media: &tmedia.Media{Name: "a.mp4", Size: size}, docID: 777},
		History:  h,
	})
	task := &Task{
		ID:    "task-dedupe",
		Dir:   dstDir,
		Items: []ItemSpec{{ChatID: 1, ChatName: "A", MessageID: 10, OriginalName: "a.mp4"}},
	}

	elems, err := m.prepare(context.Background(), task, 1)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(elems) != 0 {
		t.Fatalf("秒传不该产生下载元素，got %d", len(elems))
	}

	dst := filepath.Join(dstDir, "a.mp4")
	di, err := os.Stat(dst)
	if err != nil {
		t.Fatalf("目标文件应已就位: %v", err)
	}
	if di.Size() != size {
		t.Fatalf("目标文件大小 = %d, want %d", di.Size(), size)
	}
	si, _ := os.Stat(src)
	if !os.SameFile(si, di) {
		t.Fatalf("同一磁盘上应该是硬链接（不额外占空间）")
	}

	if len(h.rows) != 1 {
		t.Fatalf("history rows = %d, want 1", len(h.rows))
	}
	row := h.rows[0]
	if row.Status != StatusCompleted || row.DocID != 777 || row.Size != size {
		t.Fatalf("history row = %+v", row)
	}
	if !strings.Contains(row.Note, "秒传") {
		t.Fatalf("history note = %q, want 秒传", row.Note)
	}
}

// TestPrepareDedupeFallsBackWhenFileGone 验证历史里有记录但文件已被删掉时，
// 秒传必须放弃、退回正常下载（生成下载元素），不能拿一个不存在的源交付。
func TestPrepareDedupeFallsBackWhenFileGone(t *testing.T) {
	dstDir := t.TempDir()
	h := &fakeHistory{byDoc: map[int64][]string{888: {filepath.Join(t.TempDir(), "gone.mp4")}}}
	m := NewManager(Options{
		Resolver: fakeDocResolver{media: &tmedia.Media{Name: "a.mp4", Size: 4096}, docID: 888},
		History:  h,
	})
	task := &Task{
		ID:    "task-fallback",
		Dir:   dstDir,
		Items: []ItemSpec{{ChatID: 1, ChatName: "A", MessageID: 11, OriginalName: "a.mp4"}},
	}

	elems, err := m.prepare(context.Background(), task, 1)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(elems) != 1 {
		t.Fatalf("源文件已不存在，应退回正常下载，got %d elems", len(elems))
	}
	_ = elems[0].Close()
	for _, row := range h.rows {
		if row.Status == StatusCompleted {
			t.Fatalf("不该有完成的记录: %+v", row)
		}
	}
}

// TestMaterializeExplicitPathCopies 验证「另存为」指定路径时是复制（独立文件），
// 而不是把两个路径绑成一个 inode。
func TestMaterializeExplicitPathCopies(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	src := filepath.Join(srcDir, "a.mp4")
	body := bytes.Repeat([]byte("z"), 4096)
	if err := os.WriteFile(src, body, 0o644); err != nil {
		t.Fatalf("write src: %v", err)
	}

	m := NewManager(Options{})
	target := filepath.Join(dstDir, "另存为.mp4")
	got, note, err := m.materialize(src, dstDir, "a.mp4", target)
	if err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if got != target {
		t.Fatalf("path = %q, want %q", got, target)
	}
	if !strings.Contains(note, "复制") {
		t.Fatalf("note = %q, want 复制", note)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if !bytes.Equal(data, body) {
		t.Fatalf("复制内容不一致")
	}
	si, _ := os.Stat(src)
	ti, _ := os.Stat(target)
	if os.SameFile(si, ti) {
		t.Fatalf("另存为应该是独立副本，不是硬链接")
	}
}
