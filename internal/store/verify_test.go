package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyLocalFilesMarksMissingAndRestores(t *testing.T) {
	h := openTestHistory(t)
	ctx := context.Background()
	dir := t.TempDir()

	present := filepath.Join(dir, "在.mp4")
	if err := os.WriteFile(present, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(dir, "被删了.mp4")

	for _, rec := range []HistoryRecord{
		{ChatID: 1, ChatName: "c", MessageID: 1, DocID: 101, FileName: "a.mp4", SavedAs: "a.mp4", Path: present, Size: 5, Status: StatusCompleted},
		{ChatID: 1, ChatName: "c", MessageID: 2, DocID: 102, FileName: "b.mp4", SavedAs: "b.mp4", Path: gone, Size: 7, Status: StatusCompleted},
	} {
		if _, err := h.Append(ctx, rec); err != nil {
			t.Fatalf("Append 失败: %v", err)
		}
	}

	res, err := h.VerifyLocalFiles(ctx, 100)
	if err != nil {
		t.Fatalf("VerifyLocalFiles 失败: %v", err)
	}
	if res.Checked != 2 || res.Missing != 1 || res.Restored != 0 {
		t.Fatalf("核对结果不对: %+v", res)
	}

	recs, _ := h.List(ctx, HistoryQuery{Limit: 10})
	for _, r := range recs {
		wantMissing := r.Path == gone
		if r.FileMissing != wantMissing {
			t.Fatalf("%s 的 fileMissing=%v，想要 %v", r.Path, r.FileMissing, wantMissing)
		}
	}

	// 丢失的那份不该再被秒传命中。
	paths, err := h.PathsByDoc(ctx, 102, 7, 8)
	if err != nil {
		t.Fatalf("PathsByDoc 失败: %v", err)
	}
	if len(paths) != 0 {
		t.Fatalf("丢失的文件仍然被当成本地已有: %v", paths)
	}
	// 还在的那份照旧命中。
	if paths, _ = h.PathsByDoc(ctx, 101, 5, 8); len(paths) != 1 {
		t.Fatalf("存在的文件应该命中，实际 %v", paths)
	}

	// 用户把文件搬回来 → 下一次核对自动恢复。
	if err := os.WriteFile(gone, []byte("back"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = h.VerifyLocalFiles(ctx, 100)
	if err != nil {
		t.Fatalf("第二次核对失败: %v", err)
	}
	if res.Restored != 1 || res.Missing != 0 {
		t.Fatalf("恢复结果不对: %+v", res)
	}
	if paths, _ = h.PathsByDoc(ctx, 102, 7, 8); len(paths) != 1 {
		t.Fatalf("恢复后应该重新命中，实际 %v", paths)
	}
}
