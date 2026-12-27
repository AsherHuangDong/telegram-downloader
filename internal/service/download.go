package service

import (
	"context"
	"encoding/csv"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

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

// Pause 暂停一个任务（保留已下载部分与断点）。
func (s *DownloadService) Pause(taskID string) *ErrorPayload {
	if err := s.manager.Pause(taskID); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// ResumeTask 继续一个已暂停的任务（同一个任务卡）。
func (s *DownloadService) ResumeTask(taskID string) *ErrorPayload {
	if err := s.manager.ResumeTask(taskID); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// PauseAll 暂停全部未结束的任务，返回暂停数量。
func (s *DownloadService) PauseAll() int {
	return s.manager.PauseAll()
}

// ResumeAll 继续全部已暂停的任务，返回继续数量。
func (s *DownloadService) ResumeAll() int {
	return s.manager.ResumeAll()
}

// RetryFailed 在当前任务卡里重试失败的条目（不新建任务）。
func (s *DownloadService) RetryFailed(taskID string) *ErrorPayload {
	if err := s.manager.RetryFailed(context.Background(), taskID); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// RetryFile 在当前任务卡里只重试一个文件（不新建任务）。
func (s *DownloadService) RetryFile(taskID string, chatID int64, messageID int) *ErrorPayload {
	if err := s.manager.RetryFile(context.Background(), taskID, chatID, messageID); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// ResumeUnfinished 继续任务里所有没下完的条目（失败 / 已取消 / 已暂停）。
func (s *DownloadService) ResumeUnfinished(taskID string) *ErrorPayload {
	if err := s.manager.ResumeUnfinished(context.Background(), taskID); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// ClearFinished 清理所有已结束的任务，返回清理数量。
func (s *DownloadService) ClearFinished() int {
	return s.manager.ClearFinished()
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
func (s *HistoryService) List(offset int, limit int, status string, keyword string) ([]store.HistoryRecord, *ErrorPayload) {
	recs, err := s.history.List(context.Background(), store.HistoryQuery{
		Offset:  offset,
		Limit:   limit,
		Status:  status,
		Keyword: keyword,
	})
	if err != nil {
		return nil, ptr(Failure(err))
	}
	return recs, nil
}

// Count 返回历史记录总数（带同样的过滤条件）。
func (s *HistoryService) Count(status string, keyword string) (int64, *ErrorPayload) {
	n, err := s.history.CountQuery(context.Background(), store.HistoryQuery{
		Status:  status,
		Keyword: keyword,
	})
	if err != nil {
		return 0, ptr(Failure(err))
	}
	return n, nil
}

// VerifyFiles 核对「历史里说下完了」的记录，本地文件是否还在。
//
// 结果会写进 file_missing：秒传和片库「已下载」徽标都会跳过丢失的路径。
func (s *HistoryService) VerifyFiles() (store.VerifyResult, *ErrorPayload) {
	res, err := s.history.VerifyLocalFiles(context.Background(), 5000)
	if err != nil {
		return store.VerifyResult{}, ptr(Failure(err))
	}
	return res, nil
}

// ExportResult 是导出 CSV 的结果。
type ExportResult struct {
	// Path 导出文件的绝对路径。
	Path string `json:"path"`
	// Count 实际写入的记录条数。
	Count int `json:"count"`
}

// Export 把当前过滤条件下的历史记录导出为 CSV。
//
// 编码用 UTF-8 BOM：Excel 打开中文 CSV 不加 BOM 会乱码。
func (s *HistoryService) Export(status string, keyword string) (ExportResult, *ErrorPayload) {
	recs, err := s.history.List(context.Background(), store.HistoryQuery{
		Limit:   100000,
		NoLimit: true,
		Status:  status,
		Keyword: keyword,
	})
	if err != nil {
		return ExportResult{}, ptr(Failure(err))
	}
	if len(recs) == 0 {
		return ExportResult{}, ptr(Failuref(apperr.CodeNotFound, "当前筛选条件下没有可导出的记录"))
	}

	dir, err := os.UserHomeDir()
	if err != nil || dir == "" {
		dir = os.TempDir()
	}
	name := "telegram-download-history-" + time.Now().Format("20060102-150405") + ".csv"
	target := filepath.Join(dir, "Downloads", name)
	if err = os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		target = filepath.Join(os.TempDir(), name)
	}

	f, err := os.Create(target)
	if err != nil {
		return ExportResult{}, ptr(Failuref(apperr.CodeIO, "无法创建导出文件："+err.Error()))
	}
	defer f.Close()

	w := csv.NewWriter(f)
	if _, err = f.WriteString("\ufeff"); err == nil {
		_ = w.Write([]string{"会话", "文件名", "落盘名", "路径", "字节数", "状态", "错误", "完成时间"})
		for _, r := range recs {
			_ = w.Write([]string{
				r.ChatName,
				r.FileName,
				r.SavedAs,
				r.Path,
				strconv.FormatInt(r.Size, 10),
				statusText(r.Status),
				r.Error,
				r.CreatedAt.Local().Format("2006-01-02 15:04:05"),
			})
		}
	}
	w.Flush()
	if err = w.Error(); err != nil {
		return ExportResult{}, ptr(Failuref(apperr.CodeIO, "写入导出文件失败："+err.Error()))
	}
	return ExportResult{Path: target, Count: len(recs)}, nil
}

// statusText 把状态常量翻成中文，导出的表格给人看。
func statusText(s string) string {
	switch s {
	case store.StatusCompleted:
		return "已完成"
	case store.StatusFailed:
		return "失败"
	case store.StatusCanceled:
		return "已取消"
	default:
		return s
	}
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

// SaveFile 弹出系统「另存为」对话框，返回用户选定的完整路径。
//
// 目录与文件名都在系统对话框里确定，客户端不再自建表单。
// 用户取消时返回空字符串与 nil 错误。
func (s *DialogService) SaveFile(title string, defaultDir string, defaultName string) (string, *ErrorPayload) {
	if s.app == nil {
		return "", ptr(Failuref(apperr.CodeUnknown, "应用尚未就绪"))
	}

	d := s.app.Dialog.SaveFile()
	if title != "" {
		d.SetMessage(title)
	}
	if defaultDir != "" {
		d.SetDirectory(defaultDir)
	}
	if defaultName != "" {
		d.SetFilename(defaultName)
	}
	path, err := d.CanCreateDirectories(true).PromptForSingleSelection()
	if err != nil {
		// 用户取消不算错误。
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

// OpenURL 用系统默认浏览器打开一个 http/https 链接。
func (s *DialogService) OpenURL(raw string) *ErrorPayload {
	u := strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(u), "http://") && !strings.HasPrefix(strings.ToLower(u), "https://") {
		return ptr(Failuref(apperr.CodeInvalidArgument, "只支持 http/https 链接："+raw))
	}
	if err := launch(u); err != nil {
		return ptr(Failuref(apperr.CodeIO, "打开链接失败："+err.Error()))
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
