package main

import (
	"context"
	"embed"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/iyear/tdl/core/dcpool"
	"github.com/wailsapp/wails/v3/pkg/application"

	// 匿名导入编译期断言包：不引用任何符号，仅让 tdl/core 的 API 断言
	// 参与每一次构建。上游 API 一旦漂移，编译会立刻失败。
	_ "github.com/pczx/telegram-downloader/internal/apicheck"

	"github.com/pczx/telegram-downloader/internal/appcfg"
	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/boot"
	"github.com/pczx/telegram-downloader/internal/download"
	"github.com/pczx/telegram-downloader/internal/localapi"
	"github.com/pczx/telegram-downloader/internal/service"
	"github.com/pczx/telegram-downloader/internal/store"
	"github.com/pczx/telegram-downloader/internal/telegram"
	"github.com/pczx/telegram-downloader/internal/version"
)

// Wails uses Go's `embed` package to embed the frontend files into the binary.
// All files in the frontend/dist folder will be embedded into the binary and
// made available to the frontend.
//
//go:embed all:frontend/dist
var assets embed.FS

func init() {
	// 注册一个自定义事件以供绑定生成器识别。
	application.RegisterEvent[string]("time")
}

func main() { // 集中加载配置，启动即校验，失败快速退出。
	// 发布回归用的启动计时（TD_GUI_BOOT_LOG=1 才写日志，正常运行零副作用）。
	boot.Mark("main-enter")

	cfg, err := appcfg.Load()
	if err != nil {
		fatalDialog("配置加载失败", "invalid_argument", err, "")
	}
	boot.SetDir(cfg.DataDir)
	boot.Mark("config-loaded", "dataDir", cfg.DataDir, "version", version.Version)

	// 打开本地存储：session/peers 用 bbolt，历史记录用 SQLite。
	//
	// bbolt 是独占锁：追更脚本（tgsearch）跑一次搜索时也会打开同一个 kv.db。
	// 那种情况不该让客户端起不来——等它几十秒，比直接退出友好得多。
	kv, err := openKVWithRetry(cfg.SessionDir()+"/kv.db", 20*time.Second)
	if err != nil {
		fatalDialog("会话库被占用，客户端无法启动", "storage", err,
			"请先关闭正在运行的 tgsearch / 追更脚本，或在设置里换一个数据目录，然后重新打开客户端。")
	}
	defer func() { _ = kv.Close() }()

	history, err := store.OpenHistory(cfg.DatabasePath())
	if err != nil {
		fatalDialog("历史数据库打开失败", string(apperr.CodeOf(err)), err, "")
	}
	defer func() { _ = history.Close() }()
	boot.Mark("storage-open")

	// 片库索引与下载历史共用同一个 SQLite：一次迁移、一个文件、不会写冲突。
	indexStore := history.Index()

	// 领域层：Telegram 客户端与登录管理。
	tgClient := telegram.New(cfg, kv)
	loginManager := telegram.NewLoginManager(tgClient, kv)

	// 领域层：下载管理器。
	dlManager := download.NewManager(download.Options{
		Resolver: &download.MediaResolver{
			Resolve:    tgClient.ResolveMedia,
			ResolveDoc: tgClient.ResolveDocID,
		},
		History: service.NewHistoryWriter(history),
		Partial: service.NewPartialStore(history),
		PoolProvider: func() dcpool.Pool {
			return tgClient.Pool(context.Background())
		},
		Threads: cfg.Threads,
		Limit:   cfg.Limit,
	})

	// 设置服务：读已保存的设置并立即作用到下载管理器。
	settingsService := service.NewSettingsService(kv, dlManager, store.Settings{
		DownloadDir:     cfg.DownloadDir,
		Threads:         cfg.Threads,
		FileLimit:       cfg.Limit,
		SpeedLimitKBps:  0,
		SubfolderByChat: false,
	})

	// 本机只读查询接口（默认关闭）：开着时 tgsearch 直连问结果，
	// 不必复制会话库快照。开关在设置页，改完立即生效。
	localAPI := localapi.New(tgClient, cfg.DataDir, version.Version)
	localAPIService := service.NewLocalApiService(localAPI)
	settingsService.SetLocalAPI(localAPIService)
	settingsService.Reapply()
	defer localAPI.Stop()

	// 上次没下完的文件直接还原成「已暂停」的任务卡：重开客户端点一下
	// 「全部继续」就能接着下，不用再去断点列表里一个个点。
	dlManager.RestoreResumable()

	// 对话框服务需要 Wails 应用实例，构造后再注入。
	dialogService := service.NewDialogService(nil)

	// tdl 对齐新增的功能域：链接/JSON 下载、消息导出、转发上传、本地 HTTP 服务。
	sourceService := service.NewSourceService(tgClient, dlManager)
	exportService := service.NewExportService(tgClient)
	sendService := service.NewSendService(tgClient)
	serveService := service.NewServeService(tgClient)
	playerService := service.NewPlayerService(tgClient)

	// 规则触发引擎：后台盯会话里的新消息，命中条件自动入队或只记命中。
	rulesService := service.NewRulesService(history, tgClient, dlManager, func() string {
		return settingsService.Get().DownloadDir
	})

	// 治理服务：体检 / 清理 / 定时巡检。目录每次现取，设置里改了立刻生效。
	govService := service.NewGovernanceService(history, func() string {
		return settingsService.Get().DownloadDir
	})

	// 资源发现页（D2）：只读查询 search_index.db。这里只传数据目录，
	// 真正打开发生在第一次查询时——启动阶段绝不碰（更不能创建）那个库。
	//
	// 第二个参数是「按 access_hash 预热频道 peer」的实现：采集来的频道从没
	// 在会话列表里打开过，peers 缓存没有 access_hash，直接播放/下载会被
	// 服务端拒（「无法定位会话」）。预热在用户点播放/下载时由前端显式触发。
	// 在线搜索：界面里的关键词真发到 Telegram（频道搜索 + 已加入搜索两条腿，
	// 频道搜索按官方游标翻页），结果写进同一份索引库。没登录时调用会报错回来。
	resourcesService := service.NewResourcesServiceWithSearch(
		cfg.DataDir, tgClient, newResourceSearcher(tgClient))
	// 线索展开：把文本清单里的 t.me 链接取回成真实资源（剧集随之变多）。
	resourcesService.SetHintExpander(newHintExpander(tgClient))
	defer func() { _ = resourcesService.Close() }()

	app := application.New(application.Options{
		Name:        "telegram-downloader",
		Description: "Telegram 文件下载管理器",
		Services: []application.Service{
			application.NewService(service.NewLoginService(tgClient, loginManager)),
			application.NewService(service.NewChatService(tgClient)),
			application.NewService(service.NewIndexService(tgClient, indexStore)),
			application.NewService(service.NewDownloadService(dlManager, history)),
			application.NewService(service.NewBatchService(tgClient, dlManager)),
			application.NewService(service.NewHistoryService(history)),
			application.NewService(settingsService),
			application.NewService(dialogService),
			application.NewService(sourceService),
			application.NewService(exportService),
			application.NewService(sendService),
			application.NewService(serveService),
			application.NewService(playerService),
			application.NewService(rulesService),
			application.NewService(govService),
			application.NewService(resourcesService),
			application.NewService(localAPIService),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})

	dialogService.SetApp(app)

	// 下载进度事件：Go → 前端推送。
	dlManager.SetNotifier(func(task download.Task, file *download.FileProgress) {
		app.Event.Emit(service.DownloadEvent, service.DownloadPayload{
			Task: task,
			File: file,
		})
	})

	// 上传进度事件：每传完一批分片推一次，前端只刷新进度条。
	sendService.Notify = func(p telegram.UploadProgress) {
		app.Event.Emit(service.SendEvent, p)
	}

	// 规则跑完推一次：规则页据此刷新命中列表，任务页据此刷新任务。
	rulesService.Notify = func(run service.RuleRun) {
		app.Event.Emit(service.RulesEvent, run)
	}

	// 体检跑完推一次：治理页据此刷新，别的页面据此更新「可回收」提示。
	govService.Notify = func(res service.Analysis) {
		app.Event.Emit(service.GovernanceEvent, res)
	}
	// 定时巡检发现新东西才推：前端弹一条提醒。
	govService.Alert = func(alert service.GovernanceAlert) {
		app.Event.Emit(service.GovernanceAlertEvent, alert)
	}

	// 治理巡检：启动后等一会儿跑第一次，之后按设置里的间隔跑（改设置后下一轮生效）。
	go func() {
		time.Sleep(45 * time.Second)
		for {
			st := settingsService.Get()
			if st.GovernanceAutoOn() {
				_, _ = govService.RunAuto()
			}
			time.Sleep(st.GovernanceInterval())
		}
	}()

	// 规则巡检在后台上跑，页面关掉也继续追新。
	go func() {
		// 等会话恢复完成再开始扫，避免开局全是「未登录」。
		time.Sleep(25 * time.Second)
		ticker := time.NewTicker(service.RuleLoopInterval())
		defer ticker.Stop()
		for range ticker.C {
			_, _ = rulesService.RunAll()
		}
	}()

	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:  "Telegram 下载管理器",
		Width:  1280,
		Height: 800,
		Mac: application.MacWindow{
			InvisibleTitleBarHeight: 50,
			Backdrop:                application.MacBackdropTranslucent,
			TitleBar:                application.MacTitleBarHiddenInset,
		},
		BackgroundColour: application.NewRGB(14, 17, 23),
		URL:              "/",
	})

	// 每秒推送一次当前时间，供前端显示连接状态与时钟。
	go func() {
		for {
			app.Event.Emit("time", time.Now().Format(time.RFC1123))
			time.Sleep(time.Second)
		}
	}()

	// 启动后尝试恢复已有会话（非阻塞：失败时前端会引导用户登录）。
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := tgClient.Connect(ctx); err != nil {
			boot.Mark("connect-failed", "err", err)
			log.Printf("[main] 自动恢复会话失败（将引导用户登录）: %v", err)
			return
		}
		boot.Mark("connected")
	}()

	boot.Mark("app-built")
	if err = app.Run(); err != nil {
		log.Fatal(err)
	}
}

// openKVWithRetry 在超时时间内反复尝试打开 bbolt 会话库。
//
// 同一个数据目录可能正被命令行工具（追更脚本的 tgsearch）占着，
// 对方的搜索跑完就会释放锁，这里等着就行，不用让用户重开客户端。
func openKVWithRetry(path string, timeout time.Duration) (*store.KV, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		kv, err := store.OpenKV(path)
		if err == nil {
			return kv, nil
		}
		lastErr = err
		if time.Now().After(deadline) {
			return nil, lastErr
		}
		log.Printf("[main] 会话库被占用，%s 后重试…", time.Second)
		time.Sleep(time.Second)
	}
}

// fatalText 组装启动失败时给用户看的正文。
//
// 单拎成函数是为了能单测：真正的弹框要人看着，但「文案里有没有错误码、有没有怎么办、
// 有没有数据目录」这些是必须可断言的，不能靠肉眼。
func fatalText(code string, err error, hint, dir string) string {
	if code == "" {
		code = "unknown"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "错误码：%s\r\n\r\n", code)
	if err != nil {
		fmt.Fprintf(&b, "原因：%v\r\n\r\n", err)
	}
	if hint != "" {
		fmt.Fprintf(&b, "怎么办：%s\r\n\r\n", hint)
	}
	fmt.Fprintf(&b, "数据目录：%s\r\n", dir)
	return b.String()
}

// fatalDialog 在窗口起不来的致命错误上弹一个原生提示框，替代直接 log.Fatalf。
//
// 以前的写法是进程静默退出（GUI 启动时 stderr 没人看），用户只看到“双击没反应”。
// 现在至少能看到：错误码、原因、怎么办、数据目录在哪。
func fatalDialog(title, code string, err error, hint string) {
	dir := os.Getenv(appcfg.EnvDataDir)
	if dir == "" {
		dir = filepath.Join(os.Getenv("APPDATA"), "TelegramDownloader")
	}
	body := fatalText(code, err, hint, dir)

	user32 := syscall.NewLazyDLL("user32.dll")
	mb := user32.NewProc("MessageBoxW")
	t, _ := syscall.UTF16PtrFromString(title)
	m, _ := syscall.UTF16PtrFromString(body)
	const mbIconError = 0x10
	const mbOK = 0x0
	_, _, _ = mb.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), uintptr(mbIconError|mbOK))
	log.Printf("[main] %s: %s (%v)", title, code, err)
	os.Exit(1)
}
