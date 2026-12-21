package store

import (
	"context"
	"time"

	"github.com/go-faster/errors"
)

// PartialRecord 是一条未完成的下载（断点）记录。
//
// 之所以要落库：应用关闭后内存里的任务列表就没了，
// 只有把「哪个会话的哪条消息、写到了哪个临时文件、已经有多少字节」存下来，
// 下次启动才能继续下而不是从头再来。
type PartialRecord struct {
	// ID 自增主键。
	ID int64 `json:"id"`
	// TaskID 这条断点所属的任务 ID（重启后按任务还原任务卡，避免不同任务被合并）。
	TaskID string `json:"taskId"`
	// ChatID 所属会话 ID。
	ChatID int64 `json:"chatId"`
	// ChatName 会话名称。
	ChatName string `json:"chatName"`
	// MessageID 源消息 ID。
	MessageID int `json:"messageId"`
	// FileName 原始文件名。
	FileName string `json:"fileName"`
	// SaveName 计划落盘的文件名。
	SaveName string `json:"saveName"`
	// Dir 下载目录。
	Dir string `json:"dir"`
	// TmpPath 临时文件完整路径。
	TmpPath string `json:"tmpPath"`
	// Size 文件总字节数。
	Size int64 `json:"size"`
	// Bytes 已连续下载的字节数。
	Bytes int64 `json:"bytes"`
	// UpdatedAt 最后更新时间。
	UpdatedAt time.Time `json:"updatedAt"`
}

// SavePartial 插入或更新一条断点记录，返回记录 ID。
//
// 以 tmp_path 为唯一键做 upsert：同一个临时文件在下载过程中会被反复更新字节数，
// 不应该每次都产生一条新记录。
func (h *History) SavePartial(ctx context.Context, rec PartialRecord) (int64, error) {
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = time.Now()
	}

	res, err := h.db.ExecContext(ctx, `
INSERT INTO download_partial
    (chat_id, chat_name, message_id, file_name, save_name, dir, tmp_path, size, bytes, updated_at, task_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tmp_path) DO UPDATE SET
    chat_id    = excluded.chat_id,
    chat_name  = excluded.chat_name,
    message_id = excluded.message_id,
    file_name  = excluded.file_name,
    save_name  = excluded.save_name,
    dir        = excluded.dir,
    size       = excluded.size,
    -- 同一个临时文件的进度只增不减：旧一轮收尾迟到、或者某次回调只带了半截字节，
    -- 都不能把已经记下的进度改小（那会让下次续传从更靠前的位置重下，白花钱）。
    -- 只有文件本身换了（size 不同）才允许重算。
    bytes      = CASE
        WHEN excluded.size <> download_partial.size THEN excluded.bytes
        WHEN excluded.bytes > download_partial.bytes THEN excluded.bytes
        ELSE download_partial.bytes
    END,
    updated_at = excluded.updated_at,
    task_id    = excluded.task_id`,
		rec.ChatID, rec.ChatName, rec.MessageID, rec.FileName, rec.SaveName,
		rec.Dir, rec.TmpPath, rec.Size, rec.Bytes,
		rec.UpdatedAt.UTC().Format(time.RFC3339Nano), rec.TaskID,
	)
	if err != nil {
		return 0, errors.Wrap(err, "save partial")
	}

	var id int64
	if err = h.db.QueryRowContext(ctx,
		`SELECT id FROM download_partial WHERE tmp_path = ?`, rec.TmpPath).Scan(&id); err != nil {
		// 拿不到 ID 不算致命错误，上层可以继续用 tmp_path 定位。
		return resID(res), nil
	}
	return id, nil
}

// ListPartials 返回全部断点记录（最近更新的在前）。
func (h *History) ListPartials(ctx context.Context) ([]PartialRecord, error) {
	rows, err := h.db.QueryContext(ctx, `
SELECT id, chat_id, chat_name, message_id, file_name, save_name, dir, tmp_path, size, bytes, updated_at, task_id
FROM download_partial
ORDER BY updated_at DESC`)
	if err != nil {
		return nil, errors.Wrap(err, "query partials")
	}
	defer rows.Close()

	var res []PartialRecord
	for rows.Next() {
		var (
			rec       PartialRecord
			updatedAt string
		)
		if err = rows.Scan(&rec.ID, &rec.ChatID, &rec.ChatName, &rec.MessageID,
			&rec.FileName, &rec.SaveName, &rec.Dir, &rec.TmpPath,
			&rec.Size, &rec.Bytes, &updatedAt, &rec.TaskID); err != nil {
			return nil, errors.Wrap(err, "scan partial")
		}
		if rec.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt); err != nil {
			rec.UpdatedAt = time.Time{}
		}
		res = append(res, rec)
	}
	if err = rows.Err(); err != nil {
		return nil, errors.Wrap(err, "iterate partials")
	}
	return res, nil
}

// DeletePartial 按 ID 删除一条断点记录。
func (h *History) DeletePartial(ctx context.Context, id int64) error {
	if _, err := h.db.ExecContext(ctx, `DELETE FROM download_partial WHERE id = ?`, id); err != nil {
		return errors.Wrap(err, "delete partial")
	}
	return nil
}

// DeletePartialByTmp 按临时文件路径删除断点记录。
func (h *History) DeletePartialByTmp(ctx context.Context, tmpPath string) error {
	if _, err := h.db.ExecContext(ctx, `DELETE FROM download_partial WHERE tmp_path = ?`, tmpPath); err != nil {
		return errors.Wrap(err, "delete partial by tmp")
	}
	return nil
}

func resID(res interface{ LastInsertId() (int64, error) }) int64 {
	id, err := res.LastInsertId()
	if err != nil {
		return 0
	}
	return id
}
