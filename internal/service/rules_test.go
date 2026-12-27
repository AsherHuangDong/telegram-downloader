package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/pczx/telegram-downloader/internal/download"
	"github.com/pczx/telegram-downloader/internal/store"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// fakeRuleStore 是内存版规则库，够测试用。
type fakeRuleStore struct {
	rules []store.Rule
	hits  map[string]store.RuleHit
	seq   int64
}

func newFakeRuleStore() *fakeRuleStore {
	return &fakeRuleStore{hits: make(map[string]store.RuleHit)}
}

func (f *fakeRuleStore) ListRules(context.Context) ([]store.Rule, error) {
	return append([]store.Rule(nil), f.rules...), nil
}

func (f *fakeRuleStore) GetRule(_ context.Context, id int64) (store.Rule, bool, error) {
	for _, r := range f.rules {
		if r.ID == id {
			return r, true, nil
		}
	}
	return store.Rule{}, false, nil
}

func (f *fakeRuleStore) SaveRule(_ context.Context, r store.Rule) (int64, error) {
	if r.ID == 0 {
		f.seq++
		r.ID = f.seq
		f.rules = append(f.rules, r)
		return r.ID, nil
	}
	for i := range f.rules {
		if f.rules[i].ID == r.ID {
			r.LastSeenID = f.rules[i].LastSeenID
			f.rules[i] = r
			return r.ID, nil
		}
	}
	return 0, nil
}

func (f *fakeRuleStore) DeleteRule(_ context.Context, id int64) error {
	out := f.rules[:0]
	for _, r := range f.rules {
		if r.ID != id {
			out = append(out, r)
		}
	}
	f.rules = out
	return nil
}

func (f *fakeRuleStore) TouchRule(_ context.Context, id int64, lastSeenID int, lastRun int64, addHits int64) error {
	for i := range f.rules {
		if f.rules[i].ID != id {
			continue
		}
		if lastSeenID > f.rules[i].LastSeenID {
			f.rules[i].LastSeenID = lastSeenID
		}
		f.rules[i].LastRun = lastRun
		f.rules[i].Hits += addHits
	}
	return nil
}

func (f *fakeRuleStore) AddRuleHit(_ context.Context, hit store.RuleHit) (bool, error) {
	key := fmt.Sprintf("%d:%d", hit.RuleID, hit.MessageID)
	if _, ok := f.hits[key]; ok {
		return false, nil
	}
	f.hits[key] = hit
	return true, nil
}

func (f *fakeRuleStore) ListRuleHits(_ context.Context, ruleID int64, limit int) ([]store.RuleHit, error) {
	out := make([]store.RuleHit, 0, len(f.hits))
	for _, h := range f.hits {
		if ruleID == 0 || h.RuleID == ruleID {
			out = append(out, h)
		}
	}
	return out, nil
}

// fakeScanner 每次返回固定的一页，按 offsetID 模拟翻页。
type fakeScanner struct {
	pages [][]telegram.IndexEntry
	calls int
}

func (f *fakeScanner) ScanHistory(_ context.Context, _ int64, offsetID, _ int) ([]telegram.IndexEntry, int, bool, error) {
	f.calls++
	if len(f.pages) == 0 {
		return nil, 0, false, nil
	}
	page := f.pages[0]
	if len(f.pages) > 1 {
		f.pages = f.pages[1:]
	}
	lastID := 0
	if len(page) > 0 {
		lastID = page[len(page)-1].MessageID
	}
	return page, lastID, len(f.pages) > 1, nil
}

func TestMatchRule(t *testing.T) {
	entry := telegram.IndexEntry{MessageID: 10, Kind: "video", Size: 100 << 20, Name: "修仙合集 01.mp4", Caption: "第1-2集"}

	cases := []struct {
		name string
		rule store.Rule
		want bool
	}{
		{"空条件全命中", store.Rule{}, true},
		{"关键词命中文件名", store.Rule{Keyword: "修仙"}, true},
		{"关键词命中文案", store.Rule{Keyword: "1-2"}, true},
		{"关键词不命中", store.Rule{Keyword: "都市"}, false},
		{"多关键词任一命中", store.Rule{Keyword: "都市,合集"}, true},
		{"类型命中", store.Rule{Kinds: "video"}, true},
		{"类型不命中", store.Rule{Kinds: "photo,audio"}, false},
		{"大于下限", store.Rule{MinSize: 50 << 20}, true},
		{"小于下限", store.Rule{MinSize: 200 << 20}, false},
		{"小于上限", store.Rule{MaxSize: 200 << 20}, true},
		{"超过上限", store.Rule{MaxSize: 50 << 20}, false},
	}
	for _, c := range cases {
		if got := MatchRule(c.rule, entry); got != c.want {
			t.Errorf("%s: MatchRule=%v, 想要 %v", c.name, got, c.want)
		}
	}
}

func TestParseSizeText(t *testing.T) {
	cases := map[string]int64{
		"":       0,
		"0":      0,
		"500MB":  500 << 20,
		"1.5g":   3 << 29,
		"800kb":  800 << 10,
		"12345":  12345,
		"写错了": 0,
	}
	for in, want := range cases {
		if got := ParseSizeText(in); got != want {
			t.Errorf("ParseSizeText(%q)=%d, 想要 %d", in, got, want)
		}
	}
}

func TestRunRuleNotifyAdvancesBaseline(t *testing.T) {
	fs := newFakeRuleStore()
	id, _ := fs.SaveRule(context.Background(), store.Rule{
		Name: "只记录", Enabled: true, ChatID: 42, ChatName: "某频道", Action: store.RuleActionNotify,
	})
	scanner := &fakeScanner{pages: [][]telegram.IndexEntry{{
		{MessageID: 30, Kind: "video", Name: "修仙 01.mp4", Size: 10},
		{MessageID: 29, Kind: "photo", Name: "封面.jpg", Size: 10},
	}}}
	svc := NewRulesService(fs, scanner, download.NewManager(download.Options{}), func() string { return t.TempDir() })

	rule, _, _ := fs.GetRule(context.Background(), id)
	rule.Keyword = "修仙"
	fs.rules[0] = rule

	out, err := svc.runRule(context.Background(), id, false)
	if err != nil {
		t.Fatalf("runRule 出错: %v", err)
	}
	if out.Scanned != 2 || out.Matched != 1 || out.NewHits != 1 {
		t.Fatalf("结果不对: %+v", out)
	}
	if out.Baseline != 30 {
		t.Fatalf("水位应推进到 30，实际 %d", out.Baseline)
	}
	if out.TaskID != "" {
		t.Fatalf("只记录动作不该建下载任务: %q", out.TaskID)
	}

	// 第二次跑：没有更新消息，不应该再命中。
	scanner.pages = [][]telegram.IndexEntry{{
		{MessageID: 30, Kind: "video", Name: "修仙 01.mp4", Size: 10},
		{MessageID: 29, Kind: "photo", Name: "封面.jpg", Size: 10},
	}}
	out2, err := svc.runRule(context.Background(), id, false)
	if err != nil {
		t.Fatalf("第二次 runRule 出错: %v", err)
	}
	if out2.Matched != 0 || out2.NewHits != 0 {
		t.Fatalf("增量语义失效: %+v", out2)
	}
	got, _, _ := fs.GetRule(context.Background(), id)
	if got.Hits != 1 {
		t.Fatalf("累计命中应为 1，实际 %d", got.Hits)
	}
}

func TestRunRule试跑不回落水位(t *testing.T) {
	fs := newFakeRuleStore()
	id, _ := fs.SaveRule(context.Background(), store.Rule{
		Name: "r", Enabled: true, ChatID: 42, Action: store.RuleActionNotify, LastSeenID: 100,
	})
	scanner := &fakeScanner{pages: [][]telegram.IndexEntry{{
		{MessageID: 120, Kind: "video", Name: "a.mp4", Size: 10},
	}}}
	svc := NewRulesService(fs, scanner, download.NewManager(download.Options{}), func() string { return t.TempDir() })
	out, err := svc.runRule(context.Background(), id, true)
	if err != nil {
		t.Fatalf("runRule 出错: %v", err)
	}
	if out.Matched != 1 {
		t.Fatalf("试跑应该看最近一页，命中 1 条，实际 %+v", out)
	}
	got, _, _ := fs.GetRule(context.Background(), id)
	if got.LastSeenID != 100 {
		t.Fatalf("试跑不该改水位，实际 %d", got.LastSeenID)
	}
}
