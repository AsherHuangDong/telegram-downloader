package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pczx/telegram-downloader/internal/store"
)

// fakeGovStore 是治理服务的假库：只关心重复组和已知路径。
type fakeGovStore struct {
	stats   store.StorageStats
	groups  []store.DupGroup
	known   map[string]struct{}
	dropped []string
	runs    []store.GovernanceRunRecord
}

func (f *fakeGovStore) StorageStats(ctx context.Context) (store.StorageStats, error) {
	return f.stats, nil
}

func (f *fakeGovStore) DupGroups(ctx context.Context, limit int) ([]store.DupGroup, error) {
	return f.groups, nil
}

func (f *fakeGovStore) KnownPaths(ctx context.Context) (map[string]struct{}, error) {
	return f.known, nil
}

func (f *fakeGovStore) DeleteByPath(ctx context.Context, docID int64, path string) (int64, error) {
	f.dropped = append(f.dropped, path)
	return 1, nil
}

func (f *fakeGovStore) AppendGovRun(ctx context.Context, rec store.GovernanceRunRecord) (int64, error) {
	f.runs = append([]store.GovernanceRunRecord{rec}, f.runs...)
	return int64(len(f.runs)), nil
}

func (f *fakeGovStore) ListGovRuns(ctx context.Context, limit int) ([]store.GovernanceRunRecord, error) {
	if limit > 0 && len(f.runs) > limit {
		return f.runs[:limit], nil
	}
	return f.runs, nil
}

func TestScanOrphansFindsOnlyUnrecordedFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	knownFile := filepath.Join(dir, "有记录.mp4")
	orphanFile := filepath.Join(dir, "sub", "孤儿.mp4")
	tempFile := filepath.Join(dir, "半截.part")
	for _, p := range []string{knownFile, orphanFile, tempFile} {
		if err := os.WriteFile(p, []byte("1234"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	known := map[string]struct{}{}
	fs := &fakeGovStore{known: map[string]struct{}{}, stats: store.StorageStats{}}
	for _, p := range []string{knownFile} {
		lower := strings.ToLower(filepath.Clean(p))
		fs.known[lower] = struct{}{}
		known[lower] = struct{}{}
	}
	svc := NewGovernanceService(fs, func() string { return dir })

	res, errp := svc.Analyze()
	if errp != nil {
		t.Fatalf("Analyze 失败: %+v", errp)
	}
	if res.Scanned != 3 {
		t.Fatalf("应该扫到 3 个文件，实际 %d", res.Scanned)
	}
	if len(res.Orphans) != 1 || res.Orphans[0].Path != orphanFile {
		t.Fatalf("孤儿文件不对: %+v", res.Orphans)
	}
	if res.OrphanBytes != 4 {
		t.Fatalf("孤儿字节不对: %d", res.OrphanBytes)
	}
}

func TestDeleteOrphansRefusesOutsideDirOrKnown(t *testing.T) {
	dir := t.TempDir()
	inside := filepath.Join(dir, "孤儿.mp4")
	recorded := filepath.Join(dir, "有记录.mp4")
	outside := filepath.Join(t.TempDir(), "外面.mp4")
	for _, p := range []string{inside, recorded, outside} {
		if err := os.WriteFile(p, []byte("1234"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fs := &fakeGovStore{
		known: map[string]struct{}{strings.ToLower(filepath.Clean(recorded)): {}},
	}
	svc := NewGovernanceService(fs, func() string { return dir })

	res, errp := svc.DeleteOrphans([]string{inside, recorded, outside})
	if errp != nil {
		t.Fatalf("DeleteOrphans 失败: %+v", errp)
	}
	if res.Removed != 1 || res.Freed != 4 {
		t.Fatalf("只该删掉目录里那个孤儿: %+v", res)
	}
	if len(res.Failed) != 2 {
		t.Fatalf("另外两个应该被拒绝: %+v", res.Failed)
	}
	if _, err := os.Stat(inside); !os.IsNotExist(err) {
		t.Fatalf("孤儿文件应该被删掉")
	}
	if _, err := os.Stat(recorded); err != nil {
		t.Fatalf("有记录的文件不该动: %v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("目录外的文件不该动: %v", err)
	}
}

func TestDeleteDuplicateCopiesKeepsSelected(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.mp4")
	drop := filepath.Join(dir, "drop.mp4")
	gone := filepath.Join(dir, "gone.mp4")
	for _, p := range []string{keep, drop} {
		if err := os.WriteFile(p, []byte("12345678"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fs := &fakeGovStore{groups: []store.DupGroup{{
		DocID: 777,
		Size:  8,
		Copies: []store.DupCopy{
			{ID: 1, Path: keep, SavedAs: "keep.mp4", Exists: true},
			{ID: 2, Path: drop, SavedAs: "drop.mp4", Exists: true},
			{ID: 3, Path: gone, SavedAs: "gone.mp4", Exists: false},
		},
		Reclaimable: 16,
	}}}
	svc := NewGovernanceService(fs, func() string { return dir })

	res, errp := svc.DeleteDuplicateCopies(777, keep)
	if errp != nil {
		t.Fatalf("DeleteDuplicateCopies 失败: %+v", errp)
	}
	if res.Removed != 1 || res.Freed != 8 {
		t.Fatalf("应该只删掉一份并释放 8 字节: %+v", res)
	}
	if res.Dropped != 2 {
		t.Fatalf("drop 和 gone 两条记录都应清掉，实际 %d", res.Dropped)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("保留的那份不该动: %v", err)
	}
	if _, err := os.Stat(drop); !os.IsNotExist(err) {
		t.Fatalf("多余的那份应该被删掉")
	}

	// 不是这一组的 docID 应该报错，而不是乱删。
	if _, errp := svc.DeleteDuplicateCopies(778, keep); errp == nil {
		t.Fatalf("不存在的重复组应该报错")
	}
}

func TestRunAutoAlertsOnlyWhenWorse(t *testing.T) {
	dir := t.TempDir()
	fs := &fakeGovStore{known: map[string]struct{}{}}
	svc := NewGovernanceService(fs, func() string { return dir })
	var alerts []GovernanceAlert
	svc.Alert = func(a GovernanceAlert) { alerts = append(alerts, a) }

	// 第一次巡检：什么都没有，不该提醒。
	if _, errp := svc.RunAuto(); errp != nil {
		t.Fatalf("第一次巡检失败: %+v", errp)
	}
	if len(alerts) != 0 {
		t.Fatalf("第一次不该提醒: %+v", alerts)
	}

	// 冒出一个孤儿文件 + 一组重复副本。
	if err := os.WriteFile(filepath.Join(dir, "新孤儿.mp4"), []byte("1234"), 0o644); err != nil {
		t.Fatal(err)
	}
	fs.groups = []store.DupGroup{{
		DocID: 9, Size: 10,
		Copies: []store.DupCopy{{Path: "a.mp4"}, {Path: "b.mp4"}},
	}}
	fs.stats = store.StorageStats{DupGroups: 1, ReclaimableBytes: 10}
	if _, errp := svc.RunAuto(); errp != nil {
		t.Fatalf("第二次巡检失败: %+v", errp)
	}
	if len(alerts) != 1 {
		t.Fatalf("应该提醒一次，实际 %d 次", len(alerts))
	}
	a := alerts[0]
	if a.NewOrphans != 1 || a.NewDupGroups != 1 {
		t.Fatalf("增量不对: %+v", a)
	}
	if a.Message == "" {
		t.Fatalf("提醒文案不该为空")
	}

	// 第三次：没有新情况，不该再提醒。
	if _, errp := svc.RunAuto(); errp != nil {
		t.Fatalf("第三次巡检失败: %+v", errp)
	}
	if len(alerts) != 1 {
		t.Fatalf("没有变化时不该提醒，实际 %d 次", len(alerts))
	}

	// Last 能拿到最近一次结果；Runs 落库条数对得上。
	last, ok := svc.Last()
	if !ok || last.Dir != dir {
		t.Fatalf("Last 结果不对: ok=%v dir=%s", ok, last.Dir)
	}
	runs, errp := svc.Runs(10)
	if errp != nil {
		t.Fatalf("Runs 失败: %+v", errp)
	}
	if len(runs) != 3 {
		t.Fatalf("应该落 3 条巡检记录，实际 %d", len(runs))
	}
	if runs[0].Manual {
		t.Fatalf("最近一条应是定时巡检")
	}
}
