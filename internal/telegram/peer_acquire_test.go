package telegram

// peer_acquire_test.go 只测 acquirePeer 的**纯逻辑分支**：不联网、不建客户端、不读库。
// 真实网络解析（Resolve 打到 Telegram）留到 C4 用真登录态做。

import (
	"context"
	"strings"
	"testing"

	"github.com/gotd/td/constant"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
)

// fakePeer 是 peers.Peer 的测试替身（纯内存）。
type fakePeer struct {
	id        int64
	name      string
	username  string
	inputPeer tg.InputPeerClass
}

// ID 实现 peers.Peer。
func (p *fakePeer) ID() int64 { return p.id }

// TDLibPeerID 实现 peers.Peer。
func (p *fakePeer) TDLibPeerID() constant.TDLibPeerID { return 0 }

// VisibleName 实现 peers.Peer。
func (p *fakePeer) VisibleName() string { return p.name }

// Username 实现 peers.Peer。
func (p *fakePeer) Username() (string, bool) {
	if p.username == "" {
		return "", false
	}
	return p.username, true
}

// Restricted 实现 peers.Peer。
func (p *fakePeer) Restricted() ([]tg.RestrictionReason, bool) { return nil, false }

// Verified 实现 peers.Peer。
func (p *fakePeer) Verified() bool { return false }

// Scam 实现 peers.Peer。
func (p *fakePeer) Scam() bool { return false }

// Fake 实现 peers.Peer。
func (p *fakePeer) Fake() bool { return false }

// InputPeer 实现 peers.Peer。
func (p *fakePeer) InputPeer() tg.InputPeerClass { return p.inputPeer }

// Sync 实现 peers.Peer。
func (p *fakePeer) Sync(_ context.Context) error { return nil }

// Manager 实现 peers.Peer（测试里不需要）。
func (p *fakePeer) Manager() *peers.Manager { return nil }

// Report 实现 peers.Peer。
func (p *fakePeer) Report(_ context.Context, _ tg.ReportReasonClass, _ string) error { return nil }

// Photo 实现 peers.Peer。
func (p *fakePeer) Photo(_ context.Context) (*tg.Photo, bool, error) { return nil, false, nil }

// fakeResolver 记录调用并返回预设结果。
type fakeResolver struct {
	peer      peers.Peer
	err       error
	resolved  []string
	fromCalls int
}

// Resolve 实现 PeerResolver。
func (f *fakeResolver) Resolve(_ context.Context, from string) (peers.Peer, error) {
	f.resolved = append(f.resolved, from)
	if f.err != nil {
		return nil, f.err
	}
	return f.peer, nil
}

// FromInputPeer 实现 PeerResolver。
func (f *fakeResolver) FromInputPeer(_ context.Context, _ tg.InputPeerClass) (peers.Peer, error) {
	f.fromCalls++
	if f.err != nil {
		return nil, f.err
	}
	return f.peer, nil
}

// newFakePeer 造一个 channel 类型的 peer。
func newFakePeer() *fakePeer {
	return &fakePeer{
		id:        777,
		name:      "某影视频道",
		username:  "some_movie_channel",
		inputPeer: &tg.InputPeerChannel{ChannelID: 777, AccessHash: 42},
	}
}

// TestAcquirePeerRejectsInviteLinks 邀请链接必须先加入，当前阶段一律判 invalid，且不去打网络。
func TestAcquirePeerRejectsInviteLinks(t *testing.T) {
	for _, raw := range []string{
		"https://t.me/+AbCdEf123456",
		"t.me/+AbCdEf123456",
		"https://t.me/joinchat/AbCdEf123456",
	} {
		r := &fakeResolver{peer: newFakePeer()}
		a := &PeerAcquirer{Resolver: r}
		_, err := a.Acquire(context.Background(), raw)
		if err == nil {
			t.Errorf("%s: 期望报错，实际 nil", raw)
			continue
		}
		if !IsPeerInvalid(err) {
			t.Errorf("%s: 期望 ErrPeerInvalid，实际 %v", raw, err)
		}
		if IsPeerUnresolvable(err) {
			t.Errorf("%s: 不应被判成 unresolvable（会误导成「频道不存在」）", raw)
		}
		if len(r.resolved) != 0 {
			t.Errorf("%s: 邀请链接不应调用 Resolve，实际调用了 %v", raw, r.resolved)
		}
	}
}

// TestAcquirePeerRejectsBadInput 解析不出会话的输入一律 invalid。
func TestAcquirePeerRejectsBadInput(t *testing.T) {
	for _, raw := range []string{
		"",
		"   ",
		"随便一句话",
		"https://example.com/some/page",
		"not a link at all",
	} {
		r := &fakeResolver{peer: newFakePeer()}
		a := &PeerAcquirer{Resolver: r}
		_, err := a.Acquire(context.Background(), raw)
		if err == nil {
			t.Errorf("%q: 期望报错，实际 nil", raw)
			continue
		}
		if !IsPeerInvalid(err) {
			t.Errorf("%q: 期望 ErrPeerInvalid，实际 %v", raw, err)
		}
		if len(r.resolved) != 0 || r.fromCalls != 0 {
			t.Errorf("%q: 非法输入不应触网（resolved=%v fromCalls=%d）", raw, r.resolved, r.fromCalls)
		}
	}
}

// TestAcquirePeerResolveFailureIsUnresolvable 链接合格但解析不到 → unresolvable，且与 invalid 分开。
func TestAcquirePeerResolveFailureIsUnresolvable(t *testing.T) {
	r := &fakeResolver{err: context.Canceled}
	a := &PeerAcquirer{Resolver: r}
	_, err := a.Acquire(context.Background(), "https://t.me/no_such_channel_9527")
	if err == nil {
		t.Fatalf("期望报错，实际 nil")
	}
	if !IsPeerUnresolvable(err) {
		t.Errorf("期望 ErrPeerUnresolvable，实际 %v", err)
	}
	if IsPeerInvalid(err) {
		t.Errorf("不应同时被判成 invalid（两者要能区分：invalid=链接错，unresolvable=账号看不到）")
	}
	if len(r.resolved) != 1 || r.resolved[0] != "no_such_channel_9527" {
		t.Errorf("Resolve 入参 = %v, 期望 [no_such_channel_9527]", r.resolved)
	}
	if !strings.Contains(err.Error(), "no_such_channel_9527") {
		t.Errorf("错误信息应带用户名，实际 %q", err.Error())
	}
}

// TestAcquirePeerResolvesUsername 公开用户名 → peer，字段齐全。
func TestAcquirePeerResolvesUsername(t *testing.T) {
	p := newFakePeer()
	r := &fakeResolver{peer: p}
	a := &PeerAcquirer{Resolver: r}
	got, err := a.Acquire(context.Background(), "https://t.me/some_movie_channel")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if got.Peer != p {
		t.Errorf("Peer 不是解析到的那个")
	}
	if got.ChatID != 777 {
		t.Errorf("ChatID = %d, 期望 777", got.ChatID)
	}
	if got.Username != "some_movie_channel" {
		t.Errorf("Username = %q, 期望 some_movie_channel", got.Username)
	}
	if got.Title != "某影视频道" {
		t.Errorf("Title = %q, 期望 某影视频道", got.Title)
	}
	if got.PeerKind != "channel" {
		t.Errorf("PeerKind = %q, 期望 channel", got.PeerKind)
	}
	if got.InputPeer == nil {
		t.Errorf("InputPeer 为空（采集内核要用它拉历史）")
	}
	if got.Link.MessageID != 0 {
		t.Errorf("Link.MessageID = %d, 期望 0（会话链接不带消息号）", got.Link.MessageID)
	}
}

// TestAcquirePeerPrivateLinkUsesInjectedByID 私有链接必须走既有 resolvePeer 的注入包装。
func TestAcquirePeerPrivateLinkUsesInjectedByID(t *testing.T) {
	p := newFakePeer()
	r := &fakeResolver{peer: p}
	var gotID int64
	a := &PeerAcquirer{
		Resolver: r,
		ByID: func(_ context.Context, chatID int64) (tg.InputPeerClass, error) {
			gotID = chatID
			return &tg.InputPeerChannel{ChannelID: chatID, AccessHash: 7}, nil
		},
	}
	got, err := a.Acquire(context.Background(), "https://t.me/c/1234567890/42")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if gotID == 0 {
		t.Errorf("ByID 没有被调用（私有链接必须走 ID 兜底）")
	}
	if r.fromCalls != 1 {
		t.Errorf("FromInputPeer 调用次数 = %d, 期望 1", r.fromCalls)
	}
	if len(r.resolved) != 0 {
		t.Errorf("私有链接不应调用 Resolve，实际 %v", r.resolved)
	}
	if got.Link.MessageID != 42 {
		t.Errorf("Link.MessageID = %d, 期望 42", got.Link.MessageID)
	}
	if got.ChatID != 777 {
		t.Errorf("ChatID = %d, 期望 777（以 peer.ID 为准）", got.ChatID)
	}
	if got.PeerKind != "channel" {
		t.Errorf("PeerKind = %q, 期望 channel", got.PeerKind)
	}
}

// TestAcquirePeerPrivateLinkWithoutByID 没有 ID 解析器时不能假装成功。
func TestAcquirePeerPrivateLinkWithoutByID(t *testing.T) {
	a := &PeerAcquirer{Resolver: &fakeResolver{peer: newFakePeer()}}
	_, err := a.Acquire(context.Background(), "https://t.me/c/1234567890/42")
	if err == nil {
		t.Fatalf("期望报错，实际 nil")
	}
	if !IsPeerUnresolvable(err) {
		t.Errorf("期望 ErrPeerUnresolvable，实际 %v", err)
	}
}

// TestAcquirePeerNilAcquirer 未注入 resolver 时立刻失败（防止空指针打网络）。
func TestAcquirePeerNilAcquirer(t *testing.T) {
	var a *PeerAcquirer
	if _, err := a.Acquire(context.Background(), "https://t.me/some_movie_channel"); !IsPeerInvalid(err) {
		t.Errorf("nil acquirer 期望 ErrPeerInvalid，实际 %v", err)
	}
	b := &PeerAcquirer{}
	if _, err := b.Acquire(context.Background(), "https://t.me/some_movie_channel"); !IsPeerInvalid(err) {
		t.Errorf("空 resolver 期望 ErrPeerInvalid，实际 %v", err)
	}
}

// TestPeerKindOf 覆盖 InputPeer 类型到 PeerKind 的映射。
func TestPeerKindOf(t *testing.T) {
	cases := []struct {
		in   tg.InputPeerClass
		want string
	}{
		{&tg.InputPeerChannel{ChannelID: 1}, "channel"},
		{&tg.InputPeerChannelFromMessage{ChannelID: 1}, "channel"},
		{&tg.InputPeerChat{ChatID: 1}, "chat"},
		{&tg.InputPeerUser{UserID: 1}, "user"},
		{&tg.InputPeerSelf{}, "user"},
		{&tg.InputPeerEmpty{}, ""},
	}
	for _, tc := range cases {
		if got := peerKindOf(tc.in); got != tc.want {
			t.Errorf("peerKindOf(%T) = %q, 期望 %q", tc.in, got, tc.want)
		}
	}
}
