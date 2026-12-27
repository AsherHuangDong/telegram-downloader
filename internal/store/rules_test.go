package store

import (
	"context"
	"path/filepath"
	"testing"
)

func openTestHistory(t *testing.T) *History {
	t.Helper()
	h, err := OpenHistory(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func TestRulesCRUDAndHits(t *testing.T) {
	h := openTestHistory(t)
	ctx := context.Background()

	id, err := h.SaveRule(ctx, Rule{
		Name: "追修仙", Enabled: true, ChatID: 42, ChatName: "某频道",
		Keyword: "修仙,合集", Kinds: "video", MinSize: 10, Action: RuleActionDownload, TargetDir: `D:\dl`,
	})
	if err != nil {
		t.Fatalf("SaveRule 失败: %v", err)
	}
	if id == 0 {
		t.Fatal("新建规则没拿到 ID")
	}

	list, err := h.ListRules(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListRules=%v err=%v", list, err)
	}
	if list[0].Keyword != "修仙,合集" || !list[0].Enabled {
		t.Fatalf("规则内容不对: %+v", list[0])
	}

	// 更新不覆盖水位与累计计数。
	got := list[0]
	got.Name = "改名"
	got.TargetDir = `D:\dl2`
	if _, err = h.SaveRule(ctx, got); err != nil {
		t.Fatalf("更新规则失败: %v", err)
	}
	touch := func(seen int) {
		if err := h.TouchRule(ctx, id, seen, 99, 1); err != nil {
			t.Fatalf("TouchRule 失败: %v", err)
		}
	}
	touch(120)
	touch(100) // 水位只升不降
	cur, ok, err := h.GetRule(ctx, id)
	if err != nil || !ok {
		t.Fatalf("GetRule=%v ok=%v err=%v", cur, ok, err)
	}
	if cur.LastSeenID != 120 {
		t.Fatalf("水位应保持 120，实际 %d", cur.LastSeenID)
	}
	if cur.Hits != 2 || cur.LastRun != 99 {
		t.Fatalf("运行计数不对: %+v", cur)
	}
	if cur.Name != "改名" || cur.TargetDir != `D:\dl2` {
		t.Fatalf("更新没生效: %+v", cur)
	}

	// 同一规则同一条消息只记一次。
	hit := RuleHit{RuleID: id, ChatID: 42, ChatName: "某频道", MessageID: 500, FileName: "a.mp4", Size: 1, Action: RuleActionDownload}
	added, err := h.AddRuleHit(ctx, hit)
	if err != nil || !added {
		t.Fatalf("第一次写命中失败: added=%v err=%v", added, err)
	}
	added, err = h.AddRuleHit(ctx, hit)
	if err != nil || added {
		t.Fatalf("重复命中应被忽略: added=%v err=%v", added, err)
	}
	hits, err := h.ListRuleHits(ctx, id, 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("ListRuleHits=%v err=%v", hits, err)
	}
	if hits[0].RuleName != "改名" {
		t.Fatalf("命中记录没带上规则名: %+v", hits[0])
	}

	if err = h.DeleteRule(ctx, id); err != nil {
		t.Fatalf("DeleteRule 失败: %v", err)
	}
	if list, _ = h.ListRules(ctx); len(list) != 0 {
		t.Fatalf("删除后还有规则: %+v", list)
	}
	if hits, _ = h.ListRuleHits(ctx, id, 10); len(hits) != 0 {
		t.Fatalf("删除后还有命中记录: %+v", hits)
	}
}

func TestSplitRuleKeywords(t *testing.T) {
	got := SplitRuleKeywords("修仙, 合集、第1-2集；测试  两个")
	want := []string{"修仙", "合集", "第1-2集", "测试", "两个"}
	if len(got) != len(want) {
		t.Fatalf("拆词结果 %v，想要 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("拆词结果 %v，想要 %v", got, want)
		}
	}
}
