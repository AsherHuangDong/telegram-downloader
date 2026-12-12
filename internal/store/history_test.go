package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestHistory(t *testing.T) {
	dir := t.TempDir()
	h, err := OpenHistory(filepath.Join(dir, "history.db"))
	if err != nil {
		t.Fatalf("OpenHistory: %v", err)
	}
	defer func() { _ = h.Close() }()

	ctx := context.Background()

	// 初始应为空。
	n, err := h.Count(ctx)
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if n != 0 {
		t.Fatalf("initial Count = %d, want 0", n)
	}

	// 插入三条。
	for i, rec := range []HistoryRecord{
		{ChatID: 100, ChatName: "频道A", MessageID: 1, FileName: "a.jpg",
			SavedAs: "a.jpg", Path: filepath.Join(dir, "a.jpg"), Size: 100,
			Status: StatusCompleted, CreatedAt: time.Now().Add(-2 * time.Hour)},
		{ChatID: 200, ChatName: "群组B", MessageID: 2, FileName: "b.mp4",
			SavedAs: "我的视频.mp4", Path: filepath.Join(dir, "b.mp4"), Size: 200,
			Status: StatusCompleted, CreatedAt: time.Now().Add(-time.Hour)},
		{ChatID: 300, ChatName: "私聊C", MessageID: 3, FileName: "c.zip",
			SavedAs: "c.zip", Path: filepath.Join(dir, "c.zip"), Size: 300,
			Status: StatusFailed, Error: "网络中断", CreatedAt: time.Now()},
	} {
		if _, err = h.Append(ctx, rec); err != nil {
			t.Fatalf("Append #%d: %v", i, err)
		}
	}

	// 计数应为 3。
	if n, err = h.Count(ctx); err != nil {
		t.Fatalf("Count: %v", err)
	}
	if n != 3 {
		t.Fatalf("Count = %d, want 3", n)
	}

	// 列表按时间倒序：最新的在首位。
	recs, err := h.List(ctx, HistoryQuery{Limit: 10})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(recs) != 3 {
		t.Fatalf("List len = %d, want 3", len(recs))
	}
	if recs[0].ChatName != "私聊C" {
		t.Errorf("List[0].ChatName = %q, want %q", recs[0].ChatName, "私聊C")
	}
	if recs[0].Status != StatusFailed || recs[0].Error != "网络中断" {
		t.Errorf("failed record = %+v", recs[0])
	}

	// 按状态过滤。
	failed, err := h.List(ctx, HistoryQuery{Status: StatusFailed})
	if err != nil {
		t.Fatalf("List filtered: %v", err)
	}
	if len(failed) != 1 {
		t.Fatalf("filtered len = %d, want 1", len(failed))
	}

	// 自定义文件名应被保留。
	if recs[1].SavedAs != "我的视频.mp4" {
		t.Errorf("SavedAs = %q, want %q", recs[1].SavedAs, "我的视频.mp4")
	}

	// 删除一条。
	if err = h.Delete(ctx, recs[0].ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if n, _ = h.Count(ctx); n != 2 {
		t.Errorf("Count after delete = %d, want 2", n)
	}

	// 清空。
	if err = h.Clear(ctx); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if n, _ = h.Count(ctx); n != 0 {
		t.Errorf("Count after clear = %d, want 0", n)
	}
}

// TestHistoryMigration 验证重复打开不会重复建表或报错。
func TestHistoryMigration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "history.db")
	ctx := context.Background()

	h, err := OpenHistory(path)
	if err != nil {
		t.Fatalf("OpenHistory: %v", err)
	}
	if _, err = h.Append(ctx, HistoryRecord{ChatID: 1, Status: StatusCompleted}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	_ = h.Close()

	// 再次打开（迁移应幂等）。
	h2, err := OpenHistory(path)
	if err != nil {
		t.Fatalf("reopen OpenHistory: %v", err)
	}
	defer func() { _ = h2.Close() }()

	if n, _ := h2.Count(ctx); n != 1 {
		t.Errorf("Count after reopen = %d, want 1", n)
	}
}
