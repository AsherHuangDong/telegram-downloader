package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/pczx/telegram-downloader/internal/store"
)

// TestOpenKVFallsBackToSnapshotWhenLocked 覆盖「下载器占着会话库时 tgsearch 仍能读」。
//
// 真实条件：另一个进程已经 bbolt 打开 kv.db（独占锁），本进程短探锁必然超时，
// 必须回落只读快照，并且对原库零写入。
func TestOpenKVFallsBackToSnapshotWhenLocked(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kv.db")

	// 先建库（正常打开一次），再关掉，作为「别人的会话库」
	seed, err := store.OpenKV(path)
	if err != nil {
		t.Fatalf("建测试会话库失败: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("关闭测试会话库失败: %v", err)
	}

	before := hashFile(t, path)

	// 模拟下载器：一直占着锁不放（它自己打开时会建 bucket，所以基线要在它之后取）
	holder, err := store.OpenKV(path)
	if err != nil {
		t.Fatalf("占锁失败: %v", err)
	}
	defer holder.Close()
	before = hashFile(t, path)

	kv, clean, meta, err := openKV(path)
	if err != nil {
		t.Fatalf("被占用时应回落快照，实际报错: %v", err)
	}
	defer func() {
		_ = kv.Close()
		if clean != nil {
			clean()
		}
	}()

	if meta.ReadMode != "snapshot" {
		t.Fatalf("readMode 应为 snapshot，实际 %q", meta.ReadMode)
	}
	if !meta.DatabaseLocked {
		t.Fatal("databaseLocked 应为 true")
	}
	if meta.Status != statusPartial {
		t.Fatalf("status 应为 %s，实际 %s", statusPartial, meta.Status)
	}
	if meta.SnapshotCreatedAt == "" {
		t.Fatal("snapshotCreatedAt 不应为空")
	}
	if meta.SourceDBMtime == "" || meta.DataAgeSeconds == nil {
		t.Fatal("应记录源库 mtime 与数据年龄")
	}

	if after := hashFile(t, path); after != before {
		t.Fatalf("快照路径不得修改原库：before=%s after=%s", before, after)
	}
}

// TestClassifyLockErrors 覆盖「锁 / 损坏」两类的识别口径。
func TestClassifyLockErrors(t *testing.T) {
	cases := []struct {
		msg  string
		want string
	}{
		{"open bolt: timeout", statusResourceLocked},
		{"open bolt: 另一个程序正在使用此文件，进程无法访问。", statusResourceLocked},
		{"open bolt: The process cannot access the file because it is being used by another process.", statusResourceLocked},
		{"open bolt: invalid database", statusValidation},
		{"open bolt: unexpected fault address", statusUnknown},
	}
	for _, c := range cases {
		if got := classifyOpenError(errString(c.msg)); got != c.want {
			t.Fatalf("%q 应判为 %s，实际 %s", c.msg, c.want, got)
		}
	}
}

// TestJudgeStale 覆盖「过期数据」判定：0 不判定，超阈值才标 DATA_STALE。
func TestJudgeStale(t *testing.T) {
	age := int64(120)
	meta := newMeta("local")
	meta.DataAgeSeconds = &age

	judgeStale(&meta, 0)
	if meta.Status != statusSuccess {
		t.Fatalf("阈值 0 不应判定，实际 %s", meta.Status)
	}

	judgeStale(&meta, 60)
	if meta.Status != statusDataStale {
		t.Fatalf("超过阈值应标 %s，实际 %s", statusDataStale, meta.Status)
	}
	if meta.ErrorCode == nil || *meta.ErrorCode != statusDataStale {
		t.Fatal("DATA_STALE 时 errorCode 应同步")
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func hashFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 %s 失败: %v", path, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
