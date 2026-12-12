package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/iyear/tdl/core/storage"
)

func TestKV(t *testing.T) {
	dir := t.TempDir()
	kv, err := OpenKV(filepath.Join(dir, "kv.db"))
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	defer func() { _ = kv.Close() }()

	ctx := context.Background()

	// 未写入的键应返回 ErrNotFound。
	if _, err = kv.Get(ctx, "missing"); err == nil {
		t.Fatal("Get on missing key should fail")
	} else if err != storage.ErrNotFound {
		t.Fatalf("Get error = %v, want ErrNotFound", err)
	}

	// 写入后应能读回，且值一致。
	if err = kv.Set(ctx, "k1", []byte("v1")); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got, err := kv.Get(ctx, "k1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(got) != "v1" {
		t.Errorf("Get = %q, want %q", got, "v1")
	}

	// 覆盖写应生效。
	if err = kv.Set(ctx, "k1", []byte("v2")); err != nil {
		t.Fatalf("Set overwrite: %v", err)
	}
	if got, _ = kv.Get(ctx, "k1"); string(got) != "v2" {
		t.Errorf("Get after overwrite = %q, want %q", got, "v2")
	}

	// 删除后应读不到。
	if err = kv.Delete(ctx, "k1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err = kv.Get(ctx, "k1"); err != storage.ErrNotFound {
		t.Errorf("Get after delete err = %v, want ErrNotFound", err)
	}

	// 删除不存在的键不应报错。
	if err = kv.Delete(ctx, "never-existed"); err != nil {
		t.Errorf("Delete missing key err = %v, want nil", err)
	}
}

// TestKVPersistence 验证关闭再打开后数据仍在——
// 这是「重启后免重新登录」的基础。
func TestKVPersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kv.db")
	ctx := context.Background()

	kv, err := OpenKV(path)
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	if err = kv.Set(ctx, "session", []byte("payload")); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err = kv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	kv2, err := OpenKV(path)
	if err != nil {
		t.Fatalf("reopen OpenKV: %v", err)
	}
	defer func() { _ = kv2.Close() }()

	got, err := kv2.Get(ctx, "session")
	if err != nil {
		t.Fatalf("Get after reopen: %v", err)
	}
	if string(got) != "payload" {
		t.Errorf("Get after reopen = %q, want %q", got, "payload")
	}
}
