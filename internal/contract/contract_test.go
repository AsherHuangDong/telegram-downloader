package contract

// contract_test.go：契约抽取器与基线比对的测试。
//
// 两条主线：
//  1. 基线 = 当前源码（Build 出来与 baseline.json 完全一致），否则门禁跑起来就红；
//  2. 差异识别（新增/删除 flag、结构体字段、正文键）真的能抓到，别做成"总是通过"。

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// repoRoot 从测试文件位置回溯到仓库根（internal/contract → 两级上）。
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("拿不到测试文件路径")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(file)))
}

func TestBuildFindsKnownContract(t *testing.T) {
	snap, err := Build(repoRoot(t))
	if err != nil {
		t.Fatalf("抽取契约失败: %v", err)
	}
	// 11 个旧 flag 必须都在（章程：对外一字不动）。
	for _, old := range []string{"chat", "q", "kind", "limit", "timeout", "out", "batch", "jobs", "direct", "global", "stale-after"} {
		if !contains(snap.Flags, old) {
			t.Fatalf("旧 flag -%s 没抽到（抽取器与源码脱节）", old)
		}
	}
	// 0.3.1 新增的两个 flag。
	for _, add := range []string{"pages", "cursor"} {
		if !contains(snap.Flags, add) {
			t.Fatalf("flag -%s 没抽到", add)
		}
	}
	// 正文键集必须包含对下游最关键的几个。
	for _, key := range []string{"chatId", "hits", "total", "scanned", "hasMore", "pages", "nextCursor", "meta"} {
		if !contains(snap.Payload[PayloadFunc], key) {
			t.Fatalf("正文键 %s 没抽到", key)
		}
	}
	// 结构体字段：命中体与千篇一律最容易被动的地方。
	if !contains(snap.Structs["outHit"], "groupedId") {
		t.Fatal("outHit.groupedId 没抽到")
	}
	if !contains(snap.Structs["readMeta"], "readMode") {
		t.Fatal("readMeta.readMode 没抽到")
	}
	if !contains(snap.Structs["searchOut"], "nextCursor") {
		t.Fatal("searchOut.nextCursor 没抽到")
	}
}

func TestBaselineMatchesSource(t *testing.T) {
	root := repoRoot(t)
	snap, err := Build(root)
	if err != nil {
		t.Fatalf("抽取契约失败: %v", err)
	}
	base, err := Load(filepath.Join(root, filepath.FromSlash(BaselineRelPath)))
	if err != nil {
		t.Fatalf("读基线失败（先跑 go run ./cmd/schemacheck -write-contract）: %v", err)
	}
	if problems := Diff(base, snap); len(problems) > 0 {
		t.Fatalf("基线已与源码不一致 %d 处:\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

func TestDiffDetectsChanges(t *testing.T) {
	base := Snapshot{
		Flags:   []string{"chat", "out"},
		Payload: map[string][]string{PayloadFunc: {"chatId", "hits"}},
		Structs: map[string][]string{"outHit": {"id", "album"}, "readMeta": {"status"}},
	}

	// 完全一致：无差异。
	if got := Diff(base, base); len(got) != 0 {
		t.Fatalf("同一份快照不该有差异: %v", got)
	}

	cases := []struct {
		name   string
		cur    Snapshot
		expect string
	}{
		{
			"删 flag",
			Snapshot{Flags: []string{"chat"}, Payload: base.Payload, Structs: base.Structs},
			"flag 被删或改名: -out",
		},
		{
			"加 flag",
			Snapshot{Flags: []string{"chat", "out", "pages"}, Payload: base.Payload, Structs: base.Structs},
			"flag 新增（需确认不破坏旧语义并更新基线）: -pages",
		},
		{
			"正文键改名",
			Snapshot{Flags: base.Flags, Payload: map[string][]string{PayloadFunc: {"chatId", "items"}}, Structs: base.Structs},
			PayloadFunc + " 正文键被删或改名: hits",
		},
		{
			"字段删除",
			Snapshot{Flags: base.Flags, Payload: base.Payload, Structs: map[string][]string{"outHit": {"id"}, "readMeta": {"status"}}},
			"结构体 outHit 字段被删或改名: album",
		},
		{
			"结构体消失",
			Snapshot{Flags: base.Flags, Payload: base.Payload, Structs: map[string][]string{"outHit": {"id", "album"}}},
			"结构体 readMeta 不见了",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Diff(base, c.cur)
			if len(got) == 0 {
				t.Fatalf("应报差异，实际无")
			}
			joined := strings.Join(got, "\n")
			if !strings.Contains(joined, c.expect) {
				t.Fatalf("没报出 %q，实际:\n%s", c.expect, joined)
			}
		})
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	snap := Snapshot{
		Flags:   []string{"chat"},
		Payload: map[string][]string{PayloadFunc: {"hits"}},
		Structs: map[string][]string{"outHit": {"id"}},
	}
	raw, err := Marshal(snap)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	path := filepath.Join(t.TempDir(), "baseline.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("写临时基线失败: %v", err)
	}
	back, err := Load(path)
	if err != nil {
		t.Fatalf("读回失败: %v", err)
	}
	if got := Diff(snap, back); len(got) != 0 {
		t.Fatalf("往返后出现差异: %v", got)
	}
	if !strings.HasSuffix(string(raw), "\n") {
		t.Fatal("基线文件应以换行结尾")
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
