package service

import (
	"context"
	"os"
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

// GovernanceService 负责库体检与重复/孤儿文件清理。
type GovernanceService struct {
	store GovernanceStore
	dirFn func() string
}

// NewGovernanceService 建治理服务；dirFn 返回当前下载目录。
func NewGovernanceService(s GovernanceStore, dirFn func() string) *GovernanceService {
	return &GovernanceService{store: s, dirFn: dirFn}
}

// Analyze 做一次体检：统计 + 重复副本 + 孤儿文件。
func (s *GovernanceService) Analyze() (Analysis, *ErrorPayload) {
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
