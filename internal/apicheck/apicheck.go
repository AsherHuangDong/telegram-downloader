// Package apicheck 是对 github.com/iyear/tdl/core 公开 API 的「编译期断言哨兵」。
//
// 目的：tdl 上游一旦调整导出签名（例如 downloader.New 的返回值个数、
// dcpool.NewPool 的 size 类型、Progress 接口方法集），本包会在
// `go build` / `go vet` / `wails3 dev` 阶段直接编译失败，
// 而不是等到运行时才在业务代码里炸掉。
//
// 断言写法说明：
//   - 函数级断言使用「函数值赋给具名函数类型」，比普通调用表达式更强，
//     它同时锁定参数类型、参数个数与返回值个数。
//   - 接口级断言用「本地接口契约 ← 上游接口(nil)」，
//     校验方法集完全兼容（上游接口必须实现本地契约的全部方法）。
//   - 结构体级断言用带全部字段的复合字面量，
//     字段被改名或类型变更都会编译失败。
//
// 本包不含任何运行期逻辑，也不会被 main 直接调用；
// 它通过 main.go 的匿名导入参与每次构建。
package apicheck

import (
	"context"
	"io"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/iyear/tdl/core/dcpool"
	"github.com/iyear/tdl/core/downloader"
	"github.com/iyear/tdl/core/storage"
	"github.com/iyear/tdl/core/tclient"
	"github.com/iyear/tdl/core/tmedia"
)

// ---------------------------------------------------------------------------
// 函数级断言
// ---------------------------------------------------------------------------

var (
	// core/tclient
	// New 创建 MTProto 客户端；默认中间件（retry / recovery / flood wait）总是被追加。
	_ func(context.Context, tclient.Options) (*telegram.Client, error) = tclient.New
	// RunWithAuth 在鉴权通过后执行回调，鉴权失败返回错误。
	_ func(context.Context, *telegram.Client, func(context.Context) error) error = tclient.RunWithAuth
	// NewDefaultMiddlewares 返回默认中间件切片。
	_ func(context.Context, time.Duration) []telegram.Middleware = tclient.NewDefaultMiddlewares

	// core/dcpool
	// NewPool 的 size 是 int64，对应 tdl CLI 的 --pool-size。
	_ func(*telegram.Client, int64, ...telegram.Middleware) dcpool.Pool = dcpool.NewPool

	// core/downloader
	// New 只返回 *Downloader，不返回 error（错误通过 Progress.OnDone 汇报）。
	_ func(downloader.Options) *downloader.Downloader = downloader.New

	// core/tmedia
	// GetMedia 从消息中提取媒体元数据；非 tg.Message 或无媒体时返回 (nil, false)。
	_ func(tg.MessageClass) (*tmedia.Media, bool) = tmedia.GetMedia

	// core/storage
	// NewSession 把 KV 存储包装成 Telegram Session 存储；login=true 表示首次登录不读取旧 session。
	_ func(storage.Storage, bool) telegram.SessionStorage = storage.NewSession
)

// ---------------------------------------------------------------------------
// 接口契约断言
// ---------------------------------------------------------------------------

type poolContract interface {
	Client(ctx context.Context, dc int) *tg.Client
	Takeout(ctx context.Context, dc int) *tg.Client
	Default(ctx context.Context) *tg.Client
	Close() error
}

type progressContract interface {
	OnAdd(elem downloader.Elem)
	OnDownload(elem downloader.Elem, state downloader.ProgressState)
	OnDone(elem downloader.Elem, err error)
}

type elemContract interface {
	File() downloader.File
	To() io.WriterAt
	AsTakeout() bool
}

type fileContract interface {
	Location() tg.InputFileLocationClass
	Size() int64
	DC() int
}

type iterContract interface {
	Next(ctx context.Context) bool
	Value() downloader.Elem
	Err() error
}

type storageContract interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Set(ctx context.Context, key string, value []byte) error
	Delete(ctx context.Context, key string) error
}

var (
	_ poolContract     = dcpool.Pool(nil)
	_ progressContract = downloader.Progress(nil)
	_ elemContract     = downloader.Elem(nil)
	_ fileContract     = downloader.File(nil)
	_ iterContract     = downloader.Iter(nil)
	_ storageContract  = storage.Storage(nil)
)

// ---------------------------------------------------------------------------
// 结构体字段断言
// ---------------------------------------------------------------------------

var (
	_ = tclient.Options{
		AppID:            0,
		AppHash:          "",
		Session:          telegram.SessionStorage(nil),
		Middlewares:      []telegram.Middleware(nil),
		Proxy:            "",
		NTP:              "",
		ReconnectTimeout: time.Duration(0),
		UpdateHandler:    telegram.UpdateHandler(nil),
	}

	_ = downloader.Options{
		Pool:     dcpool.Pool(nil),
		Threads:  0,
		Iter:     downloader.Iter(nil),
		Progress: downloader.Progress(nil),
	}

	_ = downloader.ProgressState{
		Downloaded: int64(0),
		Total:      int64(0),
	}

	_ = tmedia.Media{
		InputFileLoc: tg.InputFileLocationClass(nil),
		Name:         "",
		Size:         int64(0),
		DC:           0,
		Date:         int64(0),
	}
)
