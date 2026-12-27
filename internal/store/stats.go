package store

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/go-faster/errors"
)

// fileExists 判断路径上是否有一个文件（目录不算）。
func fileExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// DupCopy 是同一个文件（document_id）在磁盘上的一份副本记录。
type DupCopy struct {
	// ID 历史记录主键，删这份副本时一起删掉这条记录。
	ID int64 `json:"id"`
	// Path 这份副本的绝对路径。
	Path string `json:"path"`
	// SavedAs 落盘文件名。
	SavedAs string `json:"savedAs"`
	// ChatName 来源会话名。
	ChatName string `json:"chatName"`
	// MessageID 来源消息 ID。
	MessageID int `json:"messageId"`
	// CreatedAt 下载时间。
	CreatedAt time.Time `json:"createdAt"`
	// Exists 这个路径现在还在不在。
	Exists bool `json:"exists"`
}

// DupGroup 是一组同一文件的多份副本。
type DupGroup struct {
	// DocID Telegram 文档 ID（照片是 Photo.ID）。
	DocID int64 `json:"docId"`
	// Size 单份大小（同一文件各份理论上一模一样）。
	Size int64 `json:"size"`
	// Copies 各份副本，按下载时间从旧到新。
	Copies []DupCopy `json:"copies"`
	// Reclaimable 删掉多余副本能省下的字节数。
	Reclaimable int64 `json:"reclaimable"`
}

// OrphanFile 是下载目录里存在、但没有任何下载记录的文件。
type OrphanFile struct {
	// Path 绝对路径。
	Path string `json:"path"`
	// Size 字节数。
	Size int64 `json:"size"`
	// ModTime 文件修改时间。
	ModTime time.Time `json:"modTime"`
}

// StorageStats 是库与磁盘的汇总数字。
type StorageStats struct {
	// IndexEntries / IndexBytes 本地索引里的条目数与总字节。
	IndexEntries int64 `json:"indexEntries"`
	IndexBytes   int64 `json:"indexBytes"`
	// DownloadedFiles / DownloadedBytes 仍然存在磁盘上的已完成下载份数与字节。
	DownloadedFiles int64 `json:"downloadedFiles"`
	DownloadedBytes int64 `json:"downloadedBytes"`
	// MissingFiles 记录说下完了、但文件已经不在的条数。
	MissingFiles int64 `json:"missingFiles"`
	// DupGroups 有 >1 份副本的文件个数。
	DupGroups int64 `json:"dupGroups"`
	// ReclaimableBytes 清掉多余副本能省下的字节。
	ReclaimableBytes int64 `json:"reclaimableBytes"`
}

// StorageStats 汇总库与磁盘占用。
func (h *History) StorageStats(ctx context.Context) (StorageStats, error) {
	var out StorageStats
	if err := h.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(size), 0) FROM msg_index`).
		Scan(&out.IndexEntries, &out.IndexBytes); err != nil {
		return out, errors.Wrap(err, "统计索引")
	}
	if err := h.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(size), 0) FROM download_history
		 WHERE status = 'completed' AND file_missing = 0`).
		Scan(&out.DownloadedFiles, &out.DownloadedBytes); err != nil {
		return out, errors.Wrap(err, "统计已下载")
	}
	if err := h.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM download_history
		 WHERE status = 'completed' AND file_missing = 1`).
		Scan(&out.MissingFiles); err != nil {
		return out, errors.Wrap(err, "统计丢失文件")
	}

	// 同一 doc_id 有多条路径不同、且文件还在的记录 = 一份重复。
	rows, err := h.db.QueryContext(ctx,
		`SELECT doc_id, COUNT(DISTINCT path), MIN(size) FROM download_history
		 WHERE status = 'completed' AND file_missing = 0 AND doc_id > 0 AND path <> ''
		 GROUP BY doc_id HAVING COUNT(DISTINCT path) > 1`)
	if err != nil {
		return out, errors.Wrap(err, "统计重复副本")
	}
	defer rows.Close()
	for rows.Next() {
		var docID, copies, size int64
		if err := rows.Scan(&docID, &copies, &size); err != nil {
			return out, errors.Wrap(err, "scan 重复副本")
		}
		out.DupGroups++
		out.ReclaimableBytes += size * (copies - 1)
	}
	if err := rows.Err(); err != nil {
		return out, errors.Wrap(err, "遍历重复副本")
	}
	return out, nil
}

// DupGroups 返回同一文件的多份副本明细，按能省下的空间从大到小。
func (h *History) DupGroups(ctx context.Context, limit int) ([]DupGroup, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := h.db.QueryContext(ctx,
		`SELECT doc_id FROM download_history
		 WHERE status = 'completed' AND file_missing = 0 AND doc_id > 0 AND path <> ''
		 GROUP BY doc_id HAVING COUNT(DISTINCT path) > 1
		 ORDER BY MIN(size) * (COUNT(DISTINCT path) - 1) DESC
		 LIMIT ?`, limit)
	if err != nil {
		return nil, errors.Wrap(err, "查重复副本组")
	}
	var docs []int64
	for rows.Next() {
		var docID int64
		if err := rows.Scan(&docID); err != nil {
			rows.Close()
			return nil, errors.Wrap(err, "scan 重复副本组")
		}
		docs = append(docs, docID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, errors.Wrap(err, "遍历重复副本组")
	}

	out := make([]DupGroup, 0, len(docs))
	for _, docID := range docs {
		group, err := h.dupGroup(ctx, docID)
		if err != nil {
			return nil, err
		}
		if len(group.Copies) > 1 {
			out = append(out, group)
		}
	}
	return out, nil
}

// dupGroup 取一个文件的所有副本。
func (h *History) dupGroup(ctx context.Context, docID int64) (DupGroup, error) {
	group := DupGroup{DocID: docID}
	rows, err := h.db.QueryContext(ctx,
		`SELECT id, path, saved_as, chat_name, message_id, size, created_at
		 FROM download_history
		 WHERE doc_id = ? AND status = 'completed' AND file_missing = 0 AND path <> ''
		 ORDER BY created_at ASC, id ASC`, docID)
	if err != nil {
		return group, errors.Wrap(err, "查副本明细")
	}
	defer rows.Close()
	seen := make(map[string]bool, 4)
	for rows.Next() {
		var c DupCopy
		var size int64
		var createdAt string
		if err := rows.Scan(&c.ID, &c.Path, &c.SavedAs, &c.ChatName,
			&c.MessageID, &size, &createdAt); err != nil {
			return group, errors.Wrap(err, "scan 副本明细")
		}
		// 同一条记录重复下载到同一路径的，只算一份。
		if seen[c.Path] {
			continue
		}
		seen[c.Path] = true
		c.CreatedAt = parseTimeOrZero(createdAt)
		c.Exists = fileExists(c.Path)
		group.Size = size
		group.Copies = append(group.Copies, c)
	}
	if err := rows.Err(); err != nil {
		return group, errors.Wrap(err, "遍历副本明细")
	}
	if n := len(group.Copies); n > 1 {
		group.Reclaimable = group.Size * int64(n-1)
	}
	return group, nil
}

// KnownPaths 返回所有记录过的本地路径（小写），用来判断目录里的文件有没有主人。
func (h *History) KnownPaths(ctx context.Context) (map[string]struct{}, error) {
	rows, err := h.db.QueryContext(ctx,
		`SELECT DISTINCT path FROM download_history WHERE path <> ''`)
	if err != nil {
		return nil, errors.Wrap(err, "查已知路径")
	}
	defer rows.Close()
	out := make(map[string]struct{}, 1024)
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, errors.Wrap(err, "scan 已知路径")
		}
		out[strings.ToLower(p)] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, errors.Wrap(err, "遍历已知路径")
	}
	return out, nil
}

// DeleteByPath 删掉指向某路径的那条历史记录（用于清理掉副本后同步记录）。
func (h *History) DeleteByPath(ctx context.Context, docID int64, path string) (int64, error) {
	res, err := h.db.ExecContext(ctx,
		`DELETE FROM download_history WHERE doc_id = ? AND path = ?`, docID, path)
	if err != nil {
		return 0, errors.Wrap(err, "删副本记录")
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// GovernanceRunRecord 是一条治理巡检记录（每次体检查完落一条）。
type GovernanceRunRecord struct {
	// ID 主键。
	ID int64 `json:"id"`
	// At 巡检时间戳（秒）。
	At int64 `json:"at"`
	// Manual 是否手动触发（false = 定时巡检）。
	Manual bool `json:"manual"`
	// IndexEntries / DownloadedFiles / DownloadedBytes 体检当时的库与磁盘汇总。
	IndexEntries    int64 `json:"indexEntries"`
	DownloadedFiles int64 `json:"downloadedFiles"`
	DownloadedBytes int64 `json:"downloadedBytes"`
	// MissingFiles 文件已不在的条数。
	MissingFiles int64 `json:"missingFiles"`
	// DupGroups / ReclaimableBytes 重复副本组数与可回收字节。
	DupGroups       int64 `json:"dupGroups"`
	ReclaimableBytes int64 `json:"reclaimableBytes"`
	// Orphans / OrphanBytes 孤儿文件个数与字节。
	Orphans     int64 `json:"orphans"`
	OrphanBytes int64 `json:"orphanBytes"`
	// Scanned 这次扫了多少个文件。
	Scanned int64 `json:"scanned"`
	// Dir 扫的是哪个目录。
	Dir string `json:"dir"`
}

// AppendGovRun 落一条巡检记录，返回主键。
func (h *History) AppendGovRun(ctx context.Context, rec GovernanceRunRecord) (int64, error) {
	res, err := h.db.ExecContext(ctx,
		`INSERT INTO governance_runs
		 (at, manual, index_entries, downloaded_files, downloaded_bytes, missing_files,
		  dup_groups, reclaimable_bytes, orphans, orphan_bytes, scanned, dir)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.At, boolToInt(rec.Manual), rec.IndexEntries, rec.DownloadedFiles, rec.DownloadedBytes,
		rec.MissingFiles, rec.DupGroups, rec.ReclaimableBytes, rec.Orphans, rec.OrphanBytes,
		rec.Scanned, rec.Dir)
	if err != nil {
		return 0, errors.Wrap(err, "insert governance run")
	}
	id, _ := res.LastInsertId()
	// 只留最近 50 条，巡检历史不用无限长。
	if _, err := h.db.ExecContext(ctx,
		`DELETE FROM governance_runs WHERE id NOT IN (
		     SELECT id FROM governance_runs ORDER BY id DESC LIMIT 50)`); err != nil {
		return id, errors.Wrap(err, "trim governance runs")
	}
	return id, nil
}

// ListGovRuns 按时间倒序返回最近的巡检记录。
func (h *History) ListGovRuns(ctx context.Context, limit int) ([]GovernanceRunRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := h.db.QueryContext(ctx,
		`SELECT id, at, manual, index_entries, downloaded_files, downloaded_bytes, missing_files,
		        dup_groups, reclaimable_bytes, orphans, orphan_bytes, scanned, dir
		 FROM governance_runs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, errors.Wrap(err, "query governance runs")
	}
	defer rows.Close()
	out := make([]GovernanceRunRecord, 0, limit)
	for rows.Next() {
		var rec GovernanceRunRecord
		var manual int
		if err := rows.Scan(&rec.ID, &rec.At, &manual, &rec.IndexEntries, &rec.DownloadedFiles,
			&rec.DownloadedBytes, &rec.MissingFiles, &rec.DupGroups, &rec.ReclaimableBytes,
			&rec.Orphans, &rec.OrphanBytes, &rec.Scanned, &rec.Dir); err != nil {
			return nil, errors.Wrap(err, "scan governance run")
		}
		rec.Manual = manual != 0
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, errors.Wrap(err, "iterate governance runs")
	}
	return out, nil
}

// boolToInt 把 bool 存成 SQLite 的 0/1。
func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
