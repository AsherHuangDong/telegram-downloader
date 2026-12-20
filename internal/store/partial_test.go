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
