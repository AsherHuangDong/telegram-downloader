package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/go-faster/errors"
	"github.com/iyear/tdl/core/storage"
)

// SettingsKey 是设置项在 bbolt 里的键。
const SettingsKey = "app.settings"

// Settings 是用户可调整的运行期设置。
//
// 这几个值都会直接改变下载行为，所以每次启动都要读出来覆盖环境变量默认值，
// 保证「界面上改过的」优先于「启动参数」。
type Settings struct {
	// DownloadDir 默认下载目录。
	DownloadDir string `json:"downloadDir"`
	// Threads 单文件并发分片数。
	Threads int `json:"threads"`
	// FileLimit 同时下载的文件数。
	FileLimit int `json:"fileLimit"`
	// SpeedLimitKBps 全局限速（KB/s），0 表示不限速。
	SpeedLimitKBps int `json:"speedLimitKBps"`
	// SubfolderByChat 是否按会话名建子目录。
	SubfolderByChat bool `json:"subfolderByChat"`
	// Template 文件名模板（对齐 tdl --template），空表示用原始文件名。
	Template string `json:"template"`
	// IncludeExts 扩展名白名单（逗号分隔，不含点）。
	IncludeExts string `json:"includeExts"`
	// ExcludeExts 扩展名黑名单（逗号分隔，不含点）。
	ExcludeExts string `json:"excludeExts"`
	// SkipSame 跳过同名同大小的已有文件（对齐 tdl --skip-same）。
	SkipSame bool `json:"skipSame"`
	// RewriteExt 按文件头 MIME 纠正扩展名（对齐 tdl --rewrite-ext）。
	RewriteExt bool `json:"rewriteExt"`
	// Dedupe 同内容只存一份（秒传）：本地已有同一个文件时不再重复下载。
	//
	// 用指针：老版本的设置文件里没有这个字段，缺失要按「开启」处理，
	// 而不是被零值悄悄关掉。
	Dedupe *bool `json:"dedupe,omitempty"`
	// GovernanceAuto 是否定时做库巡检（体检 + 提醒）。
	//
	// 同样用指针：老设置文件里没有这个字段，缺失按「开启」处理。
	GovernanceAuto *bool `json:"governanceAuto,omitempty"`
	// GovernanceIntervalHours 定时巡检间隔（小时），0 或越界按默认。
	GovernanceIntervalHours int `json:"governanceIntervalHours"`
	// LocalAPI 是否开启「本机只读查询接口」：开着时 tgsearch 直接问下载器，
	// 不必复制会话库快照。默认关闭——它要开一个本地端口，属于显式选择。
	//
	// 用指针：老版本设置文件里没有这个字段，缺失按「关闭」处理。
	LocalAPI *bool `json:"localApi,omitempty"`
}

// LocalAPIOn 返回本机只读查询接口开关的实际取值（未设置时默认关闭）。
func (s Settings) LocalAPIOn() bool {
	return s.LocalAPI != nil && *s.LocalAPI
}

// GovernanceAutoOn 返回定时巡检开关的实际取值（未设置时默认开启）。
func (s Settings) GovernanceAutoOn() bool {
	return s.GovernanceAuto == nil || *s.GovernanceAuto
}

// GovernanceInterval 返回巡检间隔，未设置时用 6 小时。
func (s Settings) GovernanceInterval() time.Duration {
	h := s.GovernanceIntervalHours
	if h <= 0 || h > 168 {
		h = 6
	}
	return time.Duration(h) * time.Hour
}

// DedupeOn 返回秒传开关的实际取值（未设置时默认开启）。
func (s Settings) DedupeOn() bool {
	return s.Dedupe == nil || *s.Dedupe
}

// SettingsStore 是设置的读写接口，便于用假实现做测试。
type SettingsStore interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Set(ctx context.Context, key string, value []byte) error
}

// LoadSettings 读取设置；没有保存过时返回 def。
func LoadSettings(ctx context.Context, s SettingsStore, def Settings) (Settings, error) {
	raw, err := s.Get(ctx, SettingsKey)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return def, nil
		}
		return def, errors.Wrap(err, "read settings")
	}

	var out Settings
	if err = json.Unmarshal(raw, &out); err != nil {
		// 数据损坏时退回默认值，不让一个坏 JSON 卡住整个应用启动。
		return def, nil
	}
	out.normalize(def)
	return out, nil
}

// SaveSettings 持久化设置。
func SaveSettings(ctx context.Context, s SettingsStore, v Settings) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return errors.Wrap(err, "marshal settings")
	}
	return s.Set(ctx, SettingsKey, raw)
}

// normalize 给缺失/越界的字段补默认值，避免旧版本设置文件把新版本带崩。
func (s *Settings) normalize(def Settings) {
	if s.DownloadDir == "" {
		s.DownloadDir = def.DownloadDir
	}
	if s.Threads <= 0 || s.Threads > 32 {
		s.Threads = def.Threads
	}
	if s.FileLimit <= 0 || s.FileLimit > 32 {
		s.FileLimit = def.FileLimit
	}
	if s.SpeedLimitKBps < 0 {
		s.SpeedLimitKBps = 0
	}
	if s.GovernanceIntervalHours <= 0 || s.GovernanceIntervalHours > 168 {
		s.GovernanceIntervalHours = 6
	}
}