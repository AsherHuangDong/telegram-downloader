package download

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-faster/errors"
	"github.com/gotd/td/tg"
	"golang.org/x/sync/errgroup"

	"github.com/iyear/tdl/core/dcpool"
	"github.com/iyear/tdl/core/downloader"
	"github.com/iyear/tdl/core/tmedia"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// PartialRecord 是一条未完成下载（断点）记录。
type PartialRecord struct {
	// ID 记录 ID。
	ID int64 `json:"id"`
	// TaskID 这条断点属于哪个任务。
	//
	// 重启后要按任务还原任务卡：以前只按「会话 + 目录」分组，同一个频道里
	// 分别下的几个文件重启后会被合并成一张卡，用户看到「任务自己合并了」。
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
	// TmpPath 临时文件路径。
	TmpPath string `json:"tmpPath"`
	// Size 文件总字节数。
	Size int64 `json:"size"`
	// Bytes 已连续下载的字节数。
	Bytes int64 `json:"bytes"`
	// UpdatedAt 最后更新时间。
	UpdatedAt time.Time `json:"updatedAt"`
}

// PartialStore 持久化断点记录。
//
// 由 store 层实现，download 包只负责调用，不关心落库细节。
type PartialStore interface {
	SavePartial(ctx context.Context, rec PartialRecord) (int64, error)
	ListPartials(ctx context.Context) ([]PartialRecord, error)
	DeletePartial(ctx context.Context, id int64) error
	DeletePartialByTmp(ctx context.Context, tmpPath string) error
}

// ItemSpec 描述一个待下载的文件。
type ItemSpec struct {
	// ChatID 所属会话 ID。
	ChatID int64 `json:"chatId"`
	// ChatName 会话名称（用于历史记录展示）。
	ChatName string `json:"chatName"`
	// MessageID 消息 ID。
	MessageID int `json:"messageId"`
	// DocID 内容标识（Telegram 文档 ID / 照片 ID）。调用方知道就带上，
	// 省一次解析；不知道时留 0，下载前会按消息现查。
	DocID int64 `json:"docId,omitempty"`
	// OriginalName 原始文件名。
	OriginalName string `json:"originalName"`
	// CustomName 用户自定义文件名（可为空）。
	CustomName string `json:"customName"`
	// TargetPath 用户在「另存为」对话框里选定的完整路径。
	// 非空时直接写这个路径（目录不存在会创建、同名文件会被覆盖），
	// 忽略任务目录、子目录和命名模板。
	TargetPath string `json:"targetPath,omitempty"`
	// Caption 消息文本，供文件名模板的 FileCaption 变量使用。
	Caption string `json:"caption"`
}

// TaskStatus 是下载任务的状态。
type TaskStatus string

const (
	// TaskPending 排队中。
	TaskPending TaskStatus = "pending"
	// TaskRunning 下载中。
	TaskRunning TaskStatus = "running"
	// TaskCompleted 全部完成。
	TaskCompleted TaskStatus = "completed"
	// TaskFailed 失败。
	TaskFailed TaskStatus = "failed"
	// TaskCanceled 已取消。
	TaskCanceled TaskStatus = "canceled"
	// TaskPaused 已暂停：保留已下载部分与断点，可以继续。
	TaskPaused TaskStatus = "paused"
)

// Task 是一个下载任务。
type Task struct {
	// ID 任务 ID。
	ID string `json:"id"`
	// Status 任务状态。
	Status TaskStatus `json:"status"`
	// Dir 下载目录。
	Dir string `json:"dir"`
	// Items 任务包含的文件。
	Items []ItemSpec `json:"items"`
	// Files 是每个文件的当前状态，供任务页逐文件展示真实下载进度。
	Files []FileProgress `json:"files"`
	// Total 文件总数。
	Total int `json:"total"`
	// Completed 已完成数。
	Completed int `json:"completed"`
	// Failed 失败数。
	Failed int `json:"failed"`
	// TotalBytes 总字节数。
	TotalBytes int64 `json:"totalBytes"`
	// DownloadedBytes 已下载字节数。
	DownloadedBytes int64 `json:"downloadedBytes"`
	// Speed 汇总速度（字节/秒）。
	Speed float64 `json:"speed"`
	// ETA 汇总剩余秒数，-1 表示未知。
	ETA float64 `json:"eta"`
	// Error 任务级错误信息。
	Error string `json:"error"`
	// ErrorCode 任务级错误分类码（与 apperr.Code 一致，例如 network / io / storage / not_found）。
	// 前端把它单独显示成一个可复制的标签，排查时不用再从中文文案里猜分类。
	ErrorCode string `json:"errorCode"`
	// CreatedAt 创建时间。
	CreatedAt time.Time `json:"createdAt"`
	// StartedAt 开始时间。
	StartedAt time.Time `json:"startedAt"`
	// FinishedAt 完成时间。
	FinishedAt time.Time `json:"finishedAt"`
	// Resumed 是否为续传任务。
	Resumed bool `json:"resumed"`
	// ResumeBytes 续传起点字节数。
	ResumeBytes int64 `json:"resumeBytes"`

	cancel context.CancelFunc
	// resumes 按「会话 + 消息」保存断点：单个文件续传只有一条，
	// 整任务暂停后继续则可能每个未完成的文件各有一条。
	resumes map[string]*PartialRecord
	// pausing 表示这次中断是用户点了暂停（而不是取消），收尾时要落成 paused。
	pausing bool
	// runSeq 是当前这一轮的序号，每起一轮就加一。
	//
	// 一轮的收尾（finalize / settlePending / finish）只在自己还是最新一轮时才生效：
	// 之前是「要暂停」「要取消」靠 resuming 布尔量去猜，只要用户在暂停还没收完时
	// 点了重试/继续，旧一轮就会把「已取消」写回任务卡，界面上好好的任务突然变已取消。
	runSeq int
	// retryQueue 是「任务还在跑的时候用户点了重试」的那些条目。
	// 当前这一轮结束后紧接着重跑它们：同样的任务卡、同样的条目，
	// 既不打断正在下载的文件，也不会让点击看起来毫无反应。
	retryQueue []ItemSpec
	// runItems 是本轮要跑的条目。单文件重试时它只是 Items 的一个子集：
	// Items 保留整批文件，下一轮只跑这一条——否则重试过一次以后 Items 被替换成
	// 只剩一条，再去重试同卡里别的失败文件就会「任务里没有这个文件」，点了没反应。
	runItems []ItemSpec
	// runDone 在每轮 run 结束时关闭，继续时要等它，避免和旧的一轮抢同一个 .tmp。
	runDone chan struct{}
	// lastProgress 最近一次收到文件进度的时刻，用于心跳时判断速度是否已经过期。
	lastProgress time.Time
	// avgs 是任务卡里每个文件的速度基线（起算字节 + 起算时刻），按「会话:消息」索引。
	// 任务速度 = 各在跑文件速度之和，和终端 tdl 的 overall speed 一样是求和口径，
	// 所以界面上「文件速度相加 = 任务速度」永远成立。
	avgs map[string]*speedAverage
}

// Resolver 解析消息中的媒体信息。
//
// 由 telegram 层注入，使 download 包不直接依赖 Telegram 客户端。
type Resolver interface {
	// ResolveMedia 返回指定消息的媒体信息，无媒体时返回 nil。
	ResolveMedia(ctx context.Context, chatID int64, messageID int) (*tmedia.Media, error)
}

// HistoryWriter 写入下载历史。
type HistoryWriter interface {
	// Append 写入一条历史记录。docID 是内容标识（0 表示未知）。
	Append(ctx context.Context, taskID string, chatID int64, chatName string,
		messageID int, docID int64, fileName, savedAs, path string, size int64, status, errMsg string) error
}

// Manager 管理下载任务。
type Manager struct {
	mu sync.RWMutex

	tasks        map[string]*Task
	order        []string
	resolver     Resolver
	history      HistoryWriter
	partials     PartialStore
	pool         dcpool.Pool
	poolProvider func() dcpool.Pool
	threads      int
	limit        int
	seq          int64
	notify       func(Task, *FileProgress)

	// snapshotDownloaded 记录每个任务每个文件上次上报的已下载字节，
	// 用于增量累加任务总进度（Progress 回调给的是累计值，不是增量）。
	snapshotDownloaded map[string]map[string]int64
	// fileSpeed 记录每个任务每个文件的瞬时速度，用于汇总任务速度。
	fileSpeed map[string]map[string]float64
	// lastPartialSave 节流断点落库，避免每个分片都写一次 SQLite。
	lastPartialSave map[string]time.Time
	// lastEmit 节流进度事件推送：分块回调很密，全部推给前端会把 UI 拖卡。
	lastEmit map[string]time.Time
	// pendingFlush 标记某个任务是否已有一次「尾随补发」在排队。
	pendingFlush map[string]bool
	// activeTmp 记录正在下载的临时文件，用于把「进行中」从「可续传」列表里排除。
	activeTmp map[string]struct{}

	// cfgMu 保护运行期可调整的下载参数（分片数、同时文件数、限速、目录规则）。
	cfgMu     sync.RWMutex
	speed     *rateLimiter
	subfolder bool
	// 对齐 tdl 的高级选项：文件名模板、扩展名过滤、同名跳过、扩展名纠正。
	template   string
	include    []string
	exclude    []string
	skipSame   bool
	rewriteExt bool
	// dedupe 同内容只存一份（秒传）。默认开：用户要的就是「同一文件不占两份空间」。
	dedupe bool
	// chunkSource 可注入的分片来源（沙箱用）；nil 表示走 Telegram。
	chunkSource func(*Elem) ChunkSource
}

// Options 是 Manager 的构造参数。
type Options struct {
	// Resolver 媒体解析器。
	Resolver Resolver
	// History 历史写入器（可为 nil）。
	History HistoryWriter
	// Partial 断点记录存储（可为 nil，为 nil 时退化为「中断即丢弃」）。
	Partial PartialStore
	// Pool DC 连接池。
	Pool dcpool.Pool
	// PoolProvider 在 Telegram 会话连接后获取连接池。
	PoolProvider func() dcpool.Pool
	// Threads 单文件分片并发数。
	Threads int
	// Limit 同时进行的文件数上限。
	Limit int
	// Notify 进度回调（可为 nil）。第二个参数为 nil 表示这是任务级事件。
	Notify func(Task, *FileProgress)
	// ChunkSource 自定义分片来源（端到端沙箱用）。为 nil 时走 Telegram 的 upload.getFile；
	// 置为非 nil 后，「链接 → 解析 → 分片 → 落盘 → 校验」整条链路跑的还是这里的真实代码，
	// 只是把「分片从哪来」换成可注入的来源（本地 HTTP Range），不需要登录 Telegram。
	ChunkSource func(*Elem) ChunkSource
}

// NewManager 创建任务管理器。
func NewManager(opts Options) *Manager {
	if opts.Threads <= 0 {
		opts.Threads = 4
	}
	if opts.Limit <= 0 {
		opts.Limit = 3
	}
	m := &Manager{
		tasks:              make(map[string]*Task),
		resolver:           opts.Resolver,
		history:            opts.History,
		partials:           opts.Partial,
		pool:               opts.Pool,
		poolProvider:       opts.PoolProvider,
		threads:            opts.Threads,
		limit:              opts.Limit,
		notify:             opts.Notify,
		snapshotDownloaded: make(map[string]map[string]int64),
		fileSpeed:          make(map[string]map[string]float64),
		lastPartialSave:    make(map[string]time.Time),
		lastEmit:           make(map[string]time.Time),
		pendingFlush:       make(map[string]bool),
		activeTmp:          make(map[string]struct{}),
		speed:              newRateLimiter(0),
		// 秒传默认开启；设置页里可以关掉。
		dedupe:      true,
		chunkSource: opts.ChunkSource,
	}
	go m.monitorLoop()
	return m
}

// monitorLoop 每秒给「进行中」的任务补发一次快照。
//
// 分块事件有可能因为节流、WebView 繁忙或消息积压而没送到界面上，界面就会
// 停在旧数字上（用户看到的就是「进度不实时、卡在 54%」）。这个心跳不依赖
// 下载回调，只要任务还在跑就每秒把真实进度推一次，保证界面最多滞后 1 秒。
func (m *Manager) monitorLoop() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for range ticker.C {
		now := time.Now()
		// 这里要写锁：心跳除了取快照，还会按新的 now 重算一次速度。
		m.mu.Lock()
		var snaps []Task
		for _, task := range m.tasks {
			if task.Status != TaskRunning && task.Status != TaskPending {
				continue
			}
			// 用心跳时刻重算一次累计平均：网络停了，速度会像终端里那样
			// 一点点往下走，而不是停在旧读数上。
			if task.Status == TaskRunning {
				m.refreshSpeeds(task, now)
			}
			snaps = append(snaps, cloneTask(task))
		}
		m.mu.Unlock()
		for i := range snaps {
			m.notifyWithFile(snaps[i], nil)
		}
	}
}

// SetConcurrency 调整单文件分片数与同时下载的文件数（对之后发起的下载生效）。
func (m *Manager) SetConcurrency(threads, limit int) {
	if threads <= 0 {
		threads = 1
	}
	if limit <= 0 {
		limit = 1
	}
	m.cfgMu.Lock()
	m.threads = threads
	m.limit = limit
	m.cfgMu.Unlock()
}

// SetSpeedLimit 设置全局下载限速，bytesPerSec <= 0 表示不限速。
func (m *Manager) SetSpeedLimit(bytesPerSec int64) {
	m.cfgMu.Lock()
	speed := m.speed
	m.cfgMu.Unlock()
	speed.SetLimit(bytesPerSec)
}

// SetSubfolderByChat 设置是否按会话名在下载目录下建子目录。
func (m *Manager) SetSubfolderByChat(on bool) {
	m.cfgMu.Lock()
	m.subfolder = on
	m.cfgMu.Unlock()
}

// concurrency 读取当前并发配置。
func (m *Manager) concurrency() (threads, limit int) {
	m.cfgMu.RLock()
	defer m.cfgMu.RUnlock()
	return m.threads, m.limit
}

// subfolderByChat 读取「按会话建子目录」开关。
func (m *Manager) subfolderByChat() bool {
	m.cfgMu.RLock()
	defer m.cfgMu.RUnlock()
	return m.subfolder
}

// limiter 返回限速器（可能为 nil）。
func (m *Manager) limiter() *rateLimiter {
	m.cfgMu.RLock()
	defer m.cfgMu.RUnlock()
	return m.speed
}

// SetPool 更新连接池（登录后池才可用）。
func (m *Manager) SetPool(pool dcpool.Pool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pool = pool
}

// SetNotifier 设置进度回调。
//
// 之所以是「后置注入」而不是构造参数：回调需要 Wails 的 app.Event，
// 而 app 要等服务全部构造完才能拿到。
func (m *Manager) SetNotifier(fn func(Task, *FileProgress)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.notify = fn
}

// Start 创建一个下载任务并开始下载。
//
// dir 是下载目录，items 是用户勾选的文件列表。
// 返回任务 ID。
func (m *Manager) Start(ctx context.Context, dir string, items []ItemSpec) (string, error) {
	if len(items) == 0 {
		return "", apperr.New(apperr.CodeInvalidArgument, "请至少选择一个文件")
	}
	if dir == "" {
		return "", apperr.New(apperr.CodeInvalidArgument, "下载目录不能为空")
	}

	// 扩展名白/黑名单先过滤：被排除的文件不进任务，也不产生历史噪音。
	if filtered := m.FilterItems(items); len(filtered) != len(items) {
		if len(filtered) == 0 {
			return "", apperr.New(apperr.CodeInvalidArgument,
				"所有文件都被扩展名过滤规则排除，请检查包含/排除设置")
		}
		items = filtered
	}

	seen := make(map[[2]int64]struct{}, len(items))
	for _, item := range items {
		if item.MessageID <= 0 {
			return "", apperr.New(apperr.CodeInvalidArgument, "消息 ID 无效")
		}
		key := [2]int64{item.ChatID, int64(item.MessageID)}
		if _, ok := seen[key]; ok {
			return "", apperr.New(apperr.CodeInvalidArgument, "任务中包含重复的消息")
		}
		seen[key] = struct{}{}
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", apperr.Wrap(apperr.CodeIO, "创建下载目录失败："+dir, err)
	}

	return m.enqueue(dir, items, nil), nil
}

// enqueue 创建任务并异步执行。resume 非空表示这是一次续传。
func (m *Manager) enqueue(dir string, items []ItemSpec, resume *PartialRecord) string {
	m.mu.Lock()
	m.seq++
	taskID := "task-" + strconv.FormatInt(m.seq, 10) + "-" + strconv.FormatInt(time.Now().UnixNano()%100000, 10)
	items = append([]ItemSpec(nil), items...)
	runCtx, cancel := context.WithCancel(context.Background())

	task := &Task{
		ID:        taskID,
		Status:    TaskPending,
		Dir:       dir,
		Items:     items,
		Files:     make([]FileProgress, len(items)),
		Total:     len(items),
		CreatedAt: time.Now(),
		cancel:    cancel,
		resumes:   make(map[string]*PartialRecord),
	}
	if resume != nil {
		task.Resumed = true
		task.ResumeBytes = resume.Bytes
		task.resumes[progressKey(resume.ChatID, resume.MessageID)] = resume
	}
	for i, item := range items {
		task.Files[i] = FileProgress{
			TaskID:    taskID,
			ChatID:    item.ChatID,
			MessageID: item.MessageID,
			Name:      item.OriginalName,
			Status:    StatusPending,
			ETA:       -1,
		}
		if resume != nil {
			task.Files[i].Downloaded = resume.Bytes
			task.Files[i].Total = resume.Size
		}
	}
	m.tasks[taskID] = task
	m.order = append(m.order, taskID)
	m.snapshotDownloaded[taskID] = make(map[string]int64)
	m.fileSpeed[taskID] = make(map[string]float64)
	if resume != nil {
		key := progressKey(resume.ChatID, resume.MessageID)
		m.snapshotDownloaded[taskID][key] = resume.Bytes
		task.DownloadedBytes = resume.Bytes
	}
	m.mu.Unlock()

	// 下载在后台进行，不阻塞调用方。
	m.startRun(taskID, runCtx)

	return taskID
}

// startRun 重启一轮下载，并在结束时关闭 runDone 供「继续」等待。
//
// 每轮开头领一个序号：这一轮的收尾只有在自己仍是最新一轮时才允许改任务状态，
// 否则上一轮迟到的「已取消 / 已暂停」会把刚起来的新一轮覆盖掉。
func (m *Manager) startRun(taskID string, runCtx context.Context) {
	done := make(chan struct{})
	m.mu.Lock()
	seq := 0
	if task := m.tasks[taskID]; task != nil {
		task.runDone = done
		task.runSeq++
		seq = task.runSeq
	}
	m.mu.Unlock()

	go func() {
		defer close(done)
		m.run(taskID, runCtx, seq)
	}()
}

// run 执行一轮下载，结束后把排队中的「重试此文件」接着跑掉。
func (m *Manager) run(taskID string, runCtx context.Context, seq int) {
	m.runOnce(taskID, runCtx, seq)
	m.drainRetryQueue(taskID, seq)
}

// runOnce 执行下载任务的完整流程。
func (m *Manager) runOnce(taskID string, runCtx context.Context, seq int) {
	m.mu.Lock()
	task := m.tasks[taskID]
	if task == nil {
		m.mu.Unlock()
		return
	}
	if seq != 0 && task.runSeq != seq {
		// 更晚的一轮已经接管了这个任务，这一轮不该再动状态。
		m.mu.Unlock()
		return
	}

	cancel := task.cancel
	if runCtx.Err() != nil {
		m.mu.Unlock()
		taskStatus, fileStatus, msg := m.abortResult(taskID)
		m.settlePending(taskID, seq, fileStatus, msg)
		m.finish(taskID, seq, taskStatus, msg)
		if cancel != nil {
			cancel()
		}
		return
	}
	task.Status = TaskRunning
	task.StartedAt = time.Now()
	// 每轮开始清一次速度基线：上一轮的用时不该算进这一轮的平均速度。
	task.avgs = make(map[string]*speedAverage)
	m.mu.Unlock()

	if cancel != nil {
		defer cancel()
	}

	pool := m.downloadPool()
	if pool == nil && m.chunkSource == nil {
		m.failPending(taskID, seq, "Telegram 下载连接未就绪，请重新登录后重试")
		m.finish(taskID, seq, TaskFailed, "Telegram 下载连接未就绪")
		return
	}

	// 阶段一：解析每个消息的媒体信息。
	elems, err := m.prepare(runCtx, task, seq)
	if err != nil {
		status := StatusFailed
		errMsg := apperr.MessageOf(err)
		if runCtx.Err() != nil {
			status, errMsg = StatusCanceled, ""
			if m.isPausing(taskID) {
				status = StatusPaused
			}
		}
		m.finalize(taskID, seq, elems, nil, status, errMsg)
		if runCtx.Err() != nil {
			taskStatus, fileStatus, msg := m.abortResult(taskID)
			m.settlePending(taskID, seq, fileStatus, msg)
			m.finish(taskID, seq, taskStatus, msg)
		} else {
			m.setCode(taskID, apperr.CodeOf(err))
			m.finish(taskID, seq, TaskFailed, apperr.MessageOf(err))
		}
		return
	}
	if len(elems) == 0 {
		// 常见原因（没有写权限、磁盘满）都在逐文件失败里，
		// 任务级提示要带上它，否则用户只看到「没有可下载的文件」不知道错在哪。
		msg := "没有可下载的文件"
		m.mu.RLock()
		failed, completed, first, firstCode := 0, 0, "", apperr.CodeUnknown
		if t := m.tasks[taskID]; t != nil {
			for _, f := range t.Files {
				if f.Status == StatusCompleted {
					completed++
				}
				if f.Status != StatusFailed {
					continue
				}
				failed++
				if first == "" {
					first = f.Error
					firstCode = f.Code
				}
			}
		}
		m.mu.RUnlock()
		// 全部被 --skip-same 跳过：文件本来就在磁盘上，任务算完成。
		if failed == 0 && completed > 0 {
			m.finish(taskID, seq, TaskCompleted, "")
			return
		}
		if failed > 0 && first != "" {
			msg = fmt.Sprintf("%d 个文件全部失败：%s", failed, first)
			// 任务级错误码沿用第一个失败文件的分类，界面才能显示「文案 + 码」。
			m.setCode(taskID, firstCode)
		}
		m.finish(taskID, seq, TaskFailed, msg)
		return
	}

	// 阶段一之后就能算出真实体积，先做磁盘预检，避免下到一半把盘写满。
	if err := m.checkDiskSpace(task, elems); err != nil {
		msg := apperr.MessageOf(err)
		m.setCode(taskID, apperr.CodeOf(err))
		m.finalize(taskID, seq, elems, nil, StatusFailed, msg)
		m.finish(taskID, seq, TaskFailed, msg)
		return
	}

	// 阶段二：执行下载。
	progress := NewProgress(func(fp FileProgress) {
		m.emitFile(taskID, seq, fp)
	})

	err = m.exec(runCtx, pool, taskID, elems, progress)
	if err != nil {
		status := StatusFailed
		errMsg := apperr.MessageOf(err)
		if runCtx.Err() != nil {
			status, errMsg = StatusCanceled, ""
			if m.isPausing(taskID) {
				status = StatusPaused
			}
		}
		m.finalize(taskID, seq, elems, progress.Snapshot(), status, errMsg)
		if runCtx.Err() != nil {
			taskStatus, fileStatus, msg := m.abortResult(taskID)
			m.settlePending(taskID, seq, fileStatus, msg)
			m.finish(taskID, seq, taskStatus, msg)
			return
		}
		m.setCode(taskID, apperr.CodeOf(err))
		m.finish(taskID, seq, TaskFailed, "下载失败："+apperr.MessageOf(err))
		return
	}

	// 阶段三：收尾——关闭文件、改名、落历史。
	m.finalize(taskID, seq, elems, progress.Snapshot(), StatusFailed, "")
	m.mu.RLock()
	failed := m.tasks[taskID].Failed
	m.mu.RUnlock()
	if failed > 0 {
		m.finish(taskID, seq, TaskFailed, fmt.Sprintf("%d 个文件未能下载", failed))
		return
	}
	m.finish(taskID, seq, TaskCompleted, "")
}

func (m *Manager) downloadPool() dcpool.Pool {
	m.mu.RLock()
	pool := m.pool
	provider := m.poolProvider
	m.mu.RUnlock()
	if pool == nil && provider != nil {
		pool = provider()
	}
	return pool
}

func (m *Manager) failPending(taskID string, seq int, message string) {
	m.settlePending(taskID, seq, StatusFailed, message)
}

// superseded 判断某一轮是否已经被更晚的一轮接管（seq 为 0 表示不校验）。
func (m *Manager) superseded(taskID string, seq int) bool {
	if seq == 0 {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	task := m.tasks[taskID]
	return task == nil || task.runSeq != seq
}

// settlePending 把还挂着「排队中」的行落成终态。
//
// 只对最新一轮生效：上一轮迟到的收尾不该把新一轮刚排上的文件改成「已取消」。
func (m *Manager) settlePending(taskID string, seq int, status, message string) {
	if m.superseded(taskID, seq) {
		return
	}
	m.mu.RLock()
	task := m.tasks[taskID]
	if task == nil {
		m.mu.RUnlock()
		return
	}
	files := append([]FileProgress(nil), task.Files...)
	items := append([]ItemSpec(nil), task.Items...)
	m.mu.RUnlock()

	// 按会话 + 消息 ID 对应，并行准备时任务里的集合顺序未必与 Items 一致。
	byKey := make(map[string]ItemSpec, len(items))
	for _, it := range items {
		byKey[progressKey(it.ChatID, it.MessageID)] = it
	}
	for i := range files {
		if files[i].Status != StatusPending {
			continue
		}
		files[i].Status = status
		files[i].Error = message
		m.onFileProgress(taskID, files[i])
		item, ok := byKey[progressKey(files[i].ChatID, files[i].MessageID)]
		if !ok {
			continue
		}
		m.appendHistory(taskID, item.ChatID, item.ChatName, item.MessageID, item.DocID,
			item.OriginalName, item.OriginalName, "", 0, status, message)
	}
}

// mergeItems 把 extra 里还没出现过的条目追加到 base 后面（按会话 + 消息去重）。
func mergeItems(base, extra []ItemSpec) []ItemSpec {
	out := append([]ItemSpec(nil), base...)
	seen := make(map[string]bool, len(out))
	for _, it := range out {
		seen[progressKey(it.ChatID, it.MessageID)] = true
	}
	for _, it := range extra {
		key := progressKey(it.ChatID, it.MessageID)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, it)
	}
	return out
}

// isPausing 判断这次中断是「暂停」还是「取消」。
func (m *Manager) isPausing(taskID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if t := m.tasks[taskID]; t != nil {
		return t.pausing
	}
	return false
}

// abortResult 返回中断时的任务状态 / 文件状态 / 文案。
//
// 暂停不是错误，文案留空，界面靠任务状态展示「已暂停」。
func (m *Manager) abortResult(taskID string) (TaskStatus, string, string) {
	if m.isPausing(taskID) {
		return TaskPaused, StatusPaused, ""
	}
	return TaskCanceled, StatusCanceled, "下载已取消"
}

// prepare 并发解析媒体信息并创建 .tmp 文件。
//
// 批量任务动辄几百个文件，逐个 ResolveMedia 会慢到界面像卡死，
// 这里用 4 个 worker 并发解析；单个失败只影响自己。
func (m *Manager) prepare(ctx context.Context, task *Task, seq int) ([]*Elem, error) {
	// 单文件重试只跑 runItems，整批首跑用 Items。
	items := task.runItems
	if len(items) == 0 {
		items = task.Items
	}
	results := make([]*Elem, len(items))

	const workers = 4
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup

	for i, item := range items {
		select {
		case <-ctx.Done():
			wg.Wait()
			return assembleElems(results), ctx.Err()
		default:
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(idx int, it ItemSpec) {
			defer wg.Done()
			defer func() { <-sem }()
			results[idx] = m.prepareOne(ctx, task, it, seq)
		}(i, item)
	}
	wg.Wait()

	return assembleElems(results), nil
}

// assembleElems 按原顺序收集成功创建的元素。
func assembleElems(results []*Elem) []*Elem {
	elems := make([]*Elem, 0, len(results))
	for _, e := range results {
		if e != nil {
			elems = append(elems, e)
		}
	}
	return elems
}

// partialFor 返回某条消息对应的断点（没有则返回 nil）。
func (m *Manager) partialFor(task *Task, chatID int64, messageID int) *PartialRecord {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if task == nil || len(task.resumes) == 0 {
		return nil
	}
	return task.resumes[progressKey(chatID, messageID)]
}

// prepareOne 解析单条消息并创建临时文件，失败时返回 nil（已记进度与历史）。
func (m *Manager) prepareOne(ctx context.Context, task *Task, item ItemSpec, seq int) *Elem {
	{
		select {
		case <-ctx.Done():
			return nil
		default:
		}

		// 内容标识只在开启秒传时才解析：没开就别多走一次 RPC。
		docID := int64(0)
		if m.dedupeOn() {
			docID = m.docIDFor(ctx, item)
		}

		media, err := m.resolver.ResolveMedia(ctx, item.ChatID, item.MessageID)
		if err != nil {
			// 单个消息解析失败不应中断整个任务。
			m.emitFile(task.ID, seq, FileProgress{
				TaskID:    task.ID,
				ChatID:    item.ChatID,
				MessageID: item.MessageID,
				Name:      item.OriginalName,
				Status:    StatusFailed,
				Error:     apperr.MessageOf(err),
				Code:      apperr.CodeOf(err),
			})
			m.appendHistory(task.ID, item.ChatID, item.ChatName, item.MessageID, docID,
				item.OriginalName, item.OriginalName, "", 0, StatusFailed, apperr.MessageOf(err))
			return nil
		}
		if media == nil {
			m.emitFile(task.ID, seq, FileProgress{
				TaskID:    task.ID,
				ChatID:    item.ChatID,
				MessageID: item.MessageID,
				Name:      item.OriginalName,
				Status:    StatusFailed,
				Error:     "该消息没有可下载的媒体",
				Code:      apperr.CodeNotFound,
			})
			m.appendHistory(task.ID, item.ChatID, item.ChatName, item.MessageID, docID,
				item.OriginalName, item.OriginalName, "", 0, StatusFailed, "该消息没有可下载的媒体")
			return nil
		}

		saveName := m.saveNameFor(item, media)
		explicit := strings.TrimSpace(item.TargetPath) != ""
		if explicit {
			// 用户已经用「另存为」定好目录和文件名，直接照这个路径写。
			saveName = filepath.Base(item.TargetPath)
		}

		// 续传：复用已存在的临时文件，从已连续下载的位置继续。
		if rec := m.partialFor(task, item.ChatID, item.MessageID); rec != nil {
			elem, err := m.prepareResume(task, item, media, rec)
			if err != nil {
				m.emitFile(task.ID, seq, FileProgress{
					TaskID:    task.ID,
					ChatID:    item.ChatID,
					MessageID: item.MessageID,
					Name:      rec.SaveName,
					Status:    StatusFailed,
					Error:     apperr.MessageOf(err),
				})
				m.appendHistory(task.ID, item.ChatID, item.ChatName, item.MessageID, docID,
					media.Name, rec.SaveName, filepath.Join(rec.Dir, rec.SaveName),
					media.Size, StatusFailed, apperr.MessageOf(err))
				return nil
			}
			m.markActive(elem.Path(), true)
			m.mu.Lock()
			task.TotalBytes += media.Size
			m.mu.Unlock()
			return elem
		}

		targetDir := task.Dir
		if explicit {
			targetDir = filepath.Dir(item.TargetPath)
		} else if m.subfolderByChat() {
			targetDir = filepath.Join(task.Dir, SubfolderName(item.ChatName, item.ChatID))
		}

		// 秒传（内容寻址去重）：同一个 document_id + 同大小已经在本地成功下过，
		// 就把那份文件放到目标位置，不再走一遍网络。跨会话、跨转发链都算同一份。
		if docID := m.docIDFor(ctx, item); docID > 0 && m.dedupeOn() {
			if src, ok := m.existingLocalFile(ctx, docID, media.Size); ok {
				final, note, derr := m.materialize(src, targetDir, saveName, item.TargetPath)
				if derr == nil {
					m.mu.Lock()
					task.TotalBytes += media.Size
					m.mu.Unlock()
					m.emitFile(task.ID, seq, FileProgress{
						TaskID:     task.ID,
						ChatID:     item.ChatID,
						MessageID:  item.MessageID,
						Name:       filepath.Base(final),
						Path:       final,
						Total:      media.Size,
						Downloaded: media.Size,
						Status:     StatusCompleted,
						Note:       note,
					})
					m.appendHistory(task.ID, item.ChatID, item.ChatName, item.MessageID, docID,
						media.Name, filepath.Base(final), final, media.Size, StatusCompleted, note)
					return nil
				}
				// 链接 / 复制失败只说明这次秒传没成，退回正常下载，别把文件卡死。
			}
		}

		if err := os.MkdirAll(targetDir, 0o755); err != nil {
			reason := "无法创建目标目录：" + apperr.MessageOf(err)
			m.emitFile(task.ID, seq, FileProgress{
				TaskID:    task.ID,
				ChatID:    item.ChatID,
				MessageID: item.MessageID,
				Name:      saveName,
				Status:    StatusFailed,
				Error:     reason,
			})
			m.appendHistory(task.ID, item.ChatID, item.ChatName, item.MessageID, docID,
				media.Name, saveName, filepath.Join(targetDir, saveName), media.Size, StatusFailed, reason)
			return nil
		}

		var finalPath string
		var f *os.File
		// --skip-same：同名（去扩展）+ 同大小的文件已经在目标目录时直接跳过。
		// 用户明确用「另存为」指定了路径时不跳过，按他的选择覆盖。
		if m.skipSameOn() && !explicit {
			if existing, found := FindSameFile(targetDir, saveName, media.Size); found {
				m.mu.Lock()
				task.TotalBytes += media.Size
				m.mu.Unlock()
				skipped := FileProgress{
					TaskID:     task.ID,
					ChatID:     item.ChatID,
					MessageID:  item.MessageID,
					Name:       filepath.Base(existing),
					Path:       existing,
					Total:      media.Size,
					Downloaded: media.Size,
					Status:     StatusCompleted,
					Note:       "目标目录已有同名同大小的文件，已跳过",
				}
				m.emitFile(task.ID, seq, skipped)
				m.appendHistory(task.ID, item.ChatID, item.ChatName, item.MessageID, docID,
					media.Name, filepath.Base(existing), existing, media.Size, StatusCompleted,
					"同名同大小，已跳过")
				return nil
			}
		}

		if explicit {
			// 目标路径是用户选的，重名视为同意覆盖：临时文件直接覆盖写，完成后 rename 覆盖目标。
			finalPath = item.TargetPath
			f, err = os.OpenFile(finalPath+TempExt, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		} else {
			// 目标名上的 .tmp 如果是「0 字节 + 没人认领」的残留，先清掉。
			// 否则 UniquePath 会认为这个名字被占用，把文件被迫改成「xxx (1).mp4」。
			m.clearStaleTmp(filepath.Join(targetDir, saveName) + TempExt)
			for attempt := 0; attempt < 1000; attempt++ {
				finalPath = UniquePath(targetDir, saveName)
				tmpPath := finalPath + TempExt
				f, err = os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
				if err == nil {
					if _, statErr := os.Stat(finalPath); os.IsNotExist(statErr) {
						break
					}
					_ = f.Close()
					_ = os.Remove(tmpPath)
					if _, statErr := os.Stat(finalPath); statErr == nil {
						err = os.ErrExist
					} else {
						err = statErr
					}
				}
				if !os.IsExist(err) {
					break
				}
			}
		}
		if err != nil {
			reason := "无法创建临时文件：" + apperr.MessageOf(err)
			m.emitFile(task.ID, seq, FileProgress{
				TaskID:    task.ID,
				ChatID:    item.ChatID,
				MessageID: item.MessageID,
				Name:      saveName,
				Status:    StatusFailed,
				Error:     reason,
			})
			m.appendHistory(task.ID, item.ChatID, item.ChatName, item.MessageID, docID,
				media.Name, saveName, finalPath, media.Size, StatusFailed, reason)
			return nil
		}
		// UniquePath may append a suffix when a same-named file is already being downloaded.
		saveName = filepath.Base(finalPath)

		elem := &Elem{
			Media:     media,
			SaveName:  saveName,
			Handle:    f,
			TmpPath:   filepath.Join(filepath.Dir(finalPath), saveName+TempExt),
			TaskID:    task.ID,
			DocID:     docID,
			ChatID:    item.ChatID,
			ChatName:  item.ChatName,
			MessageID: item.MessageID,
		}
		m.markActive(elem.TmpPath, true)
		// 一开工就把断点记下来，哪怕还是 0 字节：
		// 只靠「下载出进度才落库」的话，刚点下载就关掉客户端（或下载卡在 0 字节）
		// 会留下一个没人认领的 .tmp —— 任务卡和断点全没了，用户看到的就是「任务丢了」。
		m.savePartialNow(elem, 0)

		m.mu.Lock()
		task.TotalBytes += media.Size
		m.mu.Unlock()

		return elem
	}
}

// prepareResume 打开已有临时文件，从断点继续。
func (m *Manager) prepareResume(task *Task, item ItemSpec, media *tmedia.Media,
	rec *PartialRecord) (*Elem, error) {
	if media.Size != rec.Size {
		return nil, apperr.New(apperr.CodeInvalidArgument,
			"源文件大小已变化（"+DescribeSize(rec.Size)+" → "+DescribeSize(media.Size)+"），无法续传")
	}

	info, err := os.Stat(rec.TmpPath)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeNotFound, "断点文件已不存在，请重新下载", err)
	}

	start := rec.Bytes
	if start > info.Size() {
		start = info.Size()
	}
	// 只有整片数据可信；不足一片的尾巴丢弃重下，避免用半截分片拼文件。
	start = (start / ChunkSize) * ChunkSize
	if start < 0 || start > media.Size {
		start = 0
	}

	f, err := os.OpenFile(rec.TmpPath, os.O_RDWR, 0o644)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeIO, "打开断点文件失败", err)
	}
	if err = f.Truncate(start); err != nil {
		_ = f.Close()
		return nil, apperr.Wrap(apperr.CodeIO, "截断断点文件失败", err)
	}

	saveName := rec.SaveName
	if saveName == "" {
		saveName = ResolveSaveName(media.Name, item.CustomName, item.MessageID)
	}

	task.Resumed = true
	task.ResumeBytes = start

	return &Elem{
		Media:     media,
		SaveName:  saveName,
		Handle:    f,
		TmpPath:   rec.TmpPath,
		TaskID:    task.ID,
		DocID:     item.DocID,
		ChatID:    item.ChatID,
		ChatName:  item.ChatName,
		MessageID: item.MessageID,
		Start:     start,
		PartialID: rec.ID,
	}, nil
}

// exec 并发执行所有文件，limit 控制同时在下的文件数。
//
// 单个文件失败不会中断其他文件；只有用户取消（context.Canceled）才会整体停止。
func (m *Manager) exec(ctx context.Context, pool dcpool.Pool, taskID string,
	elems []*Elem, progress *Progress) error {
	g, gctx := errgroup.WithContext(ctx)
	_, fileLimit := m.concurrency()
	sem := make(chan struct{}, fileLimit)

	for _, e := range elems {
		e := e
		g.Go(func() error {
			select {
			case sem <- struct{}{}:
			case <-gctx.Done():
				return gctx.Err()
			}
			defer func() { <-sem }()

			progress.OnAdd(e)
			err := m.fetchOne(gctx, pool, taskID, e, progress)
			progress.OnDone(e, err)

			if err != nil && !errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		})
	}

	return g.Wait()
}

// fetchOne 下载单个文件，负责引用失效后的重新解析与有限重试。
// sourceFor 选分片来源：注入了自定义来源就用它（端到端沙箱），否则走 Telegram。
func (m *Manager) sourceFor(pool dcpool.Pool, e *Elem) ChunkSource {
	if m.chunkSource != nil {
		return m.chunkSource(e)
	}
	return newChunkSource(pool, e.Media.DC, e.Media.InputFileLoc)
}

func (m *Manager) fetchOne(ctx context.Context, pool dcpool.Pool, taskID string,
	e *Elem, progress *Progress) error {
	start := e.Start
	var lastErr error

	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		// 每次尝试前把文件长度对齐到起点，清掉上次失败留下的半截分片。
		if fi, statErr := e.Handle.Stat(); statErr == nil && fi.Size() != start {
			if terr := e.Handle.Truncate(start); terr != nil {
				return apperr.Wrap(apperr.CodeIO, "调整临时文件失败", terr)
			}
		}

		var src chunkReader = m.sourceFor(pool, e)
		if limiter := m.limiter(); limiter != nil {
			// 全局限速：每个分片写盘前按额度等待，多个 worker 共享同一上限。
			src = &throttledSource{src: src, limiter: limiter}
		}

		written, err := fetchFile(ctx, src, e.Handle, e.Media.Size, start,
			m.fileThreads(e.Media.Size), func(n int64) {
				progress.OnDownload(e, downloader.ProgressState{
					Downloaded: n,
					Total:      e.Media.Size,
				})
				m.savePartialThrottled(taskID, e, n)
			})

		start = written
		e.Start = written
		if err == nil {
			return nil
		}
		lastErr = err

		if ctx.Err() != nil {
			return ctx.Err()
		}

		if errors.Is(err, ErrFileReferenceExpired) {
			media, rerr := m.resolver.ResolveMedia(ctx, e.ChatID, e.MessageID)
			if rerr != nil {
				return rerr
			}
			if media == nil || media.Size != e.Media.Size {
				return apperr.New(apperr.CodeInvalidArgument,
					"文件引用已失效且源文件已变化，请重新选择该文件")
			}
			e.Media = media
			continue
		}

		if !retryable(err) {
			return err
		}
	}

	return lastErr
}

// fileThreads 按文件大小决定单文件并发分片数。
func (m *Manager) fileThreads(size int64) int {
	threads, _ := m.concurrency()
	parts := int((size + ChunkSize - 1) / ChunkSize)
	if parts < 1 {
		return 1
	}
	if threads > parts {
		threads = parts
	}
	if threads < 1 {
		threads = 1
	}
	return threads
}

// partialOf 用元素信息构造断点记录。
func (m *Manager) partialOf(e *Elem, bytes int64) PartialRecord {
	return PartialRecord{
		ID:        e.PartialID,
		TaskID:    e.TaskID,
		ChatID:    e.ChatID,
		ChatName:  e.ChatName,
		MessageID: e.MessageID,
		FileName:  e.Media.Name,
		SaveName:  e.SaveName,
		Dir:       filepath.Dir(e.Path()),
		TmpPath:   e.Path(),
		Size:      e.Media.Size,
		Bytes:     bytes,
		UpdatedAt: time.Now(),
	}
}

// savePartialThrottled 每 2 秒落一次断点，避免高频写 SQLite。
func (m *Manager) savePartialThrottled(taskID string, e *Elem, bytes int64) {
	if m.partials == nil {
		return
	}
	m.mu.Lock()
	last, ok := m.lastPartialSave[taskID]
	if ok && time.Since(last) < 2*time.Second {
		m.mu.Unlock()
		return
	}
	m.lastPartialSave[taskID] = time.Now()
	m.mu.Unlock()

	id, err := m.partials.SavePartial(context.Background(), m.partialOf(e, bytes))
	if err != nil {
		return
	}
	if e.PartialID == 0 && id > 0 {
		e.PartialID = id
	}
}

// clearStaleTmp 清掉「0 字节 + 没有断点记录 + 不在下载中」的临时文件。
//
// 这类文件是上次没收尾留下的：它自己续传不了（没记录就不知道是哪条消息），
// 却会占着目标文件名，让新下载被迫改名成「xxx (1).mp4」。
func (m *Manager) clearStaleTmp(tmpPath string) {
	info, err := os.Stat(tmpPath)
	if err != nil || info.IsDir() || info.Size() != 0 {
		return
	}
	m.mu.RLock()
	_, active := m.activeTmp[tmpPath]
	m.mu.RUnlock()
	if active {
		return
	}
	if m.partials != nil {
		if recs, lerr := m.partials.ListPartials(context.Background()); lerr == nil {
			for _, rec := range recs {
				if rec.TmpPath == tmpPath {
					return
				}
			}
		}
	}
	_ = os.Remove(tmpPath)
}

// savePartialNow 立刻把一条断点写库（不做节流）。
// 用在两个「不能省」的时刻：文件刚开工（0 字节也要记下来，否则重启后任务消失）、
// 以及失败/暂停收尾（要保证断点是最新的，而不是被 2 秒节流吞掉）。
func (m *Manager) savePartialNow(e *Elem, bytes int64) {
	if m.partials == nil {
		return
	}
	id, err := m.partials.SavePartial(context.Background(), m.partialOf(e, bytes))
	if err != nil {
		return
	}
	if e.PartialID == 0 && id > 0 {
		e.PartialID = id
	}
}

// keepOrDropPartial 中断或失败时决定保留（可续传）还是删除临时文件。
func (m *Manager) keepOrDropPartial(e *Elem, state FileProgress) {
	// 取消是明确放弃：不留半截 .tmp，也不留断点记录，
	// 免得用户下次打开看到一堆「看不见的垃圾」和能续传的残片。
	// （暂停/失败才走保留逻辑，那两类的断点是有意义的。）
	if state.Status == StatusCanceled {
		_ = os.Remove(e.Path())
		if m.partials != nil {
			_ = m.partials.DeletePartialByTmp(context.Background(), e.Path())
		}
		return
	}
	bytes := state.Downloaded
	if bytes < e.Start {
		bytes = e.Start
	}
	bytes = (bytes / ChunkSize) * ChunkSize

	if m.partials == nil {
		_ = os.Remove(e.Path())
		return
	}
	if e.Media.Size > 0 && bytes >= e.Media.Size {
		// 整个文件都已经连续落盘，没什么可续传的。
		_ = os.Remove(e.Path())
		return
	}
	if bytes <= 0 {
		// 一个字节都没拿到：用户点的是取消，就彻底丢掉；
		// 是失败或暂停的话，保留 0 字节的 .tmp 和断点记录。
		// 之前这里直接把 .tmp 删掉又不留记录，重启后整条任务就凭空消失了。
		if state.Status == StatusCanceled {
			_ = os.Remove(e.Path())
			_ = m.partials.DeletePartialByTmp(context.Background(), e.Path())
			return
		}
		m.savePartialNow(e, 0)
		return
	}

	rec := m.partialOf(e, bytes)
	id, err := m.partials.SavePartial(context.Background(), rec)
	if err != nil {
		// 落库失败就没法续传，删掉临时文件避免留下无主垃圾。
		_ = os.Remove(e.Path())
		return
	}
	if e.PartialID == 0 && id > 0 {
		e.PartialID = id
	}
	// 保留 .tmp 与断点记录，用户在任务页可继续下载。
}

// markActive 标记/取消标记正在下载的临时文件。
func (m *Manager) markActive(tmpPath string, active bool) {
	if tmpPath == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if active {
		m.activeTmp[tmpPath] = struct{}{}
		return
	}
	delete(m.activeTmp, tmpPath)
}

// RestoreResumable 把磁盘上还留着的断点还原成「已暂停」的任务卡，返回还原的任务数。
//
// 保持「一个任务一张卡」：断点里记着它属于哪个任务（TaskID），按任务 ID 分组还原，
// 同一个频道里分别下的几个文件重启后不会再被合并成一张卡。
// 老版本留下的断点没有 TaskID，只能退回「会话 + 目录」分组，避免几十张单文件卡。
func (m *Manager) RestoreResumable() int {
	if m.partials == nil {
		return 0
	}
	recs, err := m.partials.ListPartials(context.Background())
	if err != nil || len(recs) == 0 {
		return 0
	}

	groups := make(map[string][]PartialRecord)
	order := make([]string, 0, len(recs))
	// legacy 标记该组是否是「没有任务 ID」的老断点：这类组沿用旧的分组方式。
	legacy := make(map[string]bool)
	for _, rec := range recs {
		if info, statErr := os.Stat(rec.TmpPath); statErr != nil || info.IsDir() {
			// 临时文件早就没了，这条断点没有续传价值，顺手清掉。
			_ = m.partials.DeletePartial(context.Background(), rec.ID)
			continue
		}
		key := rec.TaskID
		if key == "" {
			key = "legacy|" + strconv.FormatInt(rec.ChatID, 10) + "|" + rec.Dir
			legacy[key] = true
		}
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], rec)
	}

	restored := make([]Task, 0, len(order))
	m.mu.Lock()
	for _, key := range order {
		list := groups[key]
		// 还原出来的任务 ID 要稳定：第一次按原任务 ID 生成短哈希，
		// 之后断点里存的就是这个 ID，重启时原样沿用，不会每次重启都换一个名字。
		id := key
		if legacy[key] || !strings.HasPrefix(key, "resume-") {
			id = "resume-" + shortHash(key)
		}
		if _, exists := m.tasks[id]; exists {
			continue
		}
		task := &Task{
			ID:        id,
			Status:    TaskPaused,
			Dir:       list[0].Dir,
			CreatedAt: time.Now(),
			Resumed:   true,
			ETA:       -1,
			Items:     make([]ItemSpec, 0, len(list)),
			Files:     make([]FileProgress, 0, len(list)),
		}
		for _, rec := range list {
			task.Items = append(task.Items, ItemSpec{
				ChatID:       rec.ChatID,
				ChatName:     rec.ChatName,
				MessageID:    rec.MessageID,
				OriginalName: rec.FileName,
			})
			name := rec.SaveName
			if name == "" {
				name = rec.FileName
			}
			task.Files = append(task.Files, FileProgress{
				TaskID:     id,
				ChatID:     rec.ChatID,
				MessageID:  rec.MessageID,
				Name:       name,
				Downloaded: rec.Bytes,
				Total:      rec.Size,
				Status:     StatusPaused,
			})
			task.DownloadedBytes += rec.Bytes
			task.TotalBytes += rec.Size
			task.ResumeBytes += rec.Bytes
		}
		task.Total = len(task.Items)
		m.tasks[id] = task
		m.order = append(m.order, id)
		m.snapshotDownloaded[id] = make(map[string]int64)
		m.fileSpeed[id] = make(map[string]float64)
		restored = append(restored, cloneTask(task))
	}
	m.mu.Unlock()

	for _, task := range restored {
		m.notifyWithFile(task, nil)
	}
	return len(restored)
}

// shortHash 把一组断点的键压成短哈希，用作还原任务卡的 ID。
func shortHash(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:5])
}

// ListPartials 返回可续传的断点列表，临时文件已丢失的记录会被过滤。
func (m *Manager) ListPartials() []PartialRecord {
	if m.partials == nil {
		return nil
	}
	recs, err := m.partials.ListPartials(context.Background())
	if err != nil {
		return nil
	}
	res := make([]PartialRecord, 0, len(recs))
	m.mu.RLock()
	active := make(map[string]struct{}, len(m.activeTmp))
	for path := range m.activeTmp {
		active[path] = struct{}{}
	}
	m.mu.RUnlock()
	for _, rec := range recs {
		if _, ok := active[rec.TmpPath]; ok {
			// 正在下载的文件不是「可续传」，避免用户重复点续传。
			continue
		}
		if info, statErr := os.Stat(rec.TmpPath); statErr != nil || info.IsDir() {
			_ = m.partials.DeletePartial(context.Background(), rec.ID)
			continue
		}
		res = append(res, rec)
	}
	return res
}

// ResumePartial 从指定断点继续下载，返回新任务 ID。
func (m *Manager) ResumePartial(ctx context.Context, id int64) (string, error) {
	if m.partials == nil {
		return "", apperr.New(apperr.CodeUnknown, "断点存储未启用")
	}
	recs, err := m.partials.ListPartials(ctx)
	if err != nil {
		return "", apperr.Wrap(apperr.CodeIO, "读取断点失败", err)
	}
	var target *PartialRecord
	for i := range recs {
		if recs[i].ID == id {
			target = &recs[i]
			break
		}
	}
	if target == nil {
		return "", apperr.New(apperr.CodeNotFound, "断点记录不存在")
	}
	if _, statErr := os.Stat(target.TmpPath); statErr != nil {
		_ = m.partials.DeletePartial(ctx, id)
		return "", apperr.New(apperr.CodeNotFound, "断点文件已不存在，请重新下载")
	}
	if target.Dir == "" {
		target.Dir = filepath.Dir(target.TmpPath)
	}

	item := ItemSpec{
		ChatID:       target.ChatID,
		ChatName:     target.ChatName,
		MessageID:    target.MessageID,
		OriginalName: target.FileName,
	}
	return m.enqueue(target.Dir, []ItemSpec{item}, target), nil
}

// DiscardPartial 丢弃一个断点（删除记录与临时文件）。
func (m *Manager) DiscardPartial(id int64) error {
	if m.partials == nil {
		return apperr.New(apperr.CodeUnknown, "断点存储未启用")
	}
	recs, err := m.partials.ListPartials(context.Background())
	if err != nil {
		return apperr.Wrap(apperr.CodeIO, "读取断点失败", err)
	}
	for _, rec := range recs {
		if rec.ID != id {
			continue
		}
		if rec.TmpPath != "" {
			_ = os.Remove(rec.TmpPath)
		}
		return m.partials.DeletePartial(context.Background(), id)
	}
	return apperr.New(apperr.CodeNotFound, "断点记录不存在")
}

// checkDiskSpace 在真正落盘前预估所需空间，空间不足时直接失败并给出可读原因。
//
// 只统计还没下完的部分（续传任务按剩余字节算），并留 64 MB 余量给
// 文件系统与同时进行的最小写入，避免刚好卡在临界值上。
func (m *Manager) checkDiskSpace(task *Task, elems []*Elem) error {
	free, ok := diskFree(task.Dir)
	if !ok {
		// 取不到可用空间就不拦，交给写入时的 ENOSPC 处理。
		return nil
	}

	var required int64
	for _, e := range elems {
		remain := e.Media.Size - e.Start
		if remain > 0 {
			required += remain
		}
	}
	return spaceError(required, free, task.Dir)
}

// spaceError 判断所需空间是否够用，留 64 MB 余量给文件系统与其他写入。
//
// 单独拆出来便于单测（真实磁盘可用空间不可控）。
func spaceError(required, free int64, dir string) error {
	if required <= 0 {
		return nil
	}
	const margin = 64 << 20
	if required+margin <= free {
		return nil
	}
	return apperr.New(apperr.CodeIO, fmt.Sprintf(
		"磁盘剩余空间不足：本次需要 %s，%s 只剩 %s",
		DescribeSize(required), dir, DescribeSize(free)))
}

// RetryFailed 在当前任务卡里重试失败的条目，不新建任务。
//
// 只重下失败项：已完成的文件不重复下载，也不会覆盖已落盘的成品。任务卡里
// 的进度条原地重置后继续走，用户看到的是同一张卡从失败恢复，而不是又冒出
// 一张内容相同的新卡（之前那样点两次重试就会堆出好几张重复卡片）。
func (m *Manager) RetryFailed(ctx context.Context, taskID string) error {
	m.mu.Lock()
	task, ok := m.tasks[taskID]
	if !ok {
		m.mu.Unlock()
		return apperr.New(apperr.CodeNotFound, "任务不存在")
	}
	if task.Status == TaskRunning || task.Status == TaskPending {
		m.mu.Unlock()
		return apperr.New(apperr.CodeBusy, "任务还在进行中，请等待结束或先取消")
	}
	byKey := make(map[string]ItemSpec, len(task.Items))
	for _, it := range task.Items {
		byKey[progressKey(it.ChatID, it.MessageID)] = it
	}
	retry := failedItems(task.Files, byKey)
	m.mu.Unlock()

	if len(retry) == 0 {
		return apperr.New(apperr.CodeInvalidArgument, "这个任务没有失败的条目")
	}
	return m.restart(taskID, retry)
}

// failedItems 从任务的条目里挑出状态为失败的那些。
func failedItems(files []FileProgress, byKey map[string]ItemSpec) []ItemSpec {
	retry := make([]ItemSpec, 0, len(files))
	for _, f := range files {
		if f.Status != StatusFailed {
			continue
		}
		if it, ok := byKey[progressKey(f.ChatID, f.MessageID)]; ok {
			retry = append(retry, it)
		}
	}
	return retry
}

// ResumeUnfinished 继续任务里所有还没下完的条目（失败 / 已取消 / 已暂停 / 排队中）。
//
// 这是「重试此文件」之后任务被意外打断的兜底：不管任务卡停在哪一种终态，
// 只要还有没下完的文件，就能带上磁盘断点接着下，不用重新挑文件、不会从头开始。
// 已完成的文件不在本轮里，避免把已经落盘的成品再覆盖一遍。
func (m *Manager) ResumeUnfinished(ctx context.Context, taskID string) error {
	m.mu.Lock()
	task, ok := m.tasks[taskID]
	if !ok {
		m.mu.Unlock()
		return apperr.New(apperr.CodeNotFound, "任务不存在")
	}
	if task.Status == TaskRunning || task.Status == TaskPending {
		m.mu.Unlock()
		return apperr.New(apperr.CodeBusy, "任务还在进行中，请等待结束或先暂停")
	}
	done := make(map[string]bool, len(task.Files))
	for _, f := range task.Files {
		if f.Status == StatusCompleted {
			done[progressKey(f.ChatID, f.MessageID)] = true
		}
	}
	unfinished := make([]ItemSpec, 0, len(task.Items))
	for _, item := range task.Items {
		if !done[progressKey(item.ChatID, item.MessageID)] {
			unfinished = append(unfinished, item)
		}
	}
	m.mu.Unlock()

	if len(unfinished) == 0 {
		return apperr.New(apperr.CodeInvalidArgument, "这个任务的文件都已经下载完成")
	}
	return m.restart(taskID, unfinished)
}

// fileStatusOf 查某条文件在任务卡里当前的状态（查不到返回空串）。
func fileStatusOf(files []FileProgress, chatID int64, messageID int) string {
	for _, f := range files {
		if f.ChatID == chatID && f.MessageID == messageID {
			return f.Status
		}
	}
	return ""
}

// RetryFile 在当前任务卡里只重试一个文件（按会话 + 消息 ID 定位）。
//
// 和 RetryFailed 一样留在原任务里：新建任务会让同一张卡变成两张，
// 而且新卡只含一个条目，原卡的失败状态还挂着，看着像没重试成功。
func (m *Manager) RetryFile(ctx context.Context, taskID string, chatID int64, messageID int) error {
	m.mu.Lock()
	task, ok := m.tasks[taskID]
	if !ok {
		m.mu.Unlock()
		return apperr.New(apperr.CodeNotFound, "任务不存在")
	}
	var target *ItemSpec
	for i := range task.Items {
		if task.Items[i].ChatID == chatID && task.Items[i].MessageID == messageID {
			it := task.Items[i]
			target = &it
			break
		}
	}
	if target == nil {
		m.mu.Unlock()
		return apperr.New(apperr.CodeNotFound, "任务里没有这个文件")
	}
	// 已经落盘的文件不重复下载，免得把成品覆盖成半截。
	if fileStatusOf(task.Files, chatID, messageID) == StatusCompleted {
		m.mu.Unlock()
		return apperr.New(apperr.CodeInvalidArgument, "这个文件已经下载完成，无需重试")
	}
	if task.Status == TaskRunning || task.Status == TaskPending {
		// 任务还在跑：直接拒绝的话前端只能弹一句「任务还在进行中」，
		// 用户点完看不到任何变化，就是「重试没反应」。
		// 这里改成排队：这一轮结束后立刻接着重跑这一条，并把该行标成「排队中」，
		// 点击立刻有反馈，也不用打断正在下载的其它文件。
		task.retryQueue = append(task.retryQueue, *target)
		m.mu.Unlock()
		m.onFileProgress(taskID, FileProgress{
			TaskID:    taskID,
			ChatID:    chatID,
			MessageID: messageID,
			Name:      target.OriginalName,
			Status:    StatusPending,
			Error:     "已排队，本轮结束后自动重试",
		})
		return nil
	}
	m.mu.Unlock()

	return m.restart(taskID, []ItemSpec{*target})
}

// takeRetryQueue 取走排队中的重试条目（有的话）。
func (m *Manager) takeRetryQueue(taskID string) []ItemSpec {
	m.mu.Lock()
	defer m.mu.Unlock()
	task := m.tasks[taskID]
	if task == nil || len(task.retryQueue) == 0 {
		return nil
	}
	items := task.retryQueue
	task.retryQueue = nil
	return items
}

// drainRetryQueue 在当前这一轮结束后接着跑排队中的重试。
//
// 只在本轮正常收尾（失败/完成）时接管：用户中途暂停或取消，就不该再自己跑起来；
// 已经被更晚的一轮接管时也不碰队列，交给新一轮收尾时处理。
func (m *Manager) drainRetryQueue(taskID string, seq int) {
	if m.superseded(taskID, seq) {
		return
	}
	m.mu.RLock()
	task := m.tasks[taskID]
	status := TaskStatus("")
	pausing := false
	queued := 0
	if task != nil {
		status = task.Status
		pausing = task.pausing
		queued = len(task.retryQueue)
	}
	m.mu.RUnlock()
	// 先判断再取走：暂停/取消时不能把队列清空，否则这些「排队中」的重试就丢了。
	if task == nil || queued == 0 || pausing || (status != TaskFailed && status != TaskCompleted) {
		return
	}
	items := m.takeRetryQueue(taskID)
	if len(items) == 0 {
		return
	}
	if err := m.restart(taskID, items); err != nil {
		// 重启失败（比如用户刚好又点了暂停）就把行状态还原成失败，别一直挂着「排队中」。
		m.settlePending(taskID, 0, StatusFailed, "重试没有启动："+apperr.MessageOf(err))
	}
}

// ClearFinished 移除所有已结束（完成 / 失败 / 取消）的任务。
//
// 排队中、下载中、已暂停的任务都保留：已暂停还带着断点，点「全部继续」能接着下，
// 清掉就等于把用户没下完的东西删了（历史上就这么误删过一次）。
func (m *Manager) ClearFinished() int {
	m.mu.Lock()
	removed := 0
	dropped := make([]string, 0, len(m.order))
	kept := m.order[:0]
	for _, id := range m.order {
		task := m.tasks[id]
		if task != nil && !isFinishedStatus(task.Status) {
			kept = append(kept, id)
			continue
		}
		delete(m.tasks, id)
		delete(m.snapshotDownloaded, id)
		delete(m.fileSpeed, id)
		delete(m.lastPartialSave, id)
		if task != nil {
			dropped = append(dropped, id)
		}
		removed++
	}
	m.order = kept
	m.mu.Unlock()

	// 任务卡删了，它残留的断点也要一起清掉，否则重启又会被还原成一张「已暂停」的空卡。
	m.dropPartialsOf(dropped)
	return removed
}

// isFinishedStatus 判断任务是否已经真正结束（可以清理）。
func isFinishedStatus(status TaskStatus) bool {
	switch status {
	case TaskCompleted, TaskFailed, TaskCanceled:
		return true
	default:
		return false
	}
}

// dropPartialsOf 删掉这些任务留下的断点记录与临时文件。
func (m *Manager) dropPartialsOf(taskIDs []string) {
	if m.partials == nil || len(taskIDs) == 0 {
		return
	}
	wanted := make(map[string]struct{}, len(taskIDs))
	for _, id := range taskIDs {
		wanted[id] = struct{}{}
	}
	recs, err := m.partials.ListPartials(context.Background())
	if err != nil {
		return
	}
	for _, rec := range recs {
		if rec.TaskID == "" {
			// 老断点没有 TaskID，无法确认归属，留着交给续传列表处理。
			continue
		}
		if _, ok := wanted[rec.TaskID]; !ok {
			// 重启还原出来的卡 ID 是 resume-<hash>，回推一下再比。
			if _, ok = wanted["resume-"+shortHash(rec.TaskID)]; !ok {
				continue
			}
		}
		_ = m.partials.DeletePartial(context.Background(), rec.ID)
		if rec.TmpPath != "" {
			_ = os.Remove(rec.TmpPath)
			m.markActive(rec.TmpPath, false)
		}
	}
}

// finalize 关闭文件句柄，保留完整文件并删除不完整临时文件。
//
// seq 是这一轮的序号：如果中途已经被更晚的一轮接管，文件本身照样收尾
// （关句柄、留断点，新一轮要用它续传），但不再往任务卡上写状态与历史，
// 免得旧一轮的「已取消」把新一轮刚跑起来的行覆盖掉。
func (m *Manager) finalize(taskID string, seq int, elems []*Elem, states []FileProgress, fallbackStatus, fallbackError string) {
	stale := m.superseded(taskID, seq)
	m.mu.RLock()
	task := m.tasks[taskID]
	m.mu.RUnlock()
	if task == nil {
		return
	}

	stateByID := make(map[string]FileProgress, len(states))
	for _, state := range states {
		stateByID[progressKey(state.ChatID, state.MessageID)] = state
	}
	for _, e := range elems {
		tmpPath := e.Path()
		finalPath := e.FinalPath()

		state, ok := stateByID[progressKey(e.ChatID, e.MessageID)]
		if !ok || state.Status == StatusPending || state.Status == StatusDownloading {
			state = FileProgress{
				TaskID: taskID, ChatID: e.ChatID, MessageID: e.MessageID, Name: e.SaveName,
				Path: finalPath, Total: e.Media.Size, Status: fallbackStatus,
				Error: fallbackError,
			}
			if state.Status == "" {
				state.Status = StatusFailed
			}
			if state.Error == "" && state.Status == StatusFailed {
				state.Error = "下载未能完成"
			}
		}
		// 暂停 ≠ 取消：分片下载层看到的是 context.Canceled，OnDone 会把文件状态记成
		// canceled；但用户点的是「暂停」，断点和半截 .tmp 必须留住，否则点「继续」
		// 时断点已被当垃圾删掉，只能从 0 重下。这一行以前缺失，所以暂停→继续会丢进度。
		if state.Status == StatusCanceled && (fallbackStatus == StatusPaused || m.isPausing(taskID)) {
			state.Status = StatusPaused
		}
		if state.Status == StatusCanceled || state.Status == StatusPaused {
			// 取消 / 暂停都是用户主动行为，不是错误；界面按状态展示即可。
			state.Error = ""
		}

		closeErr := e.Close()
		if closeErr != nil && state.Status == StatusCompleted {
			state.Status, state.Error = StatusFailed, "关闭临时文件失败："+closeErr.Error()
		}
		if state.Status == StatusCompleted && closeErr == nil {
			info, statErr := os.Stat(tmpPath)
			if statErr != nil {
				state.Status, state.Error = StatusFailed, "下载文件不存在："+statErr.Error()
			} else if e.Media.Size > 0 && info.Size() != e.Media.Size {
				state.Status, state.Error = StatusFailed, "文件大小校验失败"
			} else {
				// --rewrite-ext：按文件头 MIME 纠正扩展名（tdl 同款行为）。
				if m.rewriteExtOn() {
					if renamed := rewriteExt(tmpPath, e.SaveName); renamed != e.SaveName {
						e.SaveName = renamed
						finalPath = e.FinalPath()
					}
				}
				if renameErr := os.Rename(tmpPath, finalPath); renameErr != nil {
					state.Status, state.Error = StatusFailed, "保存文件失败："+renameErr.Error()
				} else {
					state.Path = finalPath
					if e.Media.Date > 0 {
						t := time.Unix(e.Media.Date, 0)
						_ = os.Chtimes(finalPath, t, t)
					}
				}
			}
		}
		if state.Status != StatusCompleted {
			if closeErr != nil && state.Error == "" {
				state.Error = "关闭临时文件失败：" + closeErr.Error()
			}
			m.keepOrDropPartial(e, state)
		} else if m.partials != nil {
			// 完成即清掉断点记录。
			_ = m.partials.DeletePartialByTmp(context.Background(), tmpPath)
		}
		// 文件已经收尾，不再算「正在下载」，断点（若有）可以出现在续传列表里。
		m.markActive(tmpPath, false)
		state.Name = e.SaveName
		if stale {
			continue
		}
		m.onFileProgress(taskID, state)
		m.appendHistory(task.ID, e.ChatID, e.ChatName, e.MessageID, e.DocID,
			e.Media.Name, e.SaveName, finalPath, e.Media.Size,
			state.Status, state.Error)
	}
}

func (m *Manager) appendHistory(taskID string, chatID int64, chatName string,
	messageID int, docID int64, fileName, savedAs, path string, size int64, status, errMsg string) {
	if m.history != nil {
		_ = m.history.Append(context.Background(), taskID, chatID, chatName,
			messageID, docID, fileName, savedAs, path, size, status, errMsg)
	}
}

// refreshSpeeds 重算每个在跑文件的速度，并把它们加起来作为任务速度。
//
// 口径和 tdl 终端进度条一致：速度 = 累计字节 ÷ 从起算到现在的时长（全程平均），
// 每秒用新的 now 重算一次。所以网络一慢，读数会平滑地一点点往下挪，而不是
// 一会儿冲高峰、一会儿掉到 0；任务速度恒等于各文件速度之和，ETA 也用它算，
// 界面上不会再有互相打架的三个数字。
//
// 调用方必须持有 m.mu 写锁。
func (m *Manager) refreshSpeeds(task *Task, now time.Time) {
	var speed float64
	for i := range task.Files {
		f := &task.Files[i]
		if f.Status != StatusDownloading {
			f.Speed = 0
			continue
		}
		avg := task.avgs[progressKey(f.ChatID, f.MessageID)]
		if avg == nil {
			f.Speed = 0
			continue
		}
		f.Speed = avg.Rate(f.Downloaded, now)
		switch {
		case f.Speed > 0 && f.Total > f.Downloaded:
			f.ETA = float64(f.Total-f.Downloaded) / f.Speed
		case f.Total > 0 && f.Downloaded >= f.Total:
			f.ETA = 0
		default:
			f.ETA = -1
		}
		speed += f.Speed
	}
	task.Speed = speed
	switch {
	case task.Speed > 0 && task.TotalBytes > task.DownloadedBytes:
		task.ETA = float64(task.TotalBytes-task.DownloadedBytes) / task.Speed
	case task.TotalBytes > 0 && task.DownloadedBytes >= task.TotalBytes:
		task.ETA = 0
	default:
		task.ETA = -1
	}
}

// emitFile 上报单个文件进度：只有仍在最新一轮的上报才落到任务卡上。
//
// 旧一轮在等待退出时还会零星吐几条进度，直接透传会把行状态改回「已取消 / 失败」，
// 界面看起来就像「点了重试，任务被取消了」。
func (m *Manager) emitFile(taskID string, seq int, fp FileProgress) {
	if m.superseded(taskID, seq) {
		return
	}
	m.onFileProgress(taskID, fp)
}

// recount 按文件行的当前状态重算完成 / 失败数（调用方持锁）。
//
// 这是任务卡计数的唯一来源：Completed / Failed 不再由事件累加，而是每次行状态变化后
// 重新数一遍。以前两者各走一条路，重试时就会出现「组头说失败 1、某行已经在下载」。
func recount(task *Task) {
	completed, failed := 0, 0
	for _, f := range task.Files {
		switch f.Status {
		case StatusCompleted:
			completed++
		case StatusFailed:
			failed++
		}
	}
	task.Completed, task.Failed = completed, failed
}

// prepareRunRowsLocked 在切到「下载中」的那一刻就把这一轮要跑的行重置成「排队中」，
// 并按行状态重算整组计数（调用方持锁）。
//
// 这一步必须在推快照之前同步做：以前它留在 goroutine 里，还要先等上一轮退出（最长 5 秒），
// 界面先收到「下载中 + 上一轮的失败行」，中间那段就是「失败 1 与下载中并存」、
// 计数和进度条各说各话。
//
// seed 是本轮重置时已知的续传字节（按「会话:消息」索引）。暂停→继续时这里必须带上
// 断点字节：以前一律清 0，界面在点「继续」的瞬间就掉到 0%，用户看到的就是「进度没了」。
func (m *Manager) prepareRunRowsLocked(taskID string, task *Task, items []ItemSpec, seed map[string]int64) {
	wanted := make(map[string]bool, len(items))
	for _, item := range items {
		wanted[progressKey(item.ChatID, item.MessageID)] = true
	}
	// 每行的字节基线跟着换：重试的行从 0 起算，已完成的文件保留原值。
	bytes := make(map[string]int64, len(task.Files))
	sum := int64(0)
	for i := range task.Files {
		f := &task.Files[i]
		key := progressKey(f.ChatID, f.MessageID)
		if wanted[key] {
			f.Status = StatusPending
			f.Downloaded = seed[key]
			f.Speed = 0
			f.ETA = 0
			f.Error = ""
			f.Code = ""
			f.Note = ""
		}
		bytes[key] = f.Downloaded
		sum += f.Downloaded
	}
	// 组里已经完成的文件仍留在行里（它们本来就是这一组的一部分），
	// 总条数按整组算：不能把「完成 1/3」写成「完成 0/2」。
	if n := len(task.Items); n > task.Total {
		task.Total = n
	}
	if len(task.Files) > task.Total {
		task.Total = len(task.Files)
	}
	recount(task)
	// 进度条也按留下的行重算：已完成的那份仍算数，重试的行从 0 开始。
	task.DownloadedBytes = sum
	// 增量采样的基线一起换掉，否则「下载字节不能倒退」的保护会把重试的行钳在旧字节上。
	m.snapshotDownloaded[taskID] = bytes
	m.fileSpeed[taskID] = make(map[string]float64)
	task.avgs = make(map[string]*speedAverage)
}

// applyResumeBaselineLocked 用真实断点字节校准本轮各行与增量采样基线（调用方持锁）。
//
// 为什么要校准两次：切「下载中」那一刻还没扫完磁盘断点，只能先用界面上最后上报的字节兜着；
// 扫完以后以断点记录为准——它在暂停收尾时刚落过库，比界面数字准，而且已经按分片对齐。
// 扫不到断点的条目在这里归零：这一轮确实要从 0 下，界面上不能留着旧数字假装还在。
func (m *Manager) applyResumeBaselineLocked(taskID string, task *Task, resumes map[string]*PartialRecord) {
	bytes := make(map[string]int64, len(task.Files))
	sum := int64(0)
	for i := range task.Files {
		f := &task.Files[i]
		key := progressKey(f.ChatID, f.MessageID)
		if f.Status == StatusPending || f.Status == StatusDownloading {
			base := int64(0)
			if rec := resumes[key]; rec != nil && rec.Bytes > 0 {
				base = rec.Bytes
			}
			f.Downloaded = base
		}
		bytes[key] = f.Downloaded
		sum += f.Downloaded
	}
	task.DownloadedBytes = sum
	m.snapshotDownloaded[taskID] = bytes
}

// onFileProgress 处理单个文件的进度更新。
func (m *Manager) onFileProgress(taskID string, fp FileProgress) {
	m.mu.Lock()
	task := m.tasks[taskID]
	if task == nil {
		m.mu.Unlock()
		return
	}
	if fp.TaskID == "" {
		fp.TaskID = taskID
	}
	key := progressKey(fp.ChatID, fp.MessageID)
	if fp.Speed < 0 {
		fp.Speed = 0
	}
	if fp.Status == StatusCompleted || fp.Status == StatusFailed ||
		fp.Status == StatusCanceled || fp.Status == StatusPaused {
		fp.Speed = 0
	}
	oldStatus := StatusPending
	found := false
	for i := range task.Files {
		if task.Files[i].ChatID == fp.ChatID && task.Files[i].MessageID == fp.MessageID {
			oldStatus = task.Files[i].Status
			task.Files[i] = fp
			found = true
			break
		}
	}
	if !found {
		task.Files = append(task.Files, fp)
	}
	task.lastProgress = time.Now()

	// 计数只从行状态推出来，不再单独 ±1：这样任务卡上的「完成 x/y · 失败 n」、
	// 进度条和每一行的状态永远说同一件事，不会再出现「失败 1」和「下载中」并存。
	recount(task)

	// 汇总已下载字节（速度另算：累计平均，见 refreshSpeeds）。
	previous := m.snapshotDownloaded[taskID][key]
	if fp.Downloaded < previous {
		fp.Downloaded = previous
		for i := range task.Files {
			if task.Files[i].ChatID == fp.ChatID && task.Files[i].MessageID == fp.MessageID {
				task.Files[i].Downloaded = previous
				break
			}
		}
	} else {
		task.DownloadedBytes += fp.Downloaded - previous
		m.snapshotDownloaded[taskID][key] = fp.Downloaded
	}

	// 每个文件一条速度基线：起算字节 + 起算时刻。
	//
	// 基线在「这个文件第一次开始下载」时建立，续传/重试/继续时按当时的字节数重建，
	// 这样速度只统计本轮真正跑出来的字节，不会把断点前的量一口气算成一秒的速度。
	now := time.Now()
	if task.avgs == nil {
		task.avgs = make(map[string]*speedAverage)
	}
	avg := task.avgs[key]
	if avg == nil || (fp.Status == StatusDownloading && oldStatus != StatusDownloading) {
		avg = &speedAverage{}
		avg.Reset(now, fp.Downloaded)
		task.avgs[key] = avg
	}

	// 与 tdl 终端同一口径：文件速度 = 已下载 ÷ 用时，任务速度 = 各在跑文件之和。
	m.refreshSpeeds(task, now)
	// 这次推给界面的单个文件快照也用同一份速度，别和任务卡里的文件行对不上。
	for i := range task.Files {
		if task.Files[i].ChatID == fp.ChatID && task.Files[i].MessageID == fp.MessageID {
			fp.Speed, fp.ETA = task.Files[i].Speed, task.Files[i].ETA
			break
		}
	}

	// 节流：进行中的进度事件最多每 200ms 推一次，状态变化（完成/失败/取消）立即推。
	//
	// 分块写入可能十几毫秒一次，全部透传到前端会让 React 每帧都在整体替换
	// 任务对象，界面表现为「数字乱跳、进度条一顿一顿」。200ms 既够实时，
	// 又不会压垮渲染。被丢掉的那次不直接扔：留一次「尾随补发」，保证窗口
	// 结束时界面拿到的是最新状态，不会停在旧数字上。
	var flushAfter time.Duration
	skip := false
	if fp.Status == StatusDownloading {
		now := time.Now()
		last := m.lastEmit[taskID]
		if !last.IsZero() && now.Sub(last) < 200*time.Millisecond {
			skip = true
			flushAfter = 200*time.Millisecond - now.Sub(last)
			if m.pendingFlush[taskID] {
				flushAfter = 0 // 已经排了一次补发，不再重复排
			}
			m.pendingFlush[taskID] = true
		} else {
			m.lastEmit[taskID] = now
		}
	}

	snapshot := cloneTask(task)
	m.mu.Unlock()

	if skip {
		if flushAfter > 0 {
			time.AfterFunc(flushAfter, func() {
				m.mu.Lock()
				m.lastEmit[taskID] = time.Now()
				delete(m.pendingFlush, taskID)
				m.mu.Unlock()
				m.notifyTask(taskID)
			})
		}
		return
	}
	m.notifyWithFile(snapshot, &fp)
}

// notifyTask 汇总任务状态并通知上层。
func (m *Manager) notifyTask(taskID string) {
	m.mu.RLock()
	task := m.tasks[taskID]
	if task == nil {
		m.mu.RUnlock()
		return
	}
	snapshot := cloneTask(task)
	m.mu.RUnlock()

	m.notifyWithFile(snapshot, nil)
}

// notifyWithFile 把任务快照（可选带单文件进度）推给上层。
func (m *Manager) notifyWithFile(task Task, file *FileProgress) {
	m.mu.RLock()
	notify := m.notify
	m.mu.RUnlock()
	if notify == nil {
		return
	}
	notify(task, file)
}

// finish 结束任务。
//
// seq 是这一轮的序号：已经被更晚的一轮接管时直接忽略，否则旧一轮迟到的
// 「已取消 / 已暂停」会把刚恢复的任务打回原样（用户点重试却看到任务被取消）。
// setCode 把分类后的错误码挂到任务上。
//
// 任务级 Error 只保留面向用户的中文文案，错误码单独存一份：前端把它显示成
// 一个可复制的小标签，排查时不必再从文案里猜是哪一类失败。
func (m *Manager) setCode(taskID string, code apperr.Code) {
	if code == "" || code == apperr.CodeUnknown {
		return
	}
	m.mu.Lock()
	if t := m.tasks[taskID]; t != nil {
		t.ErrorCode = string(code)
	}
	m.mu.Unlock()
}

func (m *Manager) finish(taskID string, seq int, status TaskStatus, errMsg string) {
	if m.superseded(taskID, seq) {
		return
	}
	m.mu.Lock()
	task := m.tasks[taskID]
	if task == nil {
		m.mu.Unlock()
		return
	}
	task.Status = status
	task.Error = errMsg
	task.FinishedAt = time.Now()
	task.Speed = 0
	task.ETA = 0
	task.cancel = nil
	snapshot := cloneTask(task)
	m.mu.Unlock()

	m.notifyWithFile(snapshot, nil)

	// 结束事件补发两次：万一首次推送被 WebView 的消息队列吞掉，界面会一直
	// 停在「下载中」。终态补发很便宜，且只会读到已结束状态，不会造成乱序。
	for _, delay := range []time.Duration{400 * time.Millisecond, 1500 * time.Millisecond} {
		d := delay
		time.AfterFunc(d, func() { m.notifyTask(taskID) })
	}
}

// Cancel 取消一个任务。
func (m *Manager) Cancel(taskID string) error {
	m.mu.Lock()
	task := m.tasks[taskID]
	if task == nil {
		m.mu.Unlock()
		return apperr.New(apperr.CodeNotFound, "任务不存在")
	}
	if task.Status != TaskRunning && task.Status != TaskPending {
		m.mu.Unlock()
		return apperr.New(apperr.CodeInvalidArgument, "任务已结束，无法取消")
	}
	cancel := task.cancel
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	return nil
}

// Pause 暂停一个排队中或正在下载的任务：中断下载但保留断点，可原地继续。
func (m *Manager) Pause(taskID string) error {
	m.mu.Lock()
	task := m.tasks[taskID]
	if task == nil {
		m.mu.Unlock()
		return apperr.New(apperr.CodeNotFound, "任务不存在")
	}
	if task.Status == TaskPaused {
		m.mu.Unlock()
		return nil
	}
	if task.Status != TaskRunning && task.Status != TaskPending {
		m.mu.Unlock()
		return apperr.New(apperr.CodeInvalidArgument, "任务已结束，无法暂停")
	}
	task.pausing = true
	// 立刻把状态切到 paused 并推一次快照。
	//
	// 只是 cancel 的话，界面要等当前分片写完、run 走到收尾才看到「已暂停」——
	// 低速限流或大分片时能拖好几秒，用户的感觉就是「点了暂停没反应」。
	task.Status = TaskPaused
	task.Speed = 0
	task.ETA = -1
	task.Error = ""
	for i := range task.Files {
		switch task.Files[i].Status {
		case StatusDownloading, StatusPending:
			task.Files[i].Status = StatusPaused
			task.Files[i].Speed = 0
		}
	}
	recount(task)
	cancel := task.cancel
	snapshot := cloneTask(task)
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	m.notifyWithFile(snapshot, nil)
	return nil
}

// ResumeTask 继续一个已暂停的任务，仍使用同一个任务卡。
//
// 只重跑没下完的条目：已完成的文件从 Items 里摘掉，未完成的靠断点记录
// 从已落盘的位置续传，所以继续之后不会从头开始。
func (m *Manager) ResumeTask(taskID string) error {
	m.mu.Lock()
	task, ok := m.tasks[taskID]
	if !ok {
		m.mu.Unlock()
		return apperr.New(apperr.CodeNotFound, "任务不存在")
	}
	if task.Status != TaskPaused {
		m.mu.Unlock()
		return apperr.New(apperr.CodeInvalidArgument, "任务未暂停，无需继续")
	}
	finished := make(map[string]bool, len(task.Files))
	for _, f := range task.Files {
		if f.Status == StatusCompleted {
			finished[progressKey(f.ChatID, f.MessageID)] = true
		}
	}
	items := make([]ItemSpec, 0, len(task.Items))
	for _, item := range task.Items {
		if !finished[progressKey(item.ChatID, item.MessageID)] {
			items = append(items, item)
		}
	}
	m.mu.Unlock()

	if len(items) == 0 {
		// 所有文件其实都已经下完，只差收尾。
		m.finish(taskID, 0, TaskCompleted, "")
		return nil
	}
	return m.restart(taskID, items)
}

// restart 原地重启任务：同一个任务 ID、同一张任务卡，只是把 items 这批文件再跑一遍。
//
// 暂停后继续、失败重试都走这里。先等上一轮真正退出再扫磁盘断点——两轮同时写
// 同一个 .tmp 会互相覆盖；但等待要有上限，旧的一轮卡在网络读上时不能把「继续」拖死。
func (m *Manager) restart(taskID string, items []ItemSpec) error {
	m.mu.Lock()
	task, ok := m.tasks[taskID]
	if !ok {
		m.mu.Unlock()
		return apperr.New(apperr.CodeNotFound, "任务不存在")
	}
	if task.Status == TaskRunning || task.Status == TaskPending {
		m.mu.Unlock()
		return apperr.New(apperr.CodeBusy, "任务还在进行中，请等待结束或先取消")
	}
	prevRun := task.runDone
	// 先把状态切回「下载中」并立刻推一次快照，再去等上一轮退出、扫磁盘断点。
	// 扫断点要遍历目录，放在状态切换之前的话界面会卡在「已暂停 / 失败」上，
	// 这就是之前点了继续却要愣一会儿才动的原因。
	task.Status = TaskRunning
	task.pausing = false
	// 立刻作废上一轮的序号：它接下来的 finalize / finish 一律不再改任务状态。
	// 少了这一步，「暂停后马上点重试」时旧一轮会以「已取消」收尾，界面上任务就变已取消。
	task.runSeq++
	task.Error = ""
	task.Speed = 0
	task.ETA = 0
	task.StartedAt = time.Now()
	task.FinishedAt = time.Time{}
	// 行与计数当场一起重置，和「下载中」这个状态同一时刻生效：界面收到的第一帧快照
	// 就已经是「重试的行排队中、失败计数已归零」，不会出现失败与下载中并存。
	// 暂停→继续的行带上它暂停时的字节，界面不会先掉到 0 再跳回来。
	seed := make(map[string]int64, len(items))
	for _, f := range task.Files {
		if f.Status == StatusPaused && f.Downloaded > 0 {
			seed[progressKey(f.ChatID, f.MessageID)] = f.Downloaded
		}
	}
	m.prepareRunRowsLocked(taskID, task, items, seed)
	snapshot := cloneTask(task)
	m.mu.Unlock()
	m.notifyWithFile(snapshot, nil)

	wanted := make(map[string]bool, len(items))
	for _, item := range items {
		wanted[progressKey(item.ChatID, item.MessageID)] = true
	}
	items = append([]ItemSpec(nil), items...)

	go func() {
		// 等上一轮真正退出：两轮同时写同一个 .tmp 会互相覆盖。
		if prevRun != nil {
			select {
			case <-prevRun:
			case <-time.After(5 * time.Second):
			}
		}

		// 断点按「会话 + 消息」索引；没有断点的条目退化成整文件重下。
		resumes := make(map[string]*PartialRecord)
		var resumeBytes int64
		if m.partials != nil {
			if recs, err := m.partials.ListPartials(context.Background()); err == nil {
				for i := range recs {
					rec := recs[i]
					key := progressKey(rec.ChatID, rec.MessageID)
					if !wanted[key] {
						continue
					}
					if _, exists := resumes[key]; exists {
						continue
					}
					if info, statErr := os.Stat(rec.TmpPath); statErr != nil || info.IsDir() {
						continue
					}
					r := rec
					resumes[key] = &r
					resumeBytes += rec.Bytes
				}
			}
		}

		ctx, cancel := context.WithCancel(context.Background())

		m.mu.Lock()
		if task.Status != TaskRunning {
			// 等待期间又被暂停/取消了，这轮重启作废（序号已作废，旧一轮也不会再改状态）。
			m.mu.Unlock()
			cancel()
			return
		}
		// Items 保留整批（重试过的文件之后还能再单独重试），本轮只跑 items 这一批。
		task.Items = mergeItems(task.Items, items)
		task.runItems = items
		// 行、计数、字节基数已经在切状态时重置过（prepareRunRowsLocked），
		// 这里只补本轮真正要跑的那批条目，不能再把 Files 整个清空——
		// 清空会把已经完成的文件从组里抹掉，组头就变成「完成 0/2」。
		for _, item := range items {
			key := progressKey(item.ChatID, item.MessageID)
			found := false
			for i := range task.Files {
				if progressKey(task.Files[i].ChatID, task.Files[i].MessageID) == key {
					found = true
					break
				}
			}
			if found {
				continue
			}
			// 极端情况下（老任务卡没有这一行）补一条排队中的空行，至少计数对得上组。
			task.Files = append(task.Files, FileProgress{
				TaskID:    taskID,
				ChatID:    item.ChatID,
				MessageID: item.MessageID,
				Name:      item.OriginalName,
				Status:    StatusPending,
			})
		}
		task.cancel = cancel
		task.resumes = resumes
		task.Resumed = task.Resumed || resumeBytes > 0
		task.ResumeBytes = resumeBytes
		// 断点扫完了：用 SQLite 里的真实字节把行与增量基线再校准一次。
		// 扫不到断点的条目归零（这一轮确实要从 0 下），不能留着界面上的旧数字假装还在。
		m.applyResumeBaselineLocked(taskID, task, resumes)
		// 体积由本轮 prepare 重新累加，旧值必须先清掉，否则重试一轮就翻一倍。
		task.TotalBytes = 0
		task.lastProgress = time.Time{}
		baseline := cloneTask(task)
		m.mu.Unlock()

		m.notifyWithFile(baseline, nil)

		// 空窗期不该被算成「欠下的额度」，否则一恢复就突发。
		if limiter := m.limiter(); limiter != nil {
			limiter.Reset()
		}

		m.startRun(taskID, ctx)
	}()
	return nil
}

// PauseAll 暂停全部未结束的任务，返回暂停的数量。
func (m *Manager) PauseAll() int {
	m.mu.RLock()
	ids := make([]string, 0, len(m.order))
	for _, id := range m.order {
		if task := m.tasks[id]; task != nil &&
			(task.Status == TaskRunning || task.Status == TaskPending) {
			ids = append(ids, id)
		}
	}
	m.mu.RUnlock()

	n := 0
	for _, id := range ids {
		if err := m.Pause(id); err == nil {
			n++
		}
	}
	return n
}

// ResumeAll 继续全部已暂停的任务，返回继续的数量。
//
// 暂停了多少就该继续多少：别在循环里跳过「正在等待上一轮收尾」的任务，
// 那些任务上一刻刚被 ResumeTask 标成下载中，skip 掉就永远不会再启动。
func (m *Manager) ResumeAll() int {
	m.mu.RLock()
	ids := make([]string, 0, len(m.order))
	for _, id := range m.order {
		if task := m.tasks[id]; task != nil && task.Status == TaskPaused {
			ids = append(ids, id)
		}
	}
	m.mu.RUnlock()

	n := 0
	var failed []string
	for _, id := range ids {
		if err := m.ResumeTask(id); err != nil {
			failed = append(failed, id)
			continue
		}
		n++
	}
	// 「全部继续」只要点了就得把能继续的都继续上：偶发失败通常只是上一轮
	// 还没退干净，稍等一拍再补一次，别让用户看着一半任务还停在「已暂停」。
	if len(failed) > 0 {
		time.Sleep(150 * time.Millisecond)
		for _, id := range failed {
			if err := m.ResumeTask(id); err == nil {
				n++
			}
		}
	}
	return n
}

// Get 返回任务快照。
func (m *Manager) Get(taskID string) (Task, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	task, ok := m.tasks[taskID]
	if !ok {
		return Task{}, false
	}
	return cloneTask(task), true
}

// List 返回全部任务（按创建顺序）。
func (m *Manager) List() []Task {
	m.mu.RLock()
	defer m.mu.RUnlock()

	res := make([]Task, 0, len(m.order))
	for _, id := range m.order {
		if task, ok := m.tasks[id]; ok {
			res = append(res, cloneTask(task))
		}
	}
	return res
}

// Remove 移除一个已结束的任务。
func (m *Manager) Remove(taskID string) error {
	m.mu.Lock()

	task, ok := m.tasks[taskID]
	if !ok {
		m.mu.Unlock()
		return apperr.New(apperr.CodeNotFound, "任务不存在")
	}
	if task.Status == TaskRunning || task.Status == TaskPending {
		m.mu.Unlock()
		return apperr.New(apperr.CodeBusy, "任务仍在运行，无法移除")
	}
	paused := task.Status == TaskPaused
	items := append([]ItemSpec(nil), task.Items...)
	delete(m.tasks, taskID)
	delete(m.snapshotDownloaded, taskID)
	delete(m.fileSpeed, taskID)
	for i, id := range m.order {
		if id == taskID {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	m.mu.Unlock()

	// 「已暂停」的卡背后就是磁盘上的断点：删卡顺手把断点一起清掉，
	// 否则重开客户端它又会以「已暂停」的样子长回来。
	if paused {
		m.discardPartialsOf(items)
	}
	return nil
}

// discardPartialsOf 删掉这些条目对应的断点记录与临时文件。
func (m *Manager) discardPartialsOf(items []ItemSpec) {
	if m.partials == nil || len(items) == 0 {
		return
	}
	wanted := make(map[string]bool, len(items))
	for _, it := range items {
		wanted[progressKey(it.ChatID, it.MessageID)] = true
	}
	recs, err := m.partials.ListPartials(context.Background())
	if err != nil {
		return
	}
	for _, rec := range recs {
		if !wanted[progressKey(rec.ChatID, rec.MessageID)] {
			continue
		}
		_ = m.partials.DeletePartial(context.Background(), rec.ID)
		_ = os.Remove(rec.TmpPath)
	}
}

func cloneTask(task *Task) Task {
	copy := *task
	copy.Items = append([]ItemSpec(nil), task.Items...)
	copy.Files = append([]FileProgress(nil), task.Files...)
	if len(task.resumes) > 0 {
		copy.resumes = make(map[string]*PartialRecord, len(task.resumes))
		for k, v := range task.resumes {
			copy.resumes[k] = v
		}
	}
	copy.cancel = nil
	return copy
}

// MediaResolver 是基于 Telegram 客户端的媒体解析器实现。
//
// 放在 download 包里是为了让 download 只依赖 Resolver 接口，
// 而实际的 Telegram 调用由 telegram 层通过回调注入。
type MediaResolver struct {
	// Resolve 是实际的解析函数。
	Resolve func(ctx context.Context, chatID int64, messageID int) (*tmedia.Media, error)
	// ResolveDoc 返回消息的内容标识（文档 ID / 照片 ID），可为 nil。
	ResolveDoc func(ctx context.Context, chatID int64, messageID int) (int64, error)
}

// ResolveMedia 实现 Resolver 接口。
func (r *MediaResolver) ResolveMedia(ctx context.Context, chatID int64, messageID int) (*tmedia.Media, error) {
	if r == nil || r.Resolve == nil {
		return nil, apperr.New(apperr.CodeUnknown, "媒体解析器未配置")
	}
	return r.Resolve(ctx, chatID, messageID)
}

// ResolveDocID 实现 DocIDResolver 接口（秒传用）。
func (r *MediaResolver) ResolveDocID(ctx context.Context, chatID int64, messageID int) (int64, error) {
	if r == nil || r.ResolveDoc == nil {
		return 0, apperr.New(apperr.CodeUnknown, "内容标识解析器未配置")
	}
	return r.ResolveDoc(ctx, chatID, messageID)
}

// 编译期断言。
var _ Resolver = (*MediaResolver)(nil)

// ExtractMediaFromMessage 从消息中提取媒体信息。
//
// 直接使用 tdl core/tmedia 的解析逻辑，保证与 tdl 的文件名/大小判定完全一致。
func ExtractMediaFromMessage(m *tg.Message) (*tmedia.Media, bool) {
	return tmedia.GetMedia(m)
}

// DescribeSize 把字节数格式化为可读文本。
func DescribeSize(size int64) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	div, exp := int64(unit), 0
	for n := size / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(size)/float64(div), "KMGTPE"[exp])
}

// TrimTmpExt 去掉 .tmp 扩展名。
func TrimTmpExt(name string) string {
	return strings.TrimSuffix(name, TempExt)
}

// 编译期断言：确保依赖的 tdl 接口未漂移。
var (
	_ = errors.Is
	_ = downloader.MaxPartSize
)
