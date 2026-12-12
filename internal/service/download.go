package service

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/download"
	"github.com/pczx/telegram-downloader/internal/store"
)

// DownloadEvent 是下载进度事件名。
//
// 必须以常量形式出现在 RegisterEvent 调用里，否则绑定生成器无法发现它。
const DownloadEvent = "dl:progress"

// DownloadPayload 是下载进度事件的数据结构。
type DownloadPayload struct {
	// Task 任务快照。
	Task download.Task `json:"task"`
	// File 单文件进度，任务级事件时为 nil。
	File *download.FileProgress `json:"file,omitempty"`
}

func init() {
	application.RegisterEvent[DownloadPayload](DownloadEvent)
}

// DownloadService 暴露下载相关能力。
type DownloadService struct {
	manager *download.Manager
	history *store.History
}

// NewDownloadService 创建下载服务。
func NewDownloadService(manager *download.Manager, history *store.History) *DownloadService {
	return &DownloadService{manager: manager, history: history}
}

// Start 创建一个下载任务。
func (s *DownloadService) Start(dir string, items []download.ItemSpec) (string, *ErrorPayload) {
	taskID, err := s.manager.Start(context.Background(), dir, items)
	if err != nil {
		return "", ptr(Failure(err))
	}
	return taskID, nil
}

// List 返回全部下载任务。
func (s *DownloadService) List() []download.Task {
	return s.manager.List()
}

// Get 返回单个任务。
func (s *DownloadService) Get(taskID string) (download.Task, *ErrorPayload) {
	task, ok := s.manager.Get(taskID)
	if !ok {
		return download.Task{}, ptr(Failuref(apperr.CodeNotFound, "任务不存在"))
	}
	return task, nil
}

// Cancel 取消一个任务。
func (s *DownloadService) Cancel(taskID string) *ErrorPayload {
	if err := s.manager.Cancel(taskID); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// RetryFailed 把任务里失败的条目重新入队，返回新任务 ID。
func (s *DownloadService) RetryFailed(taskID string) (string, *ErrorPayload) {
	newID, err := s.manager.RetryFailed(context.Background(), taskID)
	if err != nil {
		return "", ptr(Failure(err))
	}
	return newID, nil
}

// Remove 移除一个已结束的任务。
func (s *DownloadService) Remove(taskID string) *ErrorPayload {
	if err := s.manager.Remove(taskID); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// ListPartials 返回可续传的未完成下载。
func (s *DownloadService) ListPartials() []download.PartialRecord {
	return s.manager.ListPartials()
}

// ResumePartial 从断点继续下载，返回新任务 ID。
func (s *DownloadService) ResumePartial(id int64) (string, *ErrorPayload) {
	taskID, err := s.manager.ResumePartial(context.Background(), id)
	if err != nil {
		return "", ptr(Failure(err))
	}
	return taskID, nil
}

// DiscardPartial 丢弃一个断点（删除记录与临时文件）。
func (s *DownloadService) DiscardPartial(id int64) *ErrorPayload {
	if err := s.manager.DiscardPartial(id); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// HistoryService 暴露下载历史能力。
type HistoryService struct {
	history *store.History
}

// NewHistoryService 创建历史服务。
func NewHistoryService(history *store.History) *HistoryService {
	return &HistoryService{history: history}
}

// List 分页返回下载历史。
func (s *HistoryService) List(offset int, limit int, status string) ([]store.HistoryRecord, *ErrorPayload) {
	recs, err := s.history.List(context.Background(), store.HistoryQuery{
		Offset: offset,
		Limit:  limit,
		Status: status,
	})
	if err != nil {
		return nil, ptr(Failure(err))
	}
	return recs, nil
}

// Count 返回历史记录总数。
func (s *HistoryService) Count() (int64, *ErrorPayload) {
	n, err := s.history.Count(context.Background())
	if err != nil {
		return 0, ptr(Failure(err))
	}
	return n, nil
}

// Delete 删除一条历史记录。
func (s *HistoryService) Delete(id int64) *ErrorPayload {
	if err := s.history.Delete(context.Background(), id); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// Clear 清空历史记录。
func (s *HistoryService) Clear() *ErrorPayload {
	if err := s.history.Clear(context.Background()); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// DialogService 暴露系统对话框与文件操作能力。
type DialogService struct {
	app *application.App
}

// NewDialogService 创建对话框服务。
func NewDialogService(app *application.App) *DialogService {
	return &DialogService{app: app}
}

// SetApp 注入 Wails 应用实例。
//
// 与其他服务一样，app 需在全部服务构造完成后才能注入，
// 因此提供后置 setter 而非构造参数。
func (s *DialogService) SetApp(app *application.App) {
	s.app = app
}

// ChooseDirectory 弹出目录选择对话框。
//
// 用户取消时返回空字符串与 nil 错误——取消不是错误。
func (s *DialogService) ChooseDirectory(title string, defaultDir string) (string, *ErrorPayload) {
	if s.app == nil {
		return "", ptr(Failuref(apperr.CodeUnknown, "应用尚未就绪"))
	}

	path, err := s.app.Dialog.OpenFile().
		CanChooseDirectories(true).
		CanChooseFiles(false).
		CanCreateDirectories(true).
		ResolvesAliases(true).
		SetTitle(title).
		PromptForSingleSelection()
	if err != nil {
		// 用户取消选择不算错误。
		return "", nil
	}
	return path, nil
}

// OpenDirectory 在系统文件管理器中打开目录。
func (s *DialogService) OpenDirectory(dir string) *ErrorPayload {
	if dir == "" {
		return ptr(Failuref(apperr.CodeInvalidArgument, "目录不能为空"))
	}

	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return ptr(Failuref(apperr.CodeNotFound, "目录不存在："+dir))
	}

	if err = launch(dir); err != nil {
		return ptr(Failuref(apperr.CodeIO, "打开目录失败："+err.Error()))
	}
	return nil
}

// OpenFile 用系统默认程序打开文件。
func (s *DialogService) OpenFile(path string) *ErrorPayload {
	if path == "" {
		return ptr(Failuref(apperr.CodeInvalidArgument, "文件路径不能为空"))
	}
	if _, err := os.Stat(path); err != nil {
		return ptr(Failuref(apperr.CodeNotFound, "文件不存在："+path))
	}

	if err := launch(path); err != nil {
		return ptr(Failuref(apperr.CodeIO, "打开文件失败："+err.Error()))
	}
	return nil
}

// RevealFile 在文件管理器中定位到指定文件。
func (s *DialogService) RevealFile(path string) *ErrorPayload {
	if path == "" {
		return ptr(Failuref(apperr.CodeInvalidArgument, "文件路径不能为空"))
	}
	if _, err := os.Stat(path); err != nil {
		return ptr(Failuref(apperr.CodeNotFound, "文件不存在："+path))
	}

	switch runtime.GOOS {
	case "windows":
		// explorer /select,"路径" 会定位并选中文件。
		if err := launchRaw("explorer", "/select,"+filepath.Clean(path)); err != nil {
			return ptr(Failuref(apperr.CodeIO, "定位文件失败："+err.Error()))
		}
		return nil
	case "darwin":
		if err := launchRaw("open", "-R", path); err != nil {
			return ptr(Failuref(apperr.CodeIO, "定位文件失败："+err.Error()))
		}
		return nil
	default:
		return s.OpenDirectory(filepath.Dir(path))
	}
}

// launch 用系统默认方式打开一个路径（目录或文件）。
func launch(target string) error {
	switch runtime.GOOS {
	case "windows":
		return launchRaw("explorer", target)
	case "darwin":
		return launchRaw("open", target)
	default:
		return launchRaw("xdg-open", target)
	}
}

// launchRaw 启动一个外部命令并立即返回（不等待其退出）。
func launchRaw(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	// Windows 下 explorer.exe 会立刻返回，不需要等待。
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}
