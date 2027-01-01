package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pczx/telegram-downloader/internal/evidence"
	"github.com/pczx/telegram-downloader/internal/store"
)

// TestSnapshotPartialPassesSchemaCheck 钉住「快照兜底时 errorCode 与 status 同值」。
//
// 链路全是生产代码，不拼假 meta：
//
//	占住会话库 → openKV 回落只读快照 → searchPayload 组装正文 → writeResult 落 -out 证据包装
//	→ evidence.ValidateBody 回读校验 → 真跑 schemacheck -snapshot（发版门禁里的那个入口）。
//
// 之所以要真跑 schemacheck：这条缺陷（PARTIAL_SUCCESS 只写 status、errorCode 留 null）
// 单测里自己拼 JSON 是发现不了的，只有走一遍门禁才会红。
func TestSnapshotPartialPassesSchemaCheck(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kv.db")

	// 先建库再关掉，作为「下载器已经打开过的会话库」
	seed, err := store.OpenKV(path)
	if err != nil {
		t.Fatalf("建测试会话库失败: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("关闭测试会话库失败: %v", err)
	}

	// 模拟下载器：一直占着锁不放
	holder, err := store.OpenKV(path)
	if err != nil {
		t.Fatalf("占锁失败: %v", err)
	}
	defer holder.Close()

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

	if meta.Status != statusPartial {
		t.Fatalf("快照兜底应标 %s，实际 %s", statusPartial, meta.Status)
	}
	if meta.ErrorCode == nil || *meta.ErrorCode != statusPartial {
		t.Fatalf("非成功态必须带同值 errorCode（期望 %s），实际 %v", statusPartial, meta.ErrorCode)
	}

	// 生产路径组装正文：hits 给空数组，别让 json 编成 null；pages 至少 1（真实搜索至少跑过 1 页）
	res := pagedSearch{hits: []outHit{}, pages: 1}
	payload := searchPayload(0, "占位会话", "冷案重启", "media", res, meta)
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("组装正文失败: %v", err)
	}
	out := filepath.Join(t.TempDir(), "snapshot.json")
	if err := writeResult(body, out, meta); err != nil {
		t.Fatalf("写证据包装失败: %v", err)
	}

	// 先用 evidence 自己的回读校验兜一遍（与 schemacheck 同一套规则，报错信息更细）
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("读证据包装失败: %v", err)
	}
	hdr, snapBody, err := evidence.ParseSnapshot(raw)
	if err != nil {
		t.Fatalf("证据包装头区不可解析: %v", err)
	}
	if problems := evidence.ValidateBody(snapBody, hdr); len(problems) > 0 {
		t.Fatalf("正文深校验未过（%d 条）：%s", len(problems), strings.Join(problems, "; "))
	}

	// 再真跑一次门禁入口
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("定位仓库根失败: %v", err)
	}
	name := "schemacheck"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	exe := filepath.Join(t.TempDir(), name)
	build := exec.Command("go", "build", "-trimpath", "-o", exe, "./cmd/schemacheck")
	build.Dir = root
	if buildOut, err := build.CombinedOutput(); err != nil {
		t.Fatalf("构建 schemacheck 失败（%v）：%s", err, buildOut)
	}
	check := exec.Command(exe, "-snapshot", out)
	check.Dir = root
	checkOut, err := check.CombinedOutput()
	if err != nil {
		t.Fatalf("schemacheck -snapshot 未过（%v）：%s", err, checkOut)
	}
	t.Logf("schemacheck -snapshot 通过：%s", strings.TrimSpace(string(checkOut)))
}
