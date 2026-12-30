package boot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 没开 TD_GUI_BOOT_LOG 时一行都不许写：这是给发布回归用的开关，
// 落到用户机器上多出一个日志文件就是副作用。
func TestMarkDisabledByDefault(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TD_GUI_BOOT_LOG", "")
	SetDir(dir)
	Mark("should-not-exist", "k", "v")
	if _, err := os.Stat(filepath.Join(dir, "startup.log")); !os.IsNotExist(err) {
		t.Fatalf("未开启时不该写日志，err=%v", err)
	}
	if len(Snapshot()) != 0 {
		t.Fatalf("未开启时内存里也不该留行：%v", Snapshot())
	}
}

// 开了之后：一行一个阶段，带 t=<毫秒> stage=<阶段> 和任意 k=v，且可以顺着追加。
func TestMarkWritesStageLines(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TD_GUI_BOOT_LOG", "1")
	SetDir(dir)
	time.Sleep(3 * time.Millisecond)
	Mark("main-enter")
	Mark("chats-ready", "chats", 50, "unread", 23382, "ids", "abc123")

	blob, err := os.ReadFile(filepath.Join(dir, "startup.log"))
	if err != nil {
		t.Fatalf("读日志失败：%v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(blob)), "\n")
	if len(lines) != 2 {
		t.Fatalf("应有 2 行，得到 %d 行：%s", len(lines), blob)
	}
	if !strings.Contains(lines[0], "stage=main-enter") || !strings.Contains(lines[0], "t=") {
		t.Fatalf("第一行格式不对：%s", lines[0])
	}
	for _, want := range []string{"stage=chats-ready", "chats=50", "unread=23382", "ids=abc123"} {
		if !strings.Contains(lines[1], want) {
			t.Fatalf("第二行缺 %q：%s", want, lines[1])
		}
	}
	// t 必须单调不减：冷启动总耗时就是最后一行那个数。
	if Elapsed() <= 0 {
		t.Fatal("Elapsed 应为正数")
	}
}
