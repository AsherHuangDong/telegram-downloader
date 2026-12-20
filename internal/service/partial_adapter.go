package service

import (
	"context"
	"time"

	"github.com/pczx/telegram-downloader/internal/download"
	"github.com/pczx/telegram-downloader/internal/store"
)

// partialAdapter 把 store.History 的断点记录方法适配成 download.PartialStore。
//
// 与 historyAdapter 同理：download 包只认自己的 PartialRecord，
// 类型转换集中在服务层，避免领域层依赖 SQLite 的行结构。
type partialAdapter struct {
	history *store.History
}

// SavePartial 保存（或更新）一条断点记录。
func (p *partialAdapter) SavePartial(ctx context.Context, rec download.PartialRecord) (int64, error) {
	return p.history.SavePartial(ctx, store.PartialRecord{
		ID:        rec.ID,
		TaskID:    rec.TaskID,
		ChatID:    rec.ChatID,
		ChatName:  rec.ChatName,
		MessageID: rec.MessageID,
		FileName:  rec.FileName,
		SaveName:  rec.SaveName,
		Dir:       rec.Dir,
		TmpPath:   rec.TmpPath,
		Size:      rec.Size,
		Bytes:     rec.Bytes,
		UpdatedAt: rec.UpdatedAt,
	})
}

// ListPartials 返回全部断点记录。
func (p *partialAdapter) ListPartials(ctx context.Context) ([]download.PartialRecord, error) {
	recs, err := p.history.ListPartials(ctx)
	if err != nil {
		return nil, err
	}
	res := make([]download.PartialRecord, 0, len(recs))
	for _, rec := range recs {
		res = append(res, download.PartialRecord{
			ID:        rec.ID,
			TaskID:    rec.TaskID,
			ChatID:    rec.ChatID,
			ChatName:  rec.ChatName,
			MessageID: rec.MessageID,
			FileName:  rec.FileName,
			SaveName:  rec.SaveName,
			Dir:       rec.Dir,
			TmpPath:   rec.TmpPath,
			Size:      rec.Size,
			Bytes:     rec.Bytes,
			UpdatedAt: rec.UpdatedAt,
		})
	}
	return res, nil
}

// DeletePartial 删除一条断点记录。
func (p *partialAdapter) DeletePartial(ctx context.Context, id int64) error {
	return p.history.DeletePartial(ctx, id)
}

// DeletePartialByTmp 按临时文件路径删除断点记录。
func (p *partialAdapter) DeletePartialByTmp(ctx context.Context, tmpPath string) error {
	return p.history.DeletePartialByTmp(ctx, tmpPath)
}

// NewPartialStore 创建断点存储适配器。
func NewPartialStore(history *store.History) download.PartialStore {
	return &partialAdapter{history: history}
}

// nowUTC 便于在适配器里统一时间格式（保留给未来扩展）。
var _ = time.Now
