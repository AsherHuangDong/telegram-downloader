package service

import (
	"context"
	"os"
	"strings"
	"sync"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/download"
	"github.com/pczx/telegram-downloader/internal/naming"
	"github.com/pczx/telegram-downloader/internal/store"
)

// 设置的合法区间，前后端共用同一套边界，避免界面能填后端不接受的值。
const (
	MinThreads      = 1
	MaxThreads      = 16
	MinFileLimit    = 1
	MaxFileLimit    = 8
	MaxSpeedLimitKB = 102400 // 100 MB/s，再高没有实际意义
	// DefaultTemplate 是 tdl 默认的文件名模板，恢复默认时用。
	DefaultTemplate = `{{ .DialogID }}_{{ .MessageID }}_{{ filenamify .FileName }}`
)

// SettingsService 管理用户设置。
type SettingsService struct {
	mu       sync.RWMutex
	current  store.Settings
	defaults store.Settings
	kv       *store.KV
	manager  *download.Manager
	localAPI LocalAPIHook
}

// LocalAPIHook 是「本机只读查询接口」的启停钩子（由 LocalApiService 实现）。
type LocalAPIHook interface {
	Apply(enabled bool) error
}

// SetLocalAPI 注入钩子。设置保存后据此立即启停接口，不用重启客户端。
func (s *SettingsService) SetLocalAPI(h LocalAPIHook) {
	s.mu.Lock()
	s.localAPI = h
	s.mu.Unlock()
}

// NewSettingsService 创建设置服务，并在构造时读取已保存的设置。
func NewSettingsService(kv *store.KV, manager *download.Manager, defaults store.Settings) *SettingsService {
	s := &SettingsService{
		kv:       kv,
		manager:  manager,
		defaults: defaults,
		current:  defaults,
	}
	if kv != nil {
		loaded, err := store.LoadSettings(context.Background(), kv, defaults)
		if err == nil {
			s.current = loaded
		}
	}
	s.apply(s.current)
	return s
}

// Get 返回当前设置。
func (s *SettingsService) Get() store.Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.current
}

// Update 校验并保存设置，随后立即作用到下载管理器。
func (s *SettingsService) Update(next store.Settings) (store.Settings, *ErrorPayload) {
	if err := validateSettings(next); err != nil {
		return store.Settings{}, ptr(Failure(err))
	}
	if err := os.MkdirAll(next.DownloadDir, 0o755); err != nil {
		return store.Settings{}, ptr(Failuref(apperr.CodeIO, "下载目录不可用："+err.Error()))
	}
	if s.kv != nil {
		if err := store.SaveSettings(context.Background(), s.kv, next); err != nil {
			return store.Settings{}, ptr(Failuref(apperr.CodeStorage, "保存设置失败"))
		}
	}

	s.mu.Lock()
	s.current = next
	s.mu.Unlock()

	s.apply(next)
	return next, nil
}

// Reapply 把当前设置重新作用一次。
//
// 启动顺序是「先构造设置服务、后注入只读接口钩子」，注入完要补一次，
// 否则上次开着只读接口的用户重启后接口不会自动起来。
func (s *SettingsService) Reapply() {
	s.apply(s.Get())
}

// Reset 恢复默认设置并持久化。
func (s *SettingsService) Reset() (store.Settings, *ErrorPayload) {
	return s.Update(s.defaults)
}

// apply 把设置作用到下载管理器。
func (s *SettingsService) apply(v store.Settings) {
	s.applyLocalAPI(v)
	if s.manager == nil {
		return
	}
	s.manager.SetConcurrency(v.Threads, v.FileLimit)
	s.manager.SetSpeedLimit(int64(v.SpeedLimitKBps) * 1024)
	s.manager.SetSubfolderByChat(v.SubfolderByChat)
	s.manager.SetAdvanced(download.AdvancedOptions{
		Template:   v.Template,
		Include:    splitExts(v.IncludeExts),
		Exclude:    splitExts(v.ExcludeExts),
		SkipSame:   v.SkipSame,
		RewriteExt: v.RewriteExt,
		Dedupe:     v.DedupeOn(),
	})
}

// applyLocalAPI 同步「开关」与「监听」的状态。
func (s *SettingsService) applyLocalAPI(v store.Settings) {
	s.mu.RLock()
	hook := s.localAPI
	s.mu.RUnlock()
	if hook == nil {
		return
	}
	// 失败只记录：设置在 Update 里已经落盘，界面状态行会显示 lastError。
	_ = hook.Apply(v.LocalAPIOn())
}

// splitExts 把「mp4, mp3」这类输入拆成扩展名列表。
func splitExts(raw string) []string {
	if raw == "" {
		return nil
	}
	return strings.Split(raw, ",")
}

func validateSettings(v store.Settings) error {
	if v.DownloadDir == "" {
		return apperr.New(apperr.CodeInvalidArgument, "下载目录不能为空")
	}
	if v.Threads < MinThreads || v.Threads > MaxThreads {
		return apperr.New(apperr.CodeInvalidArgument, "单文件分片数需在 1~16 之间")
	}
	if v.FileLimit < MinFileLimit || v.FileLimit > MaxFileLimit {
		return apperr.New(apperr.CodeInvalidArgument, "同时下载文件数需在 1~8 之间")
	}
	if v.SpeedLimitKBps < 0 || v.SpeedLimitKBps > MaxSpeedLimitKB {
		return apperr.New(apperr.CodeInvalidArgument, "限速需在 0~102400 KB/s 之间")
	}
	// 模板语法在保存时就校验，避免下载到一半才发现模板写错。
	if err := naming.Validate(v.Template); err != nil {
		return apperr.New(apperr.CodeInvalidArgument, err.Error())
	}
	if strings.TrimSpace(v.IncludeExts) != "" && strings.TrimSpace(v.ExcludeExts) != "" {
		return apperr.New(apperr.CodeInvalidArgument, "扩展名白名单与黑名单只能填一个")
	}
	return nil
}