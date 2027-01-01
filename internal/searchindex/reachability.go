package searchindex

// 本文件是「客户端是否可达」的唯一判定（P2，2027-01-01）。
//
// 口径（派单原文）：卡住判定按**客户端可达时长**——断网、不可达的时间不计入退避次数。
//
// 为什么必须区分：source_channels 上的 retry_count 是「连续重探失败了几次」的阶梯，
// 阶梯决定 1h/6h/24h/72h 的退避。如果把自己这边断网也算一次失败，用户会看到
// 「明明刚断网 10 秒，这个频道就被推到了 24 小时后」，而且第 4 次之后直接停止自动重探，
// 等于把「我这里没网」记成了「这个频道不可用」——这是撒谎，也是历史遗留的隐患。
//
// 三条约束：
//  1. 只认**客户端侧**的传输失败：DNS 解析不到、连不上、无路由、拨号超时。
//     服务端错误（RPC error / INTERNAL / 5xx / 限流）照旧计入阶梯：那是真的「这个源现在取不到」。
//  2. 判定纯函数、无 IO：测试直接喂错误值。
//  3. offline 只写诊断（last_error_kind/at），**不动** retry_count、**不动** next_retry_at。
//     于是「可达时长」自然等于阶梯的计步依据：没网的那段时间一步都不算。

import (
	"errors"
	"net"
	"strings"
	"syscall"
)

// 源级错误种类（source_channels.last_error_kind 的取值，唯一来源）。
//
// 这一列在 schema 里是自由文本（无 CHECK），新增 offline 不需要迁移。
const (
	// ErrKindFlood 触发 Telegram 限流（等够时间再试，计入阶梯）。
	ErrKindFlood = "flood"
	// ErrKindNetwork 服务端/链路错误但客户端可达（计入阶梯）。
	ErrKindNetwork = "network"
	// ErrKindOffline 客户端自己不可达（断网、DNS、连不上）——**不计入阶梯**。
	ErrKindOffline = "offline"
)

// offlineMarkers 是「客户端不可达」的文案特征。
//
// 为什么要文案兜底而不是只靠类型：错误会跨 gotd / tdl / net 多层包装，
// 有些层级只保留字符串（历史实测里 tdl 的拨号失败就是这样）。
//
// 刻意**不含** "connection reset by peer" / "broken pipe"：那是「连上了又断」，
// 属于服务端/链路半路掐断，客户端本身是可达的。把它算成断网，等于替服务端洗白。
var offlineMarkers = []string{
	"network is unreachable",
	"no route to host",
	"no such host",
	"connection refused",
	"i/o timeout",
	"tls handshake timeout",
	"dial tcp",
	"dial udp",
	"server misbehaving",
	"temporary failure in name resolution",
	"getaddrinfo",
	"proxyconnect tcp",
}

// ClientUnreachable 判断错误是不是「客户端自己连不出去」。
func ClientUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) {
		// OpError 的 Op 是 dial / read / write；只有拨号阶段失败说明「根本没连上」。
		// read/write 失败可能是服务端半路掐断，那仍是客户端可达（能连上、能发出去）。
		if op.Op == "dial" {
			return true
		}
	}
	for _, target := range []error{syscall.ECONNREFUSED, syscall.ENETUNREACH, syscall.EHOSTUNREACH} {
		if errors.Is(err, target) {
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	for _, m := range offlineMarkers {
		if strings.Contains(msg, m) {
			return true
		}
	}
	return false
}

// ClassifyFetchErrorKind 把一次取页失败归到错误种类（采集与探针共用这一处映射）。
//
// 限流优先：FLOOD_WAIT 的错误里也可能带 "i/o timeout" 之类的文案，
// 但它是有明确秒数的服务端结论，不能被我方断网判定抢走。
func ClassifyFetchErrorKind(err error) string {
	if err == nil {
		return ""
	}
	var flood *ErrFloodWait
	if errors.As(err, &flood) {
		return ErrKindFlood
	}
	if ClientUnreachable(err) {
		return ErrKindOffline
	}
	return ErrKindNetwork
}

// CountsTowardBackoff 是「这次失败要不要计入退避阶梯」的唯一判据。
//
// 只有客户端不可达才不计入：其余（flood / 服务端 network）都照旧，
// 因为它们与「我这边有没有网」无关。
func CountsTowardBackoff(kind string) bool {
	return kind != ErrKindOffline
}
