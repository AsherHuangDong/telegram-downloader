package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestSavePartialUpsertsByTmpPath(t *testing.T) {
	h, err := OpenHistory(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	ctx := context.Background()
	rec := PartialRecord{
		ChatID: 1, ChatName: "测试会话", MessageID: 42,
		FileName: "a.bin", SaveName: "a.bin",
		Dir: `D:\dl`, TmpPath: `D:\dl\a.bin.tmp`,
		Size: 1000, Bytes: 200, TaskID: "task-abc",
	}
	id, err := h.SavePartial(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("SavePartial 未返回记录 ID")
	}

	// 同一个临时文件再次保存应更新而不是新增。
	rec.Bytes = 600
	id2, err := h.SavePartial(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if id2 != id {
		t.Fatalf("upsert 产生了新记录：%d != %d", id2, id)
	}

	list, err := h.ListPartials(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("记录数 = %d, want 1", len(list))
	}
	if list[0].Bytes != 600 {
		t.Fatalf("bytes = %d, want 600", list[0].Bytes)
	}
	if list[0].ChatName != "测试会话" || list[0].MessageID != 42 {
		t.Fatalf("记录内容错误: %+v", list[0])
	}
	// 任务 ID 要能存住：重启后靠它把断点还原回各自的任务卡。
	if list[0].TaskID != "task-abc" {
		t.Fatalf("task_id = %q, want task-abc", list[0].TaskID)
	}

	if err = h.DeletePartialByTmp(ctx, rec.TmpPath); err != nil {
		t.Fatal(err)
	}
	list, err = h.ListPartials(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("删除后仍有 %d 条记录", len(list))
	}
}

// TestSavePartialKeepsBiggerBytes 验证同一个临时文件的进度只增不减：
// 旧一轮收尾迟到、或者某次回调只带了更小的字节数，都不能把已经记下的进度改小，
// 否则下次续传会从更靠前的位置重下（用户看到的就是「进度丢了」）。
func TestSavePartialKeepsBiggerBytes(t *testing.T) {
	h, err := OpenHistory(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	ctx := context.Background()
	rec := PartialRecord{
		ChatID: 1, MessageID: 42, FileName: "a.bin", SaveName: "a.bin",
		Dir: `D:\dl`, TmpPath: `D:\dl\a.bin.tmp`, Size: 1000, Bytes: 600,
	}
	if _, err = h.SavePartial(ctx, rec); err != nil {
		t.Fatal(err)
	}
	rec.Bytes = 100
	if _, err = h.SavePartial(ctx, rec); err != nil {
		t.Fatal(err)
	}
	list, err := h.ListPartials(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Bytes != 600 {
		t.Fatalf("bytes = %+v, want 600（不允许被改小）", list)
	}

	// 文件换了（size 不同）则允许重算。
	rec.Size = 2000
	rec.Bytes = 0
	if _, err = h.SavePartial(ctx, rec); err != nil {
		t.Fatal(err)
	}
	list, err = h.ListPartials(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Bytes != 0 {
		t.Fatalf("新文件 bytes = %+v, want 0", list)
	}
}
