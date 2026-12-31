// Package appcfg 集中管理应用配置。
//
// 设计原则：
//   - 全部配置来自环境变量，启动时集中校验、失败即快速失败；
//   - 真实密钥（AppID/AppHash 等）只出现在环境变量里，不写进代码库；
//   - 涉及用户隐私的路径（session、数据库）统一放在用户数据目录，且已被 .gitignore 排除。
//
// 这里的 AppID/AppHash 使用 Telegram Desktop 的公开应用凭证（2040 / b18441a1...），
// 与 tdl 保持一致（tdl 源码 pkg/tclient/tclient.go 的 Apps 映射）。
// 这不是私有凭证，无需用户提供，也不应提交到仓库。
package appcfg

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// 环境变量名。
const (
	EnvDataDir     = "TD_GUI_DATA_DIR"
	EnvDownloadDir = "TD_GUI_DOWNLOAD_DIR"
	EnvAppID       = "TD_GUI_APP_ID"
	EnvAppHash     = "TD_GUI_APP_HASH"
	EnvProxy       = "TD_GUI_PROXY"
	EnvThreads     = "TD_GUI_THREADS"
	EnvPoolSize    = "TD_GUI_POOL_SIZE"
	EnvLimit       = "TD_GUI_LIMIT"
)

// Telegram Desktop 公开应用凭证。
const (
	DefaultAppID   = 2040
	DefaultAppHash = "b18441a1ff607e10a989891a5462e627"
)

// Config 是应用运行期配置。
type Config struct {
	// DataDir 是应用数据根目录，session / peers / 历史数据库都放在这里。
	DataDir string
	// DownloadDir 是默认下载目录。
	DownloadDir string
	// AppID / AppHash 是 Telegram API 应用凭证。
	AppID   int
	AppHash string
	// Proxy 是可选的 SOCKS5/HTTP 代理，形如 "socks5://127.0.0.1:1080"。
	Proxy string
	// Threads 是单文件下载的并发分片数。
	Threads int
	// PoolSize 是 DC 连接池大小。
	PoolSize int64
	// Limit 是同时进行的下载文件数上限。
	Limit int
}

// SessionDir 返回 session/peers 所在的 bbolt 目录。
func (c Config) SessionDir() string { return filepath.Join(c.DataDir, "session") }

// DatabasePath 返回历史记录 SQLite 数据库路径。
func (c Config) DatabasePath() string { return filepath.Join(c.DataDir, "history.db") }

// SearchIndexPath 返回 v0.3.0「资源发现索引」的独立 SQLite 库路径（search_index.db）。
//
// 与 history.db 分开的理由：本库是采集侧的高频写库（每次采集批量写消息与资源），
// 与下载历史/治理巡检共用同一个 SQLite 文件会互相抢写锁；分开后两者可以各自演进表结构。
func (c Config) SearchIndexPath() string { return filepath.Join(c.DataDir, "search_index.db") }

// Load 从环境变量读取配置并校验。
//
// 校验失败返回明确错误，绝不静默使用非法值——错误配置会导致连接失败或数据错乱，
// 早失败比运行时诡异崩溃好排查得多。
func Load() (Config, error) {
	c := Config{
		DataDir:     os.Getenv(EnvDataDir),
		DownloadDir: os.Getenv(EnvDownloadDir),
		AppID:       DefaultAppID,
		AppHash:     DefaultAppHash,
		Proxy:       os.Getenv(EnvProxy),
		Threads:     4,
		PoolSize:    4,
		Limit:       3,
	}

	if c.DataDir == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return Config{}, fmt.Errorf("appcfg: resolve user config dir: %w", err)
		}
		c.DataDir = filepath.Join(dir, "TelegramDownloader")
	}

	if c.DownloadDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return Config{}, fmt.Errorf("appcfg: resolve home dir: %w", err)
		}
		c.DownloadDir = filepath.Join(home, "Downloads", "Telegram")
	}

	if v := os.Getenv(EnvAppID); v != "" {
		id, err := strconv.Atoi(v)
		if err != nil {
			return Config{}, fmt.Errorf("appcfg: %s must be an integer, got %q", EnvAppID, v)
		}
		if id <= 0 {
			return Config{}, fmt.Errorf("appcfg: %s must be positive, got %d", EnvAppID, id)
		}
		c.AppID = id
	}

	if v := os.Getenv(EnvAppHash); v != "" {
		c.AppHash = strings.TrimSpace(v)
	}
	if c.AppHash == "" {
		return Config{}, fmt.Errorf("appcfg: %s must not be empty", EnvAppHash)
	}

	var err error
	if c.Threads, err = envInt(EnvThreads, c.Threads, 1, 32); err != nil {
		return Config{}, err
	}
	if c.PoolSize, err = envInt64(EnvPoolSize, c.PoolSize, 1, 64); err != nil {
		return Config{}, err
	}
	if c.Limit, err = envInt(EnvLimit, c.Limit, 1, 32); err != nil {
		return Config{}, err
	}

	if err := os.MkdirAll(c.DataDir, 0o755); err != nil {
		return Config{}, fmt.Errorf("appcfg: create data dir: %w", err)
	}
	if err := os.MkdirAll(c.DownloadDir, 0o755); err != nil {
		return Config{}, fmt.Errorf("appcfg: create download dir: %w", err)
	}

	return c, nil
}

func envInt(name string, def, min, max int) (int, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("appcfg: %s must be an integer, got %q", name, v)
	}
	if n < min || n > max {
		return 0, fmt.Errorf("appcfg: %s must be within [%d,%d], got %d", name, min, max, n)
	}
	return n, nil
}

func envInt64(name string, def, min, max int64) (int64, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("appcfg: %s must be an integer, got %q", name, v)
	}
	if n < min || n > max {
		return 0, fmt.Errorf("appcfg: %s must be within [%d,%d], got %d", name, min, max, n)
	}
	return n, nil
}
