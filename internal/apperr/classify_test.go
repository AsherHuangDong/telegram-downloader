package apperr

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestMessageOfKnownErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"cancel", context.Canceled, "操作已取消"},
		{"deadline", context.DeadlineExceeded, "操作超时，请稍后重试"},
		{"flood", errors.New("rpc error code 420: FLOOD_WAIT_17"), "Telegram 限流，请等待 17 秒后重试"},
		{"disk", errors.New("write file: no space left on device"), "磁盘空间不足，请清理后重试"},
		{"perm", os.ErrPermission, "没有写入权限，请更换下载目录"},
		{"session", errors.New("rpc error code 401: AUTH_KEY_UNREGISTERED"), "登录状态已失效，请重新登录"},
		{"limit", errors.New("rpc error code 400: LIMIT_INVALID"), "分片请求被服务端拒绝，请重试"},
		{"ref", errors.New("FILE_REFERENCE_EXPIRED"), "文件下载引用已过期，已尝试重新获取"},
		{"net", errors.New("read tcp: connection reset by peer"), "网络连接异常，请检查网络后重试"},
		{"wrapped", Wrap(CodeNotFound, "任务不存在", errors.New("boom")), "任务不存在"},
	}
	for _, c := range cases {
		if got := MessageOf(c.err); got != c.want {
			t.Errorf("%s: MessageOf(%v) = %q, want %q", c.name, c.err, got, c.want)
		}
	}
}

func TestMessageOfUnknown(t *testing.T) {
	got := MessageOf(errors.New("something odd"))
	if got != "发生未知错误：something odd" {
		t.Fatalf("unexpected: %q", got)
	}
}

func TestClassifyNil(t *testing.T) {
	if Classify(nil) != nil {
		t.Fatal("Classify(nil) should be nil")
	}
}
