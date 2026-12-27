package main

import (
	"context"
	"embed"
	"log"
	"time"

	"github.com/iyear/tdl/core/dcpool"
	"github.com/wailsapp/wails/v3/pkg/application"

	// 匿名导入编译期断言包：不引用任何符号，仅让 tdl/core 的 API 断言
	// 参与每一次构建。上游 API 一旦漂移，编译会立刻失败。
	_ "github.com/pczx/telegram-downloader/internal/apicheck"

	"github.com/pczx/telegram-downloader/internal/appcfg"
	"github.com/pczx/telegram-downloader/internal/download"
	"github.com/pczx/telegram-downloader/internal/service"
	"github.com/pczx/telegram-downloader/internal/store"
	"github.com/pczx/telegram-downloader/internal/telegram"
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

func main() {
	// 集中加载配置，启动即校验，失败快速退出。
	cfg, err := appcfg.Load()
	if err != nil {
		log.Fatalf("[main] 配置加载失败: %v", err)
	}

	// 打开本地存储：session/peers 用 bbolt，历史记录用 SQLite。
	kv, err := store.OpenKV(cfg.SessionDir() + "/kv.db")
	if err != nil {
		log.Fatalf("[main] 打开会话存储失败: %v", err)
	}
	defer func() { _ = kv.Close() }()

	history, err := store.OpenHistory(cfg.DatabasePath())
	if err != nil {
		log.Fatalf("[main] 打开历史数据库失败: %v", err)
	}
	defer func() { _ = history.Close() }()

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
			log.Printf("[main] 自动恢复会话失败（将引导用户登录）: %v", err)
		}
	}()

	if err = app.Run(); err != nil {
		log.Fatal(err)
	}
}
