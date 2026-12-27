package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestHistoryDocIDAndPaths 验证 doc_id 落库、按内容标识能找到本地路径。
func TestHistoryDocIDAndPaths(t *testing.T) {
	dir := t.TempDir()
	h, err := OpenHistory(filepath.Join(dir, "history.db"))
	if err != nil {
		t.Fatalf("OpenHistory: %v", err)
	}
	defer func() { _ = h.Close() }()

	ctx := context.Background()
	a := filepath.Join(dir, "a.mp4")
	b := filepath.Join(dir, "b.mp4")
	for _, rec := range []HistoryRecord{
		{ChatID: 1, ChatName: "A", MessageID: 10, DocID: 999, FileName: "a.mp4",
			SavedAs: "a.mp4", Path: a, Size: 500, Status: StatusCompleted, CreatedAt: time.Now().Add(-time.Minute)},
		{ChatID: 2, ChatName: "B", MessageID: 20, DocID: 999, FileName: "b.mp4",
			SavedAs: "b.mp4", Path: b, Size: 500, Status: StatusCompleted, CreatedAt: time.Now()},
		{ChatID: 3, ChatName: "C", MessageID: 30, DocID: 999, FileName: "c.mp4",
			SavedAs: "c.mp4", Path: filepath.Join(dir, "c.mp4"), Size: 500, Status: StatusFailed, CreatedAt: time.Now()},
	} {
		if _, err = h.Append(ctx, rec); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	recs, err := h.List(ctx, HistoryQuery{Limit: 10})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(recs) != 3 || recs[0].DocID != 999 {
		t.Fatalf("doc_id 没有落库: %+v", recs)
	}

	paths, err := h.PathsByDoc(ctx, 999, 500, 8)
	if err != nil {
		t.Fatalf("PathsByDoc: %v", err)
	}
	if len(paths) != 2 {
		t.Fatalf("paths = %v, want 2 条完成的记录（失败的不要）", paths)
	}
	if paths[0] != b {
		t.Fatalf("paths[0] = %q, want 最新的那条 %q", paths[0], b)
	}

	// 大小不一致时不命中：秒传只认「同一个文件」。
	if got, _ := h.PathsByDoc(ctx, 999, 501, 8); len(got) != 0 {
		t.Fatalf("大小不同不该命中: %v", got)
	}
}

// TestHistoryBackfillsDocIDFromIndex 验证老历史没有 doc_id 时，按片库里的
// (会话, 消息) → document_id 回填：先前下过的文件不用重下也能秒传。
func TestHistoryBackfillsDocIDFromIndex(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "history.db")
	ctx := context.Background()

	h, err := OpenHistory(path)
	if err != nil {
		t.Fatalf("OpenHistory: %v", err)
	}
	// 先写一条「没有 doc_id」的历史（模拟旧版本），再补片库索引。
	if _, err = h.Append(ctx, HistoryRecord{
		ChatID: 42, ChatName: "频道", MessageID: 7, FileName: "x.mp4",
		SavedAs: "x.mp4", Path: filepath.Join(dir, "x.mp4"), Size: 100,
		Status: StatusCompleted,
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	idx := h.Index()
	if _, _, err = idx.Upsert(ctx, 42, "频道", "channel", []MsgEntry{
		{ChatID: 42, MessageID: 7, Kind: "video", DocumentID: 1234, Size: 100, Name: "x.mp4"},
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	_ = h.Close()

	// 重开一次（迁移会跑回填）。
	h2, err := OpenHistory(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = h2.Close() }()

	recs, err := h2.List(ctx, HistoryQuery{Limit: 10})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(recs) != 1 || recs[0].DocID != 1234 {
		t.Fatalf("doc_id 未回填: %+v", recs)
	}

	// 片库查询要能带出「已下载」标记与重复次数。
	rows, err := h2.Index().Search(ctx, MsgQuery{ChatID: 42, Limit: 10})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if !rows[0].Downloaded || rows[0].SavedPath == "" {
		t.Fatalf("索引条目应标记为已下载: %+v", rows[0])
	}
	if rows[0].DupCount != 1 {
		t.Fatalf("DupCount = %d, want 1", rows[0].DupCount)
	}
}
