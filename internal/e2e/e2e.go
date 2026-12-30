// Package e2e 是下载器的端到端验收夹具。
//
// 它把「链接/消息 → 解析 → 分片 → 落盘 → 校验」这条链路完整跑一遍，并把每一步的
// 事实（解析出的文件名与大小、落盘路径、字节数、SHA-256、可播放/可解码、耗时秒）
// 写成可复核的 JSON 与 Markdown。
//
// 两种来源：
//   - 沙箱（sandbox）：假消息 JSON 充当「服务端解析结果」，本地 HTTP Range 充当分片来源，
//     通过 download.Options.ChunkSource 注入。下载引擎、断点记录、.tmp→改名、校验
//     全部是仓库里真实的代码，只是不需要登录 Telegram。
//   - 真网络（real）：复用已保存的会话（kv.db 副本）登录，真实链接 → 真实分片。
package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pczx/telegram-downloader/internal/download"
)

// Case 是一条端到端用例。
//
// 沙箱用例里它同时充当「假消息」：ChatID/MessageID 由它编造，FileName/Size 由源文件
// 真实测得（不是手写常量），URL 指向本地 HTTP 源。
type Case struct {
	// ID 用例编号，例如 S1 / R1。
	ID string `json:"id"`
	// Kind sandbox / real。
	Kind string `json:"kind"`
	// Link 用户会贴进客户端的那条链接。
	Link string `json:"link"`
	// ChatID / MessageID 解析出的会话与消息定位。
	ChatID    int64  `json:"chatId"`
	MessageID int    `json:"messageId"`
	ChatName  string `json:"chatName"`
	// FileName 解析出的文件名（原样落到磁盘的名字来源）。
	FileName string `json:"fileName"`
	// MimeType 源文件的 MIME（由扩展名推定，探针不依赖它）。
	MimeType string `json:"mimeType"`
	// Bytes / SHA256 源文件的真实字节数与摘要（由源文件算出）。
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	// URL 沙箱源地址；真实用例为空。
	URL string `json:"url,omitempty"`
	// BreakAfter 沙箱断网点：首次请求只写到这里就掐断连接（0 表示不断）。
	BreakAfter int64 `json:"breakAfter,omitempty"`
	// OutageMS 掐断之后的一段时间里，该用例的所有请求都返回 503（模拟真断网）。
	OutageMS int `json:"outageMs,omitempty"`
	// Note 用例说明（中文名 / 空格 / 超长名 / 断网续传 …）。
	Note string `json:"note"`
}

// Record 是一条用例的执行证据。
type Record struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Link string `json:"link"`

	ChatID    int64  `json:"chatId"`
	MessageID int    `json:"messageId"`
	ChatName  string `json:"chatName"`

	ResolvedName  string `json:"resolvedName"`
	ResolvedBytes int64  `json:"resolvedBytes"`

	SavedPath    string `json:"savedPath"`
	SavedBytes   int64  `json:"savedBytes"`
	SavedSHA256  string `json:"savedSha256"`
	SourceSHA256 string `json:"sourceSha256"`

	// Probe 可播放/可解码的判定结果，例如 "ffprobe 时长=3.02s format=mov,mp4,m4a"。
	Probe string `json:"probe"`

	// Note 文件级备注（秒传 / 同名跳过这类「没走网络但已完成」）。
	Note string `json:"note,omitempty"`

	Status    string `json:"status"`
	ErrorCode string `json:"errorCode,omitempty"`
	Error     string `json:"error,omitempty"`

	// BreakBytes 断网时已经连续落盘的字节数（断点记录里的值，不是文件长度）。
	BreakBytes int64 `json:"breakBytes,omitempty"`
	// ResumeBytes 续传时引擎报告的起点字节数（>0 说明续传真的接上了）。
	ResumeBytes int64 `json:"resumeBytes,omitempty"`
	// Resumed 是否经历过「失败 → 续传」这一跳。
	Resumed bool `json:"resumed,omitempty"`

	Seconds float64 `json:"seconds"`
	OK      bool    `json:"ok"`
	// Fail 失败原因（人话），OK=false 时必填。
	Fail string `json:"fail,omitempty"`
}

// Report 是整轮报告。
type Report struct {
	GeneratedAt string   `json:"generatedAt"`
	Dir         string   `json:"dir"`
	Records     []Record `json:"records"`
	Sandbox     int      `json:"sandboxOK"`
	Real        int      `json:"realOK"`
	TotalOK     int      `json:"totalOK"`
	Total       int      `json:"total"`
	// Leftovers 下载目录里残留的 .tmp / .part。
	Leftovers []string `json:"leftovers"`
	// KVBefore / KVAfter 是 kv.db 的键数（可解析 = 两次都成功）。
	KVBefore int    `json:"kvBefore"`
	KVAfter  int    `json:"kvAfter"`
	KVPath   string `json:"kvPath"`
	// RealDataUnchanged 真实数据目录（原始）在整轮里键数没变。
	RealDataBefore int `json:"realDataBefore"`
	RealDataAfter  int `json:"realDataAfter"`
}

// SHA256File 算整个文件的 SHA-256。
func SHA256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// FileBytes 返回文件字节数。
func FileBytes(path string) (int64, error) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

// Probe 判定一个落盘文件「可用」：音视频要求 ffprobe 读得到 >0 的时长，
// 图片要求能被解码（尺寸 >0）。返回一句人话描述。
func Probe(ctx context.Context, path string) (string, bool) {
	if d, ok := probeFF(ctx, path); ok {
		return d, true
	}
	if d, ok := probeImage(path); ok {
		return d, true
	}
	return "既不是可解码的图片，ffprobe 也读不出时长", false
}

func probeFF(ctx context.Context, path string) (string, bool) {
	bin := os.Getenv("FFPROBE")
	if bin == "" {
		bin = "ffprobe"
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, bin,
		"-v", "error",
		"-show_entries", "format=duration,format_name",
		"-of", "json", path).Output()
	if err != nil {
		return "", false
	}
	var doc struct {
		Format struct {
			Duration string `json:"duration"`
			Name     string `json:"format_name"`
		} `json:"format"`
	}
	if json.Unmarshal(out, &doc) != nil {
		return "", false
	}
	sec, perr := strconv.ParseFloat(strings.TrimSpace(doc.Format.Duration), 64)
	if perr != nil || sec <= 0 {
		return "", false
	}
	return fmt.Sprintf("ffprobe 时长=%.2fs format=%s", sec, doc.Format.Name), true
}

func probeImage(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	cfg, format, err := image.DecodeConfig(f)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return "", false
	}
	return fmt.Sprintf("图片可解码 %s %dx%d", format, cfg.Width, cfg.Height), true
}

// ExitStatuses 表示任务已经不在跑的状态。
var exitStatuses = map[download.TaskStatus]bool{
	download.StatusCompleted: true,
	download.StatusFailed:    true,
	download.StatusCanceled:  true,
	download.StatusPaused:    true,
}

// WaitTask 等到任务进入终态（完成/失败/取消/暂停）。
//
// 不用 Notify 回调：回调是「有事件才推」，丢一帧就会让夹具永远等下去；
// 直接轮询 Get 拿的是管理器的权威快照。
func WaitTask(ctx context.Context, m *download.Manager, id string, limit time.Duration) (download.Task, bool) {
	deadline := time.Now().Add(limit)
	for {
		if t, ok := m.Get(id); ok && exitStatuses[t.Status] {
			return t, true
		}
		if time.Now().After(deadline) {
			if t, ok := m.Get(id); ok {
				return t, false
			}
			return download.Task{}, false
		}
		select {
		case <-ctx.Done():
			if t, ok := m.Get(id); ok {
				return t, false
			}
			return download.Task{}, false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// FirstFile 取任务里第一条文件进度（每条用例只下一个文件）。
func FirstFile(t download.Task) (download.FileProgress, bool) {
	if len(t.Files) == 0 {
		return download.FileProgress{}, false
	}
	return t.Files[0], true
}

// Leftovers 递归找目录下的 .tmp / .part。
func Leftovers(root string) []string {
	var out []string
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext == ".tmp" || ext == ".part" {
			out = append(out, path)
		}
		return nil
	})
	return out
}

// Verify 按「字节数一致 + SHA-256 一致 + 可播放/可解码」判定一条用例。
func Verify(ctx context.Context, rec *Record, sourcePath string) {
	if rec.SavedPath == "" {
		rec.Fail = "没有落盘路径"
		return
	}
	n, err := FileBytes(rec.SavedPath)
	if err != nil {
		rec.Fail = "落盘文件不存在：" + err.Error()
		return
	}
	rec.SavedBytes = n
	sum, err := SHA256File(rec.SavedPath)
	if err != nil {
		rec.Fail = "落盘文件读不了：" + err.Error()
		return
	}
	rec.SavedSHA256 = sum

	if sourcePath != "" {
		if srcSum, err := SHA256File(sourcePath); err == nil {
			rec.SourceSHA256 = srcSum
		}
	}

	var why []string
	if rec.SourceSHA256 != "" && rec.SavedSHA256 != rec.SourceSHA256 {
		why = append(why, "SHA-256 与源不一致")
	}
	if rec.ResolvedBytes > 0 && rec.SavedBytes != rec.ResolvedBytes {
		why = append(why, fmt.Sprintf("字节数与解析结果不一致（落盘 %d / 解析 %d）", rec.SavedBytes, rec.ResolvedBytes))
	}
	detail, ok := Probe(ctx, rec.SavedPath)
	rec.Probe = detail
	if !ok {
		why = append(why, "文件不可播放/不可解码")
	}
	if rec.Status != string(download.StatusCompleted) {
		why = append(why, "任务状态="+rec.Status)
	}
	if len(why) == 0 {
		rec.OK = true
		return
	}
	rec.Fail = strings.Join(why, "；")
}

// EnsureDir 建目录。
func EnsureDir(dir string) error {
	return os.MkdirAll(dir, 0o755)
}

// ErrTimeout 表示任务没有在预期时间内结束。
var ErrTimeout = errors.New("任务超时未结束")
