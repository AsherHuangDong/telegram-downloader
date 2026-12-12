package download

import (
	"context"
	"testing"
	"time"
)

func TestRateLimiterUnlimited(t *testing.T) {
	l := newRateLimiter(0)
	start := time.Now()
	for i := 0; i < 5; i++ {
		if err := l.Wait(context.Background(), 1<<20); err != nil {
			t.Fatal(err)
		}
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("不限速时不应阻塞，实际用了 %v", elapsed)
	}
}

func TestRateLimiterThrottles(t *testing.T) {
	// 1 MiB/s，请求 2 MiB 应至少等待约 1 秒（第一片按基准放行，第二片才受限）。
	l := newRateLimiter(1 << 20)
	start := time.Now()
	for i := 0; i < 2; i++ {
		if err := l.Wait(context.Background(), 1<<20); err != nil {
			t.Fatal(err)
		}
	}
	if elapsed := time.Since(start); elapsed < 500*time.Millisecond {
		t.Fatalf("限速未生效，仅用时 %v", elapsed)
	}
}

func TestRateLimiterCancel(t *testing.T) {
	l := newRateLimiter(1) // 1 字节/秒，几乎必然阻塞
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.Wait(ctx, 100); err == nil {
		t.Fatal("取消后应返回错误")
	}
}

func TestRateLimiterRejectsSmaller(t *testing.T) {
	l := newRateLimiter(8 << 20)
	start := time.Now()
	if err := l.Wait(context.Background(), 1<<20); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
		t.Fatalf("首片不应被限速，实际 %v", elapsed)
	}
}