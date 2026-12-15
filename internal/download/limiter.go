package download

import (
	"context"
	"sync"
	"time"
)

// rateLimiter 是全局下载限速器（令牌桶的简化版）。
//
// 思路：记录「从基准点开始一共放行了多少字节」，按 limit 算出这些字节
// 最早应该在什么时刻放行完；如果现在还没到那个时刻，就睡到那个时刻。
// 这样多个并发 worker 共享同一个速率上限，而不是每个 worker 各自限速。
type rateLimiter struct {
	mu    sync.Mutex
	limit int64 // 字节/秒，<=0 表示不限速
	base  time.Time
	bytes int64
}

// newRateLimiter 创建限速器，limit 为每秒字节数（0 表示不限）。
func newRateLimiter(limit int64) *rateLimiter {
	return &rateLimiter{limit: limit}
}

// SetLimit 更新速率上限。变更后从当前时刻重新计时，避免旧账拖慢新配置。
func (l *rateLimiter) SetLimit(limit int64) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.limit = limit
	l.base = time.Time{}
	l.bytes = 0
	l.mu.Unlock()
}

// Reset 清空已放行额度。
//
// 暂停一段时间再继续时，旧账会算出「这段时间本该下完多少」，
// 于是续传瞬间允许一波突发（实测 300 KB/s 的任务一继续就冲到 1.4 MB/s）。
// 续传前重置基准即可让恢复后的速率重新贴合限额。
func (l *rateLimiter) Reset() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.base = time.Time{}
	l.bytes = 0
	l.mu.Unlock()
}

// Wait 为刚下载的 n 字节申请放行额度，必要时阻塞到额度可用。
func (l *rateLimiter) Wait(ctx context.Context, n int) error {
	if l == nil || n <= 0 {
		return nil
	}

	l.mu.Lock()
	limit := l.limit
	if limit <= 0 {
		l.mu.Unlock()
		return nil
	}

	now := time.Now()
	if l.base.IsZero() {
		l.base = now
		l.bytes = 0
	}
	l.bytes += int64(n)

	expected := time.Duration(float64(l.bytes) / float64(limit) * float64(time.Second))
	elapsed := now.Sub(l.base)

	// 长时间空闲后额度已经「攒下太多」，重新基准化，
	// 否则空闲一分钟就能瞬间跑满一分钟的流量。
	if elapsed-expected > 2*time.Second {
		l.base = now
		l.bytes = 0
		l.mu.Unlock()
		return nil
	}
	l.mu.Unlock()

	if delay := expected - elapsed; delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// throttledSource 在取到分片后按全局限速等待，再交给写入方。
type throttledSource struct {
	src     chunkReader
	limiter *rateLimiter
}

func (s *throttledSource) Chunk(ctx context.Context, offset, limit int64) ([]byte, error) {
	data, err := s.src.Chunk(ctx, offset, limit)
	if err != nil {
		return nil, err
	}
	if err = s.limiter.Wait(ctx, len(data)); err != nil {
		return nil, err
	}
	return data, nil
}