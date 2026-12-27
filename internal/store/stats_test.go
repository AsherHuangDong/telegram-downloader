package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStorageStatsAndDupGroups(t *testing.T) {
	h := openTestHistory(t)
	ctx := context.Background()
	dir := t.TempDir()

	write := func(name string, size int) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	oldCopy := write("a-old.mp4", 10)
	newCopy := write("a-new.mp4", 10)
	single := write("b.mp4", 20)

	add := func(msgID int, docID int64, path string, size int64) {
		if _, err := h.Append(ctx, HistoryRecord{
			ChatID: 1, ChatName: "c", MessageID: msgID, DocID: docID,
			FileName: filepath.Base(path), SavedAs: filepath.Base(path),
			Path: path, Size: size, Status: StatusCompleted,
		}); err != nil {
			t.Fatalf("Append 失败: %v", err)
		}
	}
	add(1, 501, oldCopy, 10)
	add(2, 501, newCopy, 10)
	add(3, 502, single, 20)

	stats, err := h.StorageStats(ctx)
	if err != nil {
		t.Fatalf("StorageStats 失败: %v", err)
	}
	if stats.DownloadedFiles != 3 || stats.DownloadedBytes != 40 {
		t.Fatalf("已下载统计不对: %+v", stats)
	}
	if stats.DupGroups != 1 || stats.ReclaimableBytes != 10 {
		t.Fatalf("重复统计不对: %+v", stats)
	}

	groups, err := h.DupGroups(ctx, 50)
	if err != nil {
		t.Fatalf("DupGroups 失败: %v", err)
	}
	if len(groups) != 1 {
		t.Fatalf("应该只有一组重复，实际 %d 组", len(groups))
	}
	g := groups[0]
	if g.DocID != 501 || len(g.Copies) != 2 || g.Reclaimable != 10 {
		t.Fatalf("重复组内容不对: %+v", g)
	}
	if !g.Copies[0].Exists || !g.Copies[1].Exists {
		t.Fatalf("两份都应标记存在: %+v", g.Copies)
	}

	known, err := h.KnownPaths(ctx)
	if err != nil {
		t.Fatalf("KnownPaths 失败: %v", err)
	}
	for _, p := range []string{oldCopy, newCopy, single} {
		if _, ok := known[strings.ToLower(p)]; !ok {
			t.Fatalf("已知路径里缺少 %s", p)
		}
	}

	// 删掉一条记录（模拟清理副本），重复组应该少一份。
	if n, err := h.DeleteByPath(ctx, 501, oldCopy); err != nil || n != 1 {
		t.Fatalf("DeleteByPath 不对: n=%d err=%v", n, err)
	}
	groups, _ = h.DupGroups(ctx, 50)
	if len(groups) != 0 {
		t.Fatalf("删掉一份后不该还有重复组: %+v", groups)
	}
}
