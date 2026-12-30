package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/pczx/telegram-downloader/internal/store"
)

// TestBinarySnapshotMode 是「会话库被占着」的端到端回归：
// 起一份会话库副本 → 本进程用 bbolt 占住锁 → 跑真的 tgsearch.exe → 看 meta。
//
// 三个开关都要给，否则跳过（CI 上没有会话库，不该因此判失败）：
//
//	TG_E2E_KV   一份可用的 session/kv.db（会被复制，不会修改原件）
//	TG_E2E_EXE  编译好的 tgsearch.exe
//	TG_E2E_Q    搜索关键词（默认「第二季」）
//
// 它验证的事：快照可读、readMode/databaseLocked 正确、DATA_STALE 判定生效、
// 源库一个字节都没被改、被锁时不会无限等待。
func TestBinarySnapshotMode(t *testing.T) {
	kvSrc := os.Getenv("TG_E2E_KV")
	exe := os.Getenv("TG_E2E_EXE")
	if kvSrc == "" || exe == "" {
		t.Skip("未提供 TG_E2E_KV / TG_E2E_EXE，跳过二进制级快照回归")
	}
	q := os.Getenv("TG_E2E_Q")
	if q == "" {
		q = "第二季"
	}

	dataDir := t.TempDir()
	sessionDir := filepath.Join(dataDir, "session")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("建临时数据目录失败: %v", err)
	}
	dst := filepath.Join(sessionDir, "kv.db")
	raw, err := os.ReadFile(kvSrc)
	if err != nil {
		t.Fatalf("读源会话库失败: %v", err)
	}
	if err := os.WriteFile(dst, raw, 0o600); err != nil {
		t.Fatalf("写副本失败: %v", err)
	}
	// 把副本的时间调到 3 天前，用来验证 DATA_STALE 判定（只动副本，不动原件）
	old := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(dst, old, old); err != nil {
		t.Fatalf("改副本时间失败: %v", err)
	}

	holder, err := store.OpenKV(dst)
	if err != nil {
		t.Fatalf("占锁失败: %v", err)
	}
	defer holder.Close()
	// 占锁方打开时会写一次 bucket，会把 mtime 刷新成现在；所以「旧数据」要在它之后再造。
	if err := os.Chtimes(dst, old, old); err != nil {
		t.Fatalf("再次改副本时间失败: %v", err)
	}
	before := hashFile(t, dst)

	type metaOut struct {
		ReadMode          string   `json:"readMode"`
		DatabaseLocked    bool     `json:"databaseLocked"`
		SnapshotCreatedAt string   `json:"snapshotCreatedAt"`
		SourceDBMtime     string   `json:"sourceDbMtime"`
		DataAgeSeconds    *int64   `json:"dataAgeSeconds"`
		Status            string   `json:"status"`
		ErrorCode         *string  `json:"errorCode"`
		Warnings          []string `json:"warnings"`
	}
	runOnce := func(staleAfter string) (metaOut, time.Duration) {
		out := filepath.Join(t.TempDir(), "result.json")
		args := []string{"-global", "-q", q, "-limit", "1", "-timeout", "90", "-direct", "off", "-out", out}
		if staleAfter != "" {
			args = append(args, "-stale-after", staleAfter)
		}
		cmd := exec.Command(exe, args...)
		cmd.Env = append(os.Environ(), "TD_GUI_DATA_DIR="+dataDir)
		start := time.Now()
		combined, err := cmd.CombinedOutput()
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("tgsearch 失败（%v）：%s", err, combined)
		}
		body, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("读结果失败: %v", err)
		}
		var obj struct {
			Meta metaOut `json:"meta"`
			Hits []any   `json:"hits"`
		}
		if err := json.Unmarshal(body, &obj); err != nil {
			t.Fatalf("解析结果失败: %v\n%s", err, body)
		}
		if obj.Meta.ReadMode != "snapshot" {
			t.Fatalf("被占用时应走快照，实际 readMode=%q，输出: %s", obj.Meta.ReadMode, combined)
		}
		if !obj.Meta.DatabaseLocked || obj.Meta.SnapshotCreatedAt == "" {
			t.Fatalf("meta 不完整: %+v", obj.Meta)
		}
		if elapsed > 30*time.Second {
			t.Fatalf("被占用时耗时 %s，疑似在等锁", elapsed)
		}
		return obj.Meta, elapsed
	}

	fresh, d1 := runOnce("")
	if fresh.Status != statusPartial {
		t.Fatalf("快照读取应标 PARTIAL_SUCCESS，实际 %s", fresh.Status)
	}
	if fresh.DataAgeSeconds == nil || *fresh.DataAgeSeconds < 3600 {
		t.Fatalf("副本应识别为 3 天前的数据，实际 %+v", fresh.DataAgeSeconds)
	}

	stale, d2 := runOnce("3600")
	if stale.Status != statusDataStale {
		t.Fatalf("给 -stale-after 3600 应标 DATA_STALE，实际 %s", stale.Status)
	}
	if stale.ErrorCode == nil || *stale.ErrorCode != statusDataStale {
		t.Fatalf("DATA_STALE 时 errorCode 应同步，实际 %+v", stale.ErrorCode)
	}

	if after := hashFile(t, dst); after != before {
		t.Fatalf("快照路径改动了会话库：before=%s after=%s", before, after)
	}
	t.Logf("快照模式 ok：普通 %s，过期阈值 %s，源库未变 %s", d1.Round(time.Millisecond), d2.Round(time.Millisecond), before[:12])
}
