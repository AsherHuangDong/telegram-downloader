package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pczx/telegram-downloader/internal/store"
)

// 启动失败弹框的正文必须自带错误码、原因、怎么办和数据目录——
// 少任何一项，用户就只能看到“双击没反应”。
func TestFatalTextHasCodeReasonHintAndDir(t *testing.T) {
	text := fatalText("storage", errors.New("timeout"), "关掉 tgsearch 再试", `C:\Data`)

	for _, want := range []string{"错误码：storage", "原因：timeout", "怎么办：关掉 tgsearch 再试", `数据目录：C:\Data`} {
		if !strings.Contains(text, want) {
			t.Fatalf("弹框正文缺少 %q：\n%s", want, text)
		}
	}
}

// 没给错误码时不能留空，要退化成 unknown，界面才有东西可显示。
func TestFatalTextDefaultsCode(t *testing.T) {
	text := fatalText("", nil, "", `C:\Data`)
	if !strings.Contains(text, "错误码：unknown") {
		t.Fatalf("空错误码未退化成 unknown：\n%s", text)
	}
	if strings.Contains(text, "原因：") {
		t.Fatalf("没有 err 时不该输出空的「原因」行：\n%s", text)
	}
}

// 会话库被占用时，openKVWithRetry 不能挂死：必须在超时后返回错误，
// 主流程拿着这个错误弹框退出（而不是像以前那样让用户看着「双击没反应」）。
//
// 同一进程里先持有一把锁，再让重试逻辑去抢，断言它按时放弃。
func TestOpenKVWithRetryGivesUpWhenLocked(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kv.db")

	held, err := store.OpenKV(path)
	if err != nil {
		t.Fatalf("准备阶段打不开：%v", err)
	}
	defer func() { _ = held.Close() }()

	done := make(chan error, 1)
	go func() {
		_, err := openKVWithRetry(path, 1200*time.Millisecond)
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("被独占时居然打开成功了")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("被独占时 openKVWithRetry 挂住了，没有在超时后返回")
	}
}
