package service

import (
	"context"
	"os"
	"sync"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/store"
)

// 孤儿扫描的上限：文件太多的话只报前 maxOrphans 个，避免一进页面卡住。
const (
	maxScanFiles = 50000
	maxOrphans   = 500
)

// GovernanceStore 是治理服务要用的库能力。
type GovernanceStore interface {
	StorageStats(ctx context.Context) (store.StorageStats, error)
	DupGroups(ctx context.Context, limit int) ([]store.DupGroup, error)
	KnownPaths(ctx context.Context) (map[string]struct{}, error)
	DeleteByPath(ctx context.Context, docID int64, path string) (int64, error)
	AppendGovRun(ctx context.Context, rec store.GovernanceRunRecord) (int64, error)
	ListGovRuns(ctx context.Context, limit int) ([]store.GovernanceRunRecord, error)
}

// Analysis 是一次「库体检」的结果。
type Analysis struct {
	// Stats 库与磁盘汇总。
	Stats store.StorageStats `json:"stats"`
	// Groups 重复副本组。
	Groups []store.DupGroup `json:"groups"`
	// Orphans 下载目录里没有记录的文件。
	Orphans []store.OrphanFile `json:"orphans"`
	// OrphanBytes 孤儿文件总字节。
	OrphanBytes int64 `json:"orphanBytes"`
	// Scanned 这次扫了多少个文件。
	Scanned int `json:"scanned"`
	// Truncated 孤儿文件是否被截断（超过上限）。
	Truncated bool `json:"truncated"`
	// Dir 扫的是哪个目录。
	Dir string `json:"dir"`
	// At 体检时间。
	At time.Time `json:"at"`
}

// CleanResult 是一次清理的结果。
type CleanResult struct {
	// Removed 删掉的文件数。
	Removed int `json:"removed"`
	// Freed 释放的字节。
	Freed int64 `json:"freed"`
	// Dropped 顺手删掉的记录条数。
	Dropped int `json:"dropped"`
	// Failed 失败项说明。
	Failed []string `json:"failed"`
}

// GovernanceEvent 是「体检跑完了」的推送事件名。
const GovernanceEvent = "governance:run"

// GovernanceAlertEvent 是「巡检发现新东西」的提醒事件名。
const GovernanceAlertEvent = "governance:alert"

// GovernanceAlert 是「这次巡检比上次多出需要处理的东西」的提醒。
type GovernanceAlert struct {
	// At 巡检时间。
	At time.Time `json:"at"`
	// NewDupGroups 新增的重复副本组数。
	NewDupGroups int64 `json:"newDupGroups"`
	// NewOrphans 新增的孤儿文件个数。
	NewOrphans int64 `json:"newOrphans"`
	// NewMissing 新增的「文件已不在」条数。
	NewMissing int64 `json:"newMissing"`
	// ReclaimableBytes / OrphanBytes 当前可回收和孤儿总字节。
	ReclaimableBytes int64 `json:"reclaimableBytes"`
	OrphanBytes      int64 `json:"orphanBytes"`
	// Message 一句话说明，前端直接显示。
	Message string `json:"message"`
}

// GovernanceService 负责库体检、重复/孤儿文件清理，以及定时巡检。
type GovernanceService struct {
	store GovernanceStore
	dirFn func() string

	mu   sync.Mutex
	last *Analysis

	// Notify 每次体检完都回调（前端可据此刷新治理页）。
	Notify func(Analysis)
	// Alert 只在「比上次多出要处理的东西」时回调。
	Alert func(GovernanceAlert)
}

// NewGovernanceService 建治理服务；dirFn 返回当前下载目录。
func NewGovernanceService(s GovernanceStore, dirFn func() string) *GovernanceService {
	return &GovernanceService{store: s, dirFn: dirFn}
}

// Analyze 做一次手动体检，并落一条巡检记录。
func (s *GovernanceService) Analyze() (Analysis, *ErrorPayload) {
	return s.run(true)
}

// RunAuto 做一次定时巡检（与手动体检同一套流程，只是标记来源）。
func (s *GovernanceService) RunAuto() (Analysis, *ErrorPayload) {
	return s.run(false)
}

// Last 返回最近一次体检的缓存结果；还没跑过时 ok=false。
func (s *GovernanceService) Last() (Analysis, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		return Analysis{}, false
	}
	return *s.last, true
}

// Runs 返回最近的巡检记录（新的在前）。
func (s *GovernanceService) Runs(limit int) ([]store.GovernanceRunRecord, *ErrorPayload) {
	list, err := s.store.ListGovRuns(context.Background(), limit)
	if err != nil {
		return nil, ptr(Failure(err))
	}
	return list, nil
}

// run 是体检的唯一入口：算结果 → 落库 → 和上次比 → 回调。
func (s *GovernanceService) run(manual bool) (Analysis, *ErrorPayload) {
	out, errp := s.analyze()
	if errp != nil {
		return out, errp
	}

	runs, err := s.store.ListGovRuns(context.Background(), 1)
	if err != nil {
		return out, ptr(Failure(err))
	}
	var prev *store.GovernanceRunRecord
	if len(runs) > 0 {
		prev = &runs[0]
	}

	rec := store.GovernanceRunRecord{
		At:               out.At.Unix(),
		Manual:           manual,
		IndexEntries:     out.Stats.IndexEntries,
		DownloadedFiles:  out.Stats.DownloadedFiles,
		DownloadedBytes:  out.Stats.DownloadedBytes,
		MissingFiles:     out.Stats.MissingFiles,
		DupGroups:        out.Stats.DupGroups,
		ReclaimableBytes: out.Stats.ReclaimableBytes,
		Orphans:          int64(len(out.Orphans)),
		OrphanBytes:      out.OrphanBytes,
		Scanned:          int64(out.Scanned),
		Dir:              out.Dir,
	}
	if _, err := s.store.AppendGovRun(context.Background(), rec); err != nil {
		return out, ptr(Failure(err))
	}

	s.mu.Lock()
	s.last = &out
	s.mu.Unlock()

	if s.Notify != nil {
		s.Notify(out)
	}

	// 只有定时巡检才提醒，而且必须是「比上次更糟」才提醒，避免天天弹同样的东西。
	if prev != nil && !manual && s.Alert != nil {
		alert := GovernanceAlert{
			At:               out.At,
			NewDupGroups:     rec.DupGroups - prev.DupGroups,
			NewOrphans:       rec.Orphans - prev.Orphans,
			NewMissing:       rec.MissingFiles - prev.MissingFiles,
			ReclaimableBytes: rec.ReclaimableBytes,
			OrphanBytes:      rec.OrphanBytes,
		}
		if alert.NewDupGroups > 0 || alert.NewOrphans > 0 || alert.NewMissing > 0 {
			alert.Message = buildAlertMessage(alert)
			s.Alert(alert)
		}
	}
	return out, nil
}

// buildAlertMessage 拼一句人话。
func buildAlertMessage(a GovernanceAlert) string {
	parts := make([]string, 0, 3)
	if a.NewDupGroups > 0 {
		parts = append(parts, "新增 "+itoa64(a.NewDupGroups)+" 组重复副本")
	}
	if a.NewOrphans > 0 {
		parts = append(parts, "新增 "+itoa64(a.NewOrphans)+" 个孤儿文件")
	}
	if a.NewMissing > 0 {
		parts = append(parts, "新增 "+itoa64(a.NewMissing)+" 条文件已不在的记录")
	}
	return strings.Join(parts, "，") + "。当前可回收 " + formatBytes(a.ReclaimableBytes) +
		"，孤儿占 " + formatBytes(a.OrphanBytes)
}

// formatBytes 把字节数转成人看的大小。
func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return itoa64(n) + " B"
	}
	div, exp := int64(unit), 0
	for x := n / unit; x >= unit && exp < 3; x /= unit {
		div *= unit
		exp++
	}
	whole := n / div
	frac := (n % div) * 10 / div
	units := []string{"KB", "MB", "GB", "TB"}
	return itoa64(whole) + "." + itoa64(frac) + " " + units[exp]
}

// analyze 只算结果，不落库、不回调（清理后重算也走这里）。
func (s *GovernanceService) analyze() (Analysis, *ErrorPayload) {
	ctx := context.Background()
	out := Analysis{At: time.Now(), Orphans: []store.OrphanFile{}, Groups: []store.DupGroup{}}

	stats, err := s.store.StorageStats(ctx)
	if err != nil {
		return out, ptr(Failure(err))
	}
	out.Stats = stats

	groups, err := s.store.DupGroups(ctx, 200)
	if err != nil {
		return out, ptr(Failure(err))
	}
	if groups != nil {
		out.Groups = groups
	}

	dir := strings.TrimSpace(s.dirFn())
	out.Dir = dir
	if dir == "" {
		return out, nil
	}
	known, err := s.store.KnownPaths(ctx)
	if err != nil {
		return out, ptr(Failure(err))
	}
	orphans, scanned, truncated := scanOrphans(dir, known)
	out.Orphans = orphans
	out.Scanned = scanned
	out.Truncated = truncated
	for _, o := range orphans {
		out.OrphanBytes += o.Size
	}
	return out, nil
}

// scanOrphans 递归扫目录，把没有记录、也不像临时件的文件挑出来。
func scanOrphans(dir string, known map[string]struct{}) ([]store.OrphanFile, int, bool) {
	out := make([]store.OrphanFile, 0, 32)
	scanned := 0
	truncated := false
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if p != dir && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		scanned++
		if scanned > maxScanFiles {
			truncated = true
			return filepath.SkipAll
		}
		lower := strings.ToLower(p)
		if isTempFile(lower) {
			return nil
		}
		if _, ok := known[lower]; ok {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil {
			return nil
		}
		if len(out) >= maxOrphans {
			truncated = true
			return filepath.SkipAll
		}
		out = append(out, store.OrphanFile{
			Path:    p,
			Size:    info.Size(),
			ModTime: info.ModTime(),
		})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Size > out[j].Size })
	return out, scanned, truncated
}

// isTempFile 判断是不是下载中间件（这些归下载器自己清，不算孤儿）。
func isTempFile(lower string) bool {
	for _, suffix := range []string{".part", ".tmp", ".tdpart", ".download", ".crdownload"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

// DeleteDuplicateCopies 清掉某个文件除 keep 之外的所有副本。
func (s *GovernanceService) DeleteDuplicateCopies(docID int64, keep string) (CleanResult, *ErrorPayload) {
	ctx := context.Background()
	out := CleanResult{Failed: []string{}}
	groups, err := s.store.DupGroups(ctx, 2000)
	if err != nil {
		return out, ptr(Failure(err))
	}
	var group *store.DupGroup
	for i := range groups {
		if groups[i].DocID == docID {
			group = &groups[i]
			break
		}
	}
	if group == nil {
		return out, ptr(Failuref(apperr.CodeNotFound, "这个文件现在没有重复副本了，刷新一下再看"))
	}

	// keep 必须在组里；没给就默认留最新的一份。
	if keep == "" {
		keep = group.Copies[len(group.Copies)-1].Path
	}
	found := false
	for _, c := range group.Copies {
		if c.Path == keep {
			found = true
			break
		}
	}
	if !found {
		return out, ptr(Failuref(apperr.CodeInvalidArgument, "要保留的那份不在这一组里，刷新一下再看"))
	}

	for _, c := range group.Copies {
		if c.Path == keep {
			continue
		}
		if c.Exists {
			if err := os.Remove(c.Path); err != nil {
				out.Failed = append(out.Failed, c.Path+": "+err.Error())
				continue
			}
			out.Removed++
			out.Freed += group.Size
		}
		// 文件删掉了、或者本来就不在了，这条记录都该收掉。
		n, err := s.store.DeleteByPath(ctx, docID, c.Path)
		if err != nil {
			out.Failed = append(out.Failed, c.Path+": "+err.Error())
			continue
		}
		out.Dropped += int(n)
	}
	return out, nil
}

// DeleteOrphans 删掉指定的孤儿文件。
//
// 只接受「在下载目录里、且确实没有任何记录」的路径：避免前端传错把有主的文件删了。
func (s *GovernanceService) DeleteOrphans(paths []string) (CleanResult, *ErrorPayload) {
	out := CleanResult{Failed: []string{}}
	if len(paths) == 0 {
		return out, nil
	}
	dir := strings.TrimSpace(s.dirFn())
	if dir == "" {
		return out, ptr(Failuref(apperr.CodeInvalidArgument, "还没有设置下载目录"))
	}
	// 目录统一换算成绝对路径再比，避免相对路径写法不同导致误判。
	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = dir
	}
	base := strings.ToLower(filepath.Clean(absDir)) + string(os.PathSeparator)
	known, err := s.store.KnownPaths(context.Background())
	if err != nil {
		return out, ptr(Failure(err))
	}
	for _, p := range paths {
		clean, absErr := filepath.Abs(p)
		if absErr != nil {
			clean = p
		}
		clean = filepath.Clean(clean)
		lower := strings.ToLower(clean)
		if !strings.HasPrefix(lower, base) {
			out.Failed = append(out.Failed, p+": 不在下载目录里，不删")
			continue
		}
		if _, ok := known[lower]; ok {
			out.Failed = append(out.Failed, p+": 还有下载记录在用，不删")
			continue
		}
		info, statErr := os.Stat(clean)
		if statErr != nil {
			out.Failed = append(out.Failed, p+": 文件已经不在了")
			continue
		}
		if info.IsDir() {
			out.Failed = append(out.Failed, p+": 是目录，不删")
			continue
		}
		if err := os.Remove(clean); err != nil {
			out.Failed = append(out.Failed, p+": "+err.Error())
			continue
		}
		out.Removed++
		out.Freed += info.Size()
	}
	return out, nil
}
