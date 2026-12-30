package e2e

import (
	"context"
	"sync"

	"github.com/pczx/telegram-downloader/internal/download"
)

// MemPartials 是内存版断点记录存储。
//
// 沙箱刻意用它而不是 SQLite：要验的是「断点记录 + .tmp 能让续传从断点接上」这条
// 逻辑，存储介质不影响结论；用内存还能保证每轮从零开始，不会被上一轮的残记录干扰。
type MemPartials struct {
	mu   sync.Mutex
	seq  int64
	recs []download.PartialRecord
}

// NewMemPartials 建一个空的断点存储。
func NewMemPartials() *MemPartials { return &MemPartials{} }

// SavePartial 按临时文件路径去重后落库。
func (m *MemPartials) SavePartial(_ context.Context, rec download.PartialRecord) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.recs {
		if m.recs[i].TmpPath == rec.TmpPath {
			rec.ID = m.recs[i].ID
			m.recs[i] = rec
			return rec.ID, nil
		}
	}
	m.seq++
	rec.ID = m.seq
	m.recs = append(m.recs, rec)
	return rec.ID, nil
}

// ListPartials 返回全部断点。
func (m *MemPartials) ListPartials(_ context.Context) ([]download.PartialRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]download.PartialRecord, len(m.recs))
	copy(out, m.recs)
	return out, nil
}

// DeletePartial 按 ID 删除。
func (m *MemPartials) DeletePartial(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.recs[:0]
	for _, r := range m.recs {
		if r.ID != id {
			kept = append(kept, r)
		}
	}
	m.recs = kept
	return nil
}

// DeletePartialByTmp 按临时文件路径删除。
func (m *MemPartials) DeletePartialByTmp(_ context.Context, tmpPath string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.recs[:0]
	for _, r := range m.recs {
		if r.TmpPath != tmpPath {
			kept = append(kept, r)
		}
	}
	m.recs = kept
	return nil
}

// Bytes 返回某条断点记录的已下载字节数（0 表示没有记录）。
func (m *MemPartials) Bytes(chatID int64, messageID int) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.recs {
		if r.ChatID == chatID && r.MessageID == messageID {
			return r.Bytes
		}
	}
	return 0
}
