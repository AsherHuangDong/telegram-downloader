package searchindex

// P2（2027-01-01）单测：卡住判定按「客户端可达时长」——断网/不可达不计入退避次数。
//
// 三条要守住的事实：
//  1. 客户端不可达（DNS / 连不上 / 无路由）→ retry_count 不动、next_retry_at 不动，只留 offline 诊断；
//  2. 服务端取不到（RPC error / 内部错误）→ 照旧推进 1h/6h/24h/72h 阶梯；
//  3. 混着来：可达时失败一次（阶梯到 1h），随后连续断网 N 次，阶梯仍是 1h，不是 4 档。
//
// 另有一条纯函数表测：ClassifyFetchErrorKind / ClientUnreachable / CountsTowardBackoff。

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestClientUnreachableTable(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"DNS 解析不到", &net.DNSError{Err: "no such host", Name: "api.telegram.org"}, true},
		{"拨号被拒", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, true},
		{"无路由", fmt.Errorf("read udp 1.2.3.4:443: network is unreachable"), true},
		{"拨号超时文案", errors.New("dial tcp 1.2.3.4:443: i/o timeout"), true},
		{"代理连不上", errors.New("proxyconnect tcp: dial tcp 127.0.0.1:7890: connect: connection refused"), true},
		// 服务端可达但半路断了 / 服务端报错：**不算**客户端不可达，避免把服务端问题洗成「我没网」。
		{"读阶段断流", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, false},
		{"RPC 错误", errors.New("rpc error code 500: INTERNAL"), false},
		{"flood", &ErrFloodWait{Seconds: 30}, false},
	}
	for _, c := range cases {
		if got := ClientUnreachable(c.err); got != c.want {
			t.Errorf("%s: ClientUnreachable(%v) = %v, want %v", c.name, c.err, got, c.want)
		}
	}
}

func TestClassifyFetchErrorKind(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"断网", errors.New("dial tcp: lookup api.telegram.org: no such host"), ErrKindOffline},
		{"服务端", errors.New("rpc error code 420: FLOOD_PREMIUM_WAIT"), ErrKindNetwork},
		{"限流优先", &ErrFloodWait{Seconds: 9}, ErrKindFlood},
	}
	for _, c := range cases {
		if got := ClassifyFetchErrorKind(c.err); got != c.want {
			t.Errorf("%s: ClassifyFetchErrorKind = %q, want %q", c.name, got, c.want)
		}
	}
	if ClassifyFetchErrorKind(nil) != "" {
		t.Errorf("nil 应返回空串")
	}
	if CountsTowardBackoff(ErrKindOffline) {
		t.Errorf("offline 不该计入退避")
	}
	for _, k := range []string{ErrKindFlood, ErrKindNetwork, ""} {
		if !CountsTowardBackoff(k) {
			t.Errorf("%q 应计入退避", k)
		}
	}
}

// offlineErr 造一个「客户端不可达」错误（真实链路里就是这个形状）。
func offlineErr() error {
	return fmt.Errorf("dial tcp: lookup api.telegram.org: no such host")
}

func readRetry(t *testing.T, s *Store, sourceID string) (kind string, retry int, nextRetry string) {
	t.Helper()
	if err := s.DB().QueryRowContext(context.Background(),
		`SELECT last_error_kind, retry_count, next_retry_at FROM source_channels WHERE id = ?`, sourceID).
		Scan(&kind, &retry, &nextRetry); err != nil {
		t.Fatalf("读 source_channels: %v", err)
	}
	return kind, retry, nextRetry
}

// TestP2OfflineFailureKeepsRetryLadder 连断网 4 次，阶梯一次都不许动。
//
// 断网 4 次正好等于 1h/6h/24h/72h 四档：如果照旧计数，第 4 次之后 next_retry_at 会变成空串
// （=停止自动重探），等于把「我这里没网」判成「这个频道再也取不到」。
func TestP2OfflineFailureKeepsRetryLadder(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7011)
	ctx := context.Background()

	clk := newClock()
	ff := &fakeFetcher{err: offlineErr()}
	c := NewCrawler(s, ff, clk)

	for i := 1; i <= 4; i++ {
		if _, err := c.CrawlOnce(ctx, src); err == nil {
			t.Fatalf("第 %d 次断网应返回 error", i)
		}
		kind, retry, next := readRetry(t, s, src)
		if kind != ErrKindOffline {
			t.Fatalf("第 %d 次 last_error_kind = %q, 期望 %q", i, kind, ErrKindOffline)
		}
		if retry != 0 {
			t.Fatalf("第 %d 次 retry_count = %d, 期望 0（断网不计入退避）", i, retry)
		}
		if next != "" {
			t.Fatalf("第 %d 次 next_retry_at = %q, 期望空串（从未排过退避）", i, next)
		}
	}

	// 断网也要留审计：每次一行 probe_offline，detail 里写明「未计入重探退避」。
	var audits int
	if err := s.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM maintenance_log WHERE op = 'probe_offline' AND target = ?`, src).
		Scan(&audits); err != nil {
		t.Fatalf("读维护日志: %v", err)
	}
	if audits != 4 {
		t.Errorf("probe_offline 审计行 = %d, 期望 4", audits)
	}

	// 采集阶段仍落 error（不能留在 running），但备注要说明断网未计入退避。
	cs, _, err := s.LoadCrawlState(ctx, src)
	if err != nil {
		t.Fatalf("LoadCrawlState: %v", err)
	}
	if cs.Phase != PhaseError {
		t.Errorf("phase = %q, 期望 %q", cs.Phase, PhaseError)
	}
	if !strings.Contains(cs.Note, "客户端不可达") || !strings.Contains(cs.Note, "不计入重探退避") {
		t.Errorf("note = %q, 期望同时包含「客户端不可达」与「不计入重探退避」", cs.Note)
	}

	// 网络恢复后一次成功：retry_count 仍是 0，且能正常入库。
	ff.err = nil
	ff.pages = pageMap(map[int64][]PageEntry{0: {videoPE(60, "h-01.mp4")}})
	res, err := NewCrawler(s, ff, newClock()).CrawlOnce(ctx, src)
	if err != nil {
		t.Fatalf("恢复后 CrawlOnce: %v", err)
	}
	if res.Inserted != 1 {
		t.Errorf("恢复后 Inserted = %d, 期望 1", res.Inserted)
	}
}

// TestP2ServerFailureStillAdvancesLadder 服务端取不到（不是断网）照旧推进阶梯。
func TestP2ServerFailureStillAdvancesLadder(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7012)
	ctx := context.Background()

	clk := newClock()
	ff := &fakeFetcher{err: errors.New("rpc error code 500: INTERNAL")}
	if _, err := NewCrawler(s, ff, clk).CrawlOnce(ctx, src); err == nil {
		t.Fatalf("服务端错误应返回 error")
	}
	kind, retry, next := readRetry(t, s, src)
	if kind != ErrKindNetwork {
		t.Errorf("last_error_kind = %q, 期望 %q", kind, ErrKindNetwork)
	}
	if retry != 1 {
		t.Errorf("retry_count = %d, 期望 1（服务端失败照旧计数）", retry)
	}
	if want := clk.now.Add(time.Hour).Format(time.RFC3339); next != want {
		t.Errorf("next_retry_at = %q, 期望 %q（第 1 档 1h）", next, want)
	}
}

// TestP2MixedReachabilityKeepsLadder 混着来：可达失败 1 次（阶梯 1h）后连断网 3 次，阶梯仍是 1h。
//
// 这条是派单场景的直接复现：用户网络抖一下不应该把源推到 24h 之后。
func TestP2MixedReachabilityKeepsLadder(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 7013)
	ctx := context.Background()

	clk := newClock()
	ff := &fakeFetcher{err: errors.New("rpc error code 500: INTERNAL")}
	if _, err := NewCrawler(s, ff, clk).CrawlOnce(ctx, src); err == nil {
		t.Fatalf("服务端错误应返回 error")
	}
	_, retry, firstNext := readRetry(t, s, src)
	if retry != 1 || firstNext == "" {
		t.Fatalf("首次服务端失败后 retry_count/next_retry_at = %d/%q, 期望 1/非空", retry, firstNext)
	}

	ff.err = offlineErr()
	for i := 1; i <= 3; i++ {
		// 时间往前走 10 分钟：真实场景里断网期间时间一直在流，阶梯不该被这些时间推动。
		clk.now = clk.now.Add(10 * time.Minute)
		if _, err := NewCrawler(s, ff, clk).CrawlOnce(ctx, src); err == nil {
			t.Fatalf("断网第 %d 次应返回 error", i)
		}
		kind, retry2, next2 := readRetry(t, s, src)
		if kind != ErrKindOffline {
			t.Errorf("断网第 %d 次 last_error_kind = %q, 期望 %q", i, kind, ErrKindOffline)
		}
		if retry2 != 1 {
			t.Errorf("断网第 %d 次 retry_count = %d, 期望仍是 1", i, retry2)
		}
		if next2 != firstNext {
			t.Errorf("断网第 %d 次 next_retry_at = %q, 期望不变 %q", i, next2, firstNext)
		}
	}

	// 恢复后再失败一次（服务端）才轮到第 2 档 6h。
	clk.now = clk.now.Add(time.Minute)
	ff.err = errors.New("rpc error code 500: INTERNAL")
	if _, err := NewCrawler(s, ff, clk).CrawlOnce(ctx, src); err == nil {
		t.Fatalf("恢复后服务端错误应返回 error")
	}
	_, retry3, next3 := readRetry(t, s, src)
	if retry3 != 2 {
		t.Errorf("恢复后 retry_count = %d, 期望 2", retry3)
	}
	if want := clk.now.Add(6 * time.Hour).Format(time.RFC3339); next3 != want {
		t.Errorf("恢复后 next_retry_at = %q, 期望 %q（第 2 档 6h）", next3, want)
	}
}
