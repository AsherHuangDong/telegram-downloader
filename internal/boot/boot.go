// Package boot 记录启动各阶段的时间戳，用于发布回归（冷启动耗时）与首屏自证。
//
// 只在设置了环境变量 TD_GUI_BOOT_LOG=1 时启用：产物正常运行不写任何日志文件，
// 也不需要用户去翻日志。计时起点是包初始化时刻，离进程创建最近，比从「窗口出现」
// 再往回推算更贴近用户感受的那段时间。
package boot

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	start = time.Now()
	mu    sync.Mutex
	dir   string
	lines []string
)

// Enabled 报告是否开启了启动阶段记录。
func Enabled() bool { return os.Getenv("TD_GUI_BOOT_LOG") == "1" }

// SetDir 指定日志落盘目录（一般是数据目录）。必须在第一次 Mark 之前调用。
func SetDir(d string) {
	mu.Lock()
	defer mu.Unlock()
	dir = d
}

// Mark 记录一个阶段：写一行 `t=<自进程启动的毫秒> stage=<阶段> k=v ...`。
//
// 同时保留在内存里，方便进程内自查（测试可直接用 Snapshot）。
func Mark(stage string, kv ...any) {
	if !Enabled() {
		return
	}
	ms := time.Since(start).Milliseconds()
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s t=%dms stage=%s", time.Now().Format("2006-01-02T15:04:05.000"), ms, stage)
	for i := 0; i+1 < len(kv); i += 2 {
		fmt.Fprintf(&sb, " %v=%v", kv[i], kv[i+1])
	}
	line := sb.String()

	mu.Lock()
	lines = append(lines, line)
	target := dir
	mu.Unlock()

	if target == "" {
		return
	}
	f, err := os.OpenFile(filepath.Join(target, "startup.log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = f.WriteString(line + "\n")
}

// Elapsed 返回自进程启动以来的耗时。
func Elapsed() time.Duration { return time.Since(start) }

// Snapshot 返回已记录的行（进程内自查用）。
func Snapshot() []string {
	mu.Lock()
	defer mu.Unlock()
	out := make([]string, len(lines))
	copy(out, lines)
	sort.Strings(out)
	return out
}
