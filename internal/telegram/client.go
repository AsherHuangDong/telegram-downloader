// Package telegram 封装 Telegram 客户端的连接、登录与会话访问。
//
// 这一层是唯一允许直接接触 gotd / tdl core 的地方。上层（service 包）
// 只依赖本包暴露的领域语义，不感知 MTProto 细节。
//
// 职责划分：
//   - client.go：客户端生命周期（连接、鉴权状态、断开）
//   - login.go：登录流程（Desktop Session 导入 / 手机号验证码）
//   - chats.go：聊天列表分页
//   - messages.go：消息历史分页与媒体解析
package telegram

import (
	"context"
	"sync"
	"time"

	"github.com/go-faster/errors"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"

	"github.com/iyear/tdl/core/dcpool"
	"github.com/iyear/tdl/core/storage"
	"github.com/iyear/tdl/core/tclient"

	"github.com/pczx/telegram-downloader/internal/appcfg"
	"github.com/pczx/telegram-downloader/internal/apperr"
)

// Client 管理 Telegram 连接与会话。
//
// 并发模型：所有会改变连接状态的方法（Connect / Disconnect / Login）用写锁保护；
// 只读方法（Status / Pool / Peers）用读锁。底层 telegram.Client 自身是并发安全的，
// 但「连接存在与否」这一状态必须由本层统一裁决，避免出现半初始化状态。
type Client struct {
	cfg appcfg.Config
	kv  storage.Storage

	mu      sync.RWMutex
	client  *telegram.Client
	pool    dcpool.Pool
	manager *peers.Manager
	cancel  context.CancelFunc
	attempt *connectAttempt

	// authorized 记录最近一次已知鉴权状态。
	authorized bool

	// 缩略图缓存：媒体预览体积小、重复打开会话时不该反复走 RPC。
	thumbMu    sync.Mutex
	thumbCache map[string]thumbEntry

	// 头像缓存与缩略图分开存：会话列表一次翻 50 条，头像不该每条都走网络。
	avatarCache map[string]thumbEntry
}

// connectAttempt lets concurrent callers share one handshake result.
// Closing done publishes err to all waiters.
type connectAttempt struct {
	done chan struct{}
	once sync.Once
	err  error
}

func (a *connectAttempt) finish(err error) {
	a.once.Do(func() {
		a.err = err
		close(a.done)
	})
}

// New 创建客户端（尚未连接）。
func New(cfg appcfg.Config, kv storage.Storage) *Client {
	return &Client{cfg: cfg, kv: kv}
}

// Status 返回连接状态。
type Status struct {
	// Connected 是否已连接并完成握手。
	Connected bool `json:"connected"`
	// Authorized 是否已登录。
	Authorized bool `json:"authorized"`
	// UserID 已登录用户 ID，未登录为 0。
	UserID int64 `json:"userId"`
	// Username 已登录用户 username，未登录为空。
	Username string `json:"username"`
	// FirstName 已登录用户名字，未登录为空。
	FirstName string `json:"firstName"`
}

// Status 返回当前连接状态。
func (c *Client) Status(ctx context.Context) Status {
	c.mu.RLock()
	cli := c.client
	authorized := c.authorized
	c.mu.RUnlock()

	st := Status{Authorized: authorized}
	if cli == nil {
		return st
	}

	// 只有在连接建立的情况下才查询自身信息。
	// Self 会走网络，失败不致命——状态面板展示「已连接但暂时查不到用户」是可接受的。
	self, err := cli.Self(ctx)
	if err != nil {
		st.Connected = true
		return st
	}
	st.Connected = true
	st.Authorized = true
	st.UserID = self.ID
	st.Username = self.Username
	st.FirstName = self.FirstName
	c.mu.Lock()
	if c.client == cli {
		c.authorized = true
	}
	c.mu.Unlock()
	return st
}

// Connect 建立到 Telegram 的连接并恢复已有会话。
//
// 复用 tdl 的 core/tclient.New，保留其内置的 retry / recovery / floodwait 中间件，
// 这是 tdl 在生产环境验证过的稳定性配置，不自己重造。
//
// 关键实现细节：**Ping 必须在 client.Run 的回调内部调用**。
// 在 Run 之外调用时，底层 mtproto.Conn 尚未建立连接，
// 其内部对 conn 的解引用会触发 nil pointer panic（gotd/td v0.140.0
// telegram/internal/manager/conn.go:295 → mtproto/write.go:33）。
// 因此这里用一个 ready channel 把「连接已就绪」这件事显式传回调用方。
//
// 返回的 error 已经过 apperr 规范化。
func (c *Client) Connect(ctx context.Context) error {
	c.mu.Lock()
	if c.client != nil {
		attempt := c.attempt
		c.mu.Unlock()
		if attempt == nil {
			return nil
		}
		return c.waitForConnect(ctx, attempt)
	}

	// login=false 表示允许加载已存在的 session（core/storage.NewSession 的语义）。
	cli, err := tclient.New(ctx, tclient.Options{
		AppID:   c.cfg.AppID,
		AppHash: c.cfg.AppHash,
		Session: storage.NewSession(c.kv, false),
		Proxy:   c.cfg.Proxy,
	})
	if err != nil {
		c.mu.Unlock()
		return apperr.Wrap(apperr.CodeNetwork, "创建 Telegram 客户端失败", err)
	}

	// 用独立于调用方 ctx 的生命周期 ctx 管理连接：
	// 调用方的 ctx 可能只是一次 RPC 的超时窗口，而连接需要活得比单次调用久。
	connCtx, cancel := context.WithCancel(context.Background())
	attempt := &connectAttempt{done: make(chan struct{})}

	c.client = cli
	c.cancel = cancel
	c.attempt = attempt
	c.mu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				attempt.finish(apperr.Wrap(apperr.CodeNetwork, "Telegram 连接异常", errors.Errorf("%v", r)))
			}
			c.mu.Lock()
			if c.client == cli {
				c.resetLocked()
			}
			c.mu.Unlock()
		}()

		runErr := cli.Run(connCtx, func(runCtx context.Context) error {
			// 到这里连接已建立，Ping 才安全。
			if err := cli.Ping(runCtx); err != nil {
				return apperr.Wrap(apperr.CodeNetwork, "连接 Telegram 服务器失败，请检查网络或代理设置", err)
			}

			status, err := cli.Auth().Status(runCtx)
			if err != nil {
				return apperr.Wrap(apperr.CodeNetwork, "获取登录状态失败", err)
			}

			c.mu.Lock()
			if c.client == cli {
				c.authorized = status.Authorized
			}
			c.mu.Unlock()

			attempt.finish(nil)

			// 保持连接存活，直到被取消。
			<-runCtx.Done()
			return runCtx.Err()
		})
		if runErr != nil {
			attempt.finish(apperr.Wrap(apperr.CodeNetwork, "Telegram 连接已断开", runErr))
		}
	}()

	return c.waitForConnect(ctx, attempt)
}

func (c *Client) waitForConnect(ctx context.Context, attempt *connectAttempt) error {
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case <-attempt.done:
		return attempt.err
	case <-ctx.Done():
		c.disconnectAttempt(attempt)
		return apperr.Wrap(apperr.CodeNetwork, "连接 Telegram 服务器已取消", ctx.Err())
	case <-timer.C:
		c.disconnectAttempt(attempt)
		return apperr.New(apperr.CodeNetwork, "连接 Telegram 服务器超时")
	}
}

func (c *Client) disconnectAttempt(attempt *connectAttempt) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.attempt == attempt {
		c.resetLocked()
	}
}

// resetLocked 清理连接状态。调用方必须已持有写锁。
func (c *Client) resetLocked() {
	if c.attempt != nil {
		c.attempt.finish(apperr.New(apperr.CodeNetwork, "Telegram 连接已关闭"))
		c.attempt = nil
	}
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	if c.pool != nil {
		_ = c.pool.Close()
		c.pool = nil
	}
	c.client = nil
	c.manager = nil
	c.authorized = false
}

// Disconnect 断开连接并释放资源。
func (c *Client) Disconnect() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resetLocked()
}

// API 返回 tg.Client，未连接时返回 nil。
//
// 调用方必须自行处理 nil——本包内部方法在未连接时会先检查。
func (c *Client) API() *tg.Client {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.client == nil {
		return nil
	}
	return c.client.API()
}

// Pool 返回 DC 连接池，未连接时返回 nil。
func (c *Client) Pool(ctx context.Context) dcpool.Pool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.client == nil {
		return nil
	}
	if c.pool == nil {
		// 中间件与 tdl 保持一致（core/tclient.NewDefaultMiddlewares）。
		c.pool = dcpool.NewPool(c.client,
			c.cfg.PoolSize,
			tclient.NewDefaultMiddlewares(ctx, 30*time.Second)...)
	}
	return c.pool
}

// Peers 返回 peer 解析器，未连接时返回 nil。
//
// peer 缓存写入同一个 bbolt，重启后无需重新拉取 access hash。
func (c *Client) Peers(ctx context.Context) *peers.Manager {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.client == nil {
		return nil
	}
	if c.manager == nil {
		c.manager = peers.Options{Storage: storage.NewPeers(c.kv)}.Build(c.client.API())
	}
	return c.manager
}

// Self 返回当前登录用户信息。
func (c *Client) Self(ctx context.Context) (*tg.User, error) {
	cli, err := c.requireClient()
	if err != nil {
		return nil, err
	}
	self, err := cli.Self(ctx)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeNotLoggedIn, "获取当前用户信息失败", err)
	}
	return self, nil
}

// requireClient 返回已连接的客户端，否则返回规范化错误。
func (c *Client) requireClient() (*telegram.Client, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.client == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}
	return c.client, nil
}

// errors 包在部分文件中用于 Wrap，此处保留引用避免未使用告警。
var _ = errors.Is
