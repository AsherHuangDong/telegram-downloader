// Package download 实现基于 tdl core/downloader 的下载编排。
//
// 关键事实（已通过源码核实）：
//   - core/downloader.Progress 只有 OnAdd / OnDownload / OnDone 三个回调，
//     **没有速度字段**，速度与 ETA 必须自己按时间差计算；
//   - OnDownload 由 writeAt.WriteAt 在每次分块写入后触发，
//     Downloaded 是累计字节数，Total 是文件总大小；
//   - tdl 的中断恢复是**文件级**的（已完成文件跳过），中断时删除 .tmp，
//     **没有字节级断点续传**——本包如实保持这一语义，不夸大能力。
package download

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-faster/errors"
	"github.com/gotd/td/tg"

	"github.com/iyear/tdl/core/downloader"
	"github.com/iyear/tdl/core/tmedia"
)

// TempExt 是下载中的临时文件扩展名。
//
// 与 tdl 保持一致：先写 .tmp 文件，全部完成后再改名为正式文件名，
// 这样中途失败不会留下「看起来完整其实不完整」的文件。
const TempExt = ".tmp"

// Elem 是一个待下载的元素，实现 core/downloader.Elem 接口。
type Elem struct {
	// Media 是媒体元信息。
	Media *tmedia.Media
	// SaveName 是最终落盘的文件名（已含用户自定义名或原始名）。
	SaveName string
	// Handle 是已打开的目标文件（.tmp）。
	//
	// 字段名避开 File 是因为 downloader.Elem 接口要求有 File() 方法，
	// 字段与方法同名在 Go 里不合法。
	Handle *os.File
	// TaskID 是所属任务 ID。
	TaskID string
	// ChatID 是所属会话 ID。
	ChatID int64
	// ChatName 是所属会话名称。
	ChatName string
	// MessageID 是源消息 ID。
	MessageID int
	// Start 是续传起点：临时文件中已经连续下载的字节数。
	Start int64
	// PartialID 是续传来源的断点记录 ID（全新下载为 0）。
	PartialID int64
	// TmpPath 是临时文件路径，句柄关闭后仍可读取。
	//
	// 不能只依赖 Handle.Name()：收尾阶段句柄已经 Close 并置空，
	// 再取名字会直接空指针崩掉整个进程（实测踩过）。
	TmpPath string

	mu sync.Mutex
}

// File 实现 downloader.File 接口：提供下载所需的位置、大小与 DC。
func (e *Elem) File() downloader.File { return e }

// To 实现 downloader.Elem 接口：返回写入目标。
func (e *Elem) To() io.WriterAt { return e.Handle }

// AsTakeout 实现 downloader.Elem 接口：本应用不使用 takeout 会话。
func (e *Elem) AsTakeout() bool { return false }

// Location 实现 downloader.File 接口。
func (e *Elem) Location() tg.InputFileLocationClass { return e.Media.InputFileLoc }

// Size 实现 downloader.File 接口。
func (e *Elem) Size() int64 { return e.Media.Size }

// DC 实现 downloader.File 接口。
func (e *Elem) DC() int { return e.Media.DC }

// Path 返回 .tmp 文件的完整路径。
func (e *Elem) Path() string {
	if e.Handle != nil {
		return e.Handle.Name()
	}
	return e.TmpPath
}

// FinalPath 返回改名后的最终路径。
func (e *Elem) FinalPath() string {
	return filepath.Join(filepath.Dir(e.Path()), e.SaveName)
}

// Close 关闭文件句柄。
func (e *Elem) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.Handle == nil {
		return nil
	}
	err := e.Handle.Close()
	e.Handle = nil
	return err
}

// 编译期断言：Elem 必须满足 tdl 的元素接口。
var _ downloader.Elem = (*Elem)(nil)

// Iter 实现 core/downloader.Iter 接口。
//
// 与 tdl 的 iter 不同：tdl 的 iter 会自己遍历消息列表并创建文件，
// 而本应用由前端明确勾选要下载的消息，服务端只需按顺序提供已解析好的元素。
// 这样做的好处是「用户选什么就下什么」，不会因为翻页遗漏而多下或漏下。
type Iter struct {
	mu      sync.Mutex
	queue   []*Elem
	current *Elem
	err     error
}

// NewIter 创建迭代器。
func NewIter(elems []*Elem) *Iter {
	return &Iter{queue: elems}
}

// Next 实现 core/downloader.Iter 接口。
func (i *Iter) Next(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		i.mu.Lock()
		i.err = ctx.Err()
		i.mu.Unlock()
		return false
	default:
	}

	i.mu.Lock()
	defer i.mu.Unlock()

	if len(i.queue) == 0 {
		return false
	}
	i.current = i.queue[0]
	i.queue = i.queue[1:]
	return true
}

// Value 实现 core/downloader.Iter 接口。
func (i *Iter) Value() downloader.Elem {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.current == nil {
		return nil
	}
	return i.current
}

// Err 实现 core/downloader.Iter 接口。
func (i *Iter) Err() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.err
}

// 编译期断言：Iter 必须满足 tdl 的迭代器接口。
var _ downloader.Iter = (*Iter)(nil)

// ProgressState 是单个文件的进度快照。
type ProgressState struct {
	// Downloaded 已下载字节数。
	Downloaded int64 `json:"downloaded"`
	// Total 文件总字节数。
	Total int64 `json:"total"`
	// Speed 速度（字节/秒），由两次采样的时间差算出。
	Speed float64 `json:"speed"`
	// ETA 预计剩余秒数，速度为 0 时为 -1（未知）。
	ETA float64 `json:"eta"`
}

// FileProgress 是一个文件的下载进度。
type FileProgress struct {
	// TaskID 所属任务 ID。
	TaskID string `json:"taskId"`
	// ChatID 所属会话 ID。
	ChatID int64 `json:"chatId"`
	// MessageID 源消息 ID。
	MessageID int `json:"messageId"`
	// Name 文件名。
	Name string `json:"name"`
	// Path 文件路径。
	Path string `json:"path"`
	// Downloaded 已下载字节数。
	Downloaded int64 `json:"downloaded"`
	// Total 总字节数。
	Total int64 `json:"total"`
	// Speed 速度（字节/秒）。
	Speed float64 `json:"speed"`
	// ETA 剩余秒数，-1 表示未知。
	ETA float64 `json:"eta"`
	// Status 状态：pending / downloading / completed / failed / canceled。
	Status string `json:"status"`
	// Error 失败原因。
	Error string `json:"error"`
}

// 文件状态常量。
const (
	StatusPending     = "pending"
	StatusDownloading = "downloading"
	StatusCompleted   = "completed"
	StatusFailed      = "failed"
	StatusCanceled    = "canceled"
	// StatusPaused 已暂停，保留已下载部分，可继续。
	StatusPaused = "paused"
)

// Progress 实现 core/downloader.Progress 接口，并把进度回调给上层。
//
// 速度计算：记录每个文件上次采样的 (字节数, 时刻)，
// 每次 OnDownload 用差值除以时间差得到瞬时速度。
// 这样既不需要额外的定时器，也不会出现除零。
type Progress struct {
	mu sync.Mutex

	// onUpdate 是进度回调（由 manager 注入，用于推送事件与落库）。
	onUpdate func(FileProgress)

	// states 记录每个文件的状态。
	states map[string]*FileProgress
	// lastSample 记录每个文件上次采样点，用于算速度。
	lastSample map[string]sample
	// elemToKey 把 Elem 映射到状态键。
	elemToKey map[*Elem]string
}

type sample struct {
	bytes int64
	at    time.Time
}

// speedSampleWindow 是速度采样的最小间隔。
//
// 比这更近的回调只更新字节数、不重算速度，避免读数抖动。
const speedSampleWindow = 250 * time.Millisecond

// NewProgress 创建进度处理器。
func NewProgress(onUpdate func(FileProgress)) *Progress {
	return &Progress{
		onUpdate:   onUpdate,
		states:     make(map[string]*FileProgress),
		lastSample: make(map[string]sample),
		elemToKey:  make(map[*Elem]string),
	}
}

// OnAdd 实现 core/downloader.Progress 接口：文件开始下载。
func (p *Progress) OnAdd(elem downloader.Elem) {
	e, ok := elem.(*Elem)
	if !ok {
		return
	}

	key := e.TaskID + ":" + progressKey(e.ChatID, e.MessageID)

	p.mu.Lock()
	if _, exists := p.states[key]; !exists {
		p.states[key] = &FileProgress{
			TaskID:     e.TaskID,
			ChatID:     e.ChatID,
			MessageID:  e.MessageID,
			Name:       e.SaveName,
			Path:       e.FinalPath(),
			Total:      e.Media.Size,
			Downloaded: e.Start,
			Status:     StatusDownloading,
			ETA:        -1,
		}
	}
	p.elemToKey[e] = key
	p.lastSample[key] = sample{bytes: e.Start, at: time.Now()}
	state := *p.states[key]
	p.mu.Unlock()

	p.emit(state)
}

// OnDownload 实现 core/downloader.Progress 接口：分块写入后的进度。
func (p *Progress) OnDownload(elem downloader.Elem, st downloader.ProgressState) {
	e, ok := elem.(*Elem)
	if !ok {
		return
	}

	key := e.TaskID + ":" + progressKey(e.ChatID, e.MessageID)

	p.mu.Lock()
	state, exists := p.states[key]
	if !exists {
		state = &FileProgress{
			TaskID:    e.TaskID,
			ChatID:    e.ChatID,
			MessageID: e.MessageID,
			Name:      e.SaveName,
			Path:      e.FinalPath(),
			Total:     st.Total,
			Status:    StatusDownloading,
			ETA:       -1,
		}
		p.states[key] = state
	}

	downloaded := st.Downloaded
	if downloaded < state.Downloaded {
		downloaded = state.Downloaded
	}
	state.Downloaded = downloaded
	if st.Total > 0 {
		state.Total = st.Total
	}

	// 计算速度：与上次采样的差值除以时间差。
	//
	// 采样窗口 250ms + 指数平滑：分块回调可能几十毫秒一次，直接拿相邻两次
	// 差值算速度会剧烈抖动（一会儿 80MB/s 一会儿 3MB/s），界面上就是
	// 「数字乱跳、进度不跟手」。这里固定按窗口采样再做一次平滑，读数稳定。
	now := time.Now()
	if prev, ok := p.lastSample[key]; ok {
		if elapsed := now.Sub(prev.at); elapsed >= speedSampleWindow {
			delta := downloaded - prev.bytes
			if delta >= 0 {
				inst := float64(delta) / elapsed.Seconds()
				if state.Speed > 0 {
					state.Speed = state.Speed*0.6 + inst*0.4
				} else {
					state.Speed = inst
				}
			}
			p.lastSample[key] = sample{bytes: downloaded, at: now}
		}
	} else {
		p.lastSample[key] = sample{bytes: downloaded, at: now}
	}

	// 计算 ETA。
	if state.Speed > 0 && state.Total > state.Downloaded {
		state.ETA = float64(state.Total-state.Downloaded) / state.Speed
	} else if state.Total > 0 && state.Downloaded >= state.Total {
		state.ETA = 0
	} else {
		state.ETA = -1
	}

	snapshot := *state
	p.mu.Unlock()

	p.emit(snapshot)
}

// OnDone 实现 core/downloader.Progress 接口：文件下载结束（成功或失败）。
func (p *Progress) OnDone(elem downloader.Elem, err error) {
	e, ok := elem.(*Elem)
	if !ok {
		return
	}

	key := e.TaskID + ":" + progressKey(e.ChatID, e.MessageID)

	p.mu.Lock()
	state, exists := p.states[key]
	if !exists {
		state = &FileProgress{
			TaskID:    e.TaskID,
			ChatID:    e.ChatID,
			MessageID: e.MessageID,
			Name:      e.SaveName,
			Path:      e.FinalPath(),
			Status:    StatusDownloading,
		}
		p.states[key] = state
	}

	switch {
	case err == nil:
		state.Status = StatusCompleted
		state.Downloaded = state.Total
		state.Speed = 0
		state.ETA = 0
	case errors.Is(err, context.Canceled):
		state.Status = StatusCanceled
	default:
		state.Status = StatusFailed
		state.Error = err.Error()
	}

	snapshot := *state
	p.mu.Unlock()

	p.emit(snapshot)
}

// emit 把进度快照回调给上层。
func (p *Progress) emit(state FileProgress) {
	if p.onUpdate == nil {
		return
	}
	p.onUpdate(state)
}

// Snapshot 返回当前所有文件的状态副本。
func (p *Progress) Snapshot() []FileProgress {
	p.mu.Lock()
	defer p.mu.Unlock()

	res := make([]FileProgress, 0, len(p.states))
	for _, s := range p.states {
		res = append(res, *s)
	}
	return res
}

// SanitizeFileName 清理用户输入或原始文件名中的非法字符。
//
// Windows 上非法字符为 \ / : * ? " < > |，同时禁止以空格或点结尾
// （Windows 会静默去掉，容易造成「找不到文件」）。
func SanitizeFileName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}

	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '\\' || r == '/' || r == ':' || r == '*' ||
			r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			b.WriteRune('_')
		case r < 0x20 || r == 0x7f:
			// 控制字符替换为下划线，而不是静默丢弃——
			// 丢弃会让 "a\x01b" 变成 "ab"，两个不同文件撞名。
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}

	out := strings.TrimSpace(b.String())
	// 去掉结尾的点和空格（Windows 不允许）。
	out = strings.TrimRight(out, ". ")
	if out == "" {
		return ""
	}

	// Windows 保留设备名：检查的是**不含扩展名的文件名主体**，
	// 所以 "nul.txt" 也要被拦下。
	base := out
	if idx := strings.Index(base, "."); idx > 0 {
		base = base[:idx]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		out = "_" + out
	}
	return out
}

// ResolveSaveName 决定最终落盘文件名。
//
// 规则：
//   - 用户自定义名优先（经非法字符清理）；
//   - 自定义名为空时用媒体原始名；
//   - 两者都为空时回退到 "file_<messageID>"；
//   - 统一补全扩展名：原始名有扩展名时保留，自定义名没写扩展名时补上原始名的扩展名。
func ResolveSaveName(original, custom string, messageID int) string {
	original = strings.TrimSpace(original)
	custom = strings.TrimSpace(custom)

	base := original
	if custom != "" {
		base = custom
	}
	base = SanitizeFileName(base)

	if base == "" {
		base = "file_" + itoa(messageID)
	}

	// 自定义名没有扩展名时，补上原始名的扩展名（避免用户填「我的视频」得到无扩展名文件）。
	if custom != "" {
		origExt := filepath.Ext(original)
		if origExt != "" && filepath.Ext(base) == "" {
			base += origExt
		}
	}

	return base
}

// SubfolderName 生成「按会话建子目录」时使用的目录名。
//
// 优先用会话名（清理掉非法字符），会话名为空或清理后只剩占位下划线时
// 回退到 chat_<id>，保证同一会话的文件稳定落在同一个子目录里。
func SubfolderName(chatName string, chatID int64) string {
	fallback := "chat_" + strconv.FormatInt(chatID, 10)

	name := SanitizeFileName(strings.TrimSpace(chatName))
	// SanitizeFileName 会把非法字符替换成下划线，全是非法字符的会话名
	// 会变成 "___" 这种没意义的名字，这时用 chat_<id> 更好认。
	if strings.Trim(name, "_") == "" {
		return fallback
	}
	// 子目录名过长在 Windows 上会撞 260 字符路径限制，截断到 60 字符。
	if len(name) > 60 {
		name = strings.TrimSpace(name[:60])
	}
	if strings.Trim(name, "_") == "" {
		return fallback
	}
	return name
}

// UniquePath 为目标文件生成不冲突的路径。
//
// 同名文件已存在时追加 " (1)"、" (2)"，避免静默覆盖用户已有文件。
func UniquePath(dir, name string) string {
	path := filepath.Join(dir, name)
	if pathAvailable(path) {
		return path
	}

	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)

	for i := 1; i < 1000; i++ {
		candidate := filepath.Join(dir, stem+" ("+itoa(i)+")"+ext)
		if pathAvailable(candidate) {
			return candidate
		}
	}
	return filepath.Join(dir, stem+" (overflow)"+ext)
}

func pathAvailable(path string) bool {
	for _, candidate := range []string{path, path + TempExt} {
		if _, err := os.Stat(candidate); err == nil || !os.IsNotExist(err) {
			return false
		}
	}
	return true
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func progressKey(chatID int64, messageID int) string {
	return strconv.FormatInt(chatID, 10) + ":" + strconv.Itoa(messageID)
}
