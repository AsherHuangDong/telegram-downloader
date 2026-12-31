package telegram

// history_fetcher_test.go 钉住 C4 真 fetcher 的三层行为（全部离线）：
//   - 纯转换：一条带文档的消息 → PageEntry 的 DocumentID/Size/Mime/FileName/Kind/Text 都对；
//   - 纯转换：一条只有正文的清单 → HasMedia=false、Links 抽出 t.me 链接；
//   - 错误映射：CHANNEL_PRIVATE → ErrChannelPrivate、CHANNEL_INVALID → ErrChannelInvalid、
//     FLOOD_WAIT → *ErrFloodWait；邀请链接 → ErrChannelPrivate（可恢复）。
//
// 真实 RPC 路径（真的发 messages.getHistory）只能在用户机器上跑，这里不碰网络。

import (
	"context"
	"errors"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/pczx/telegram-downloader/internal/searchindex"
)

func TestC4PageEntryFillsMediaIdentity(t *testing.T) {
	m := &tg.Message{
		ID:      321,
		Date:    1767000000,
		Message: "第3集 1080p",
	}
	// gotd 的媒体是条件字段（cond flag 9），构造时要用 SetMedia，直接赋 Media 字段 GetMedia 会返回 false。
	m.SetMedia(&tg.MessageMediaDocument{
		Document: &tg.Document{
			ID:       555,
			Size:     123456,
			MimeType: "video/mp4",
			Attributes: []tg.DocumentAttributeClass{
				&tg.DocumentAttributeFilename{FileName: "修仙-3.mp4"},
				&tg.DocumentAttributeVideo{W: 1920, H: 1080},
			},
		},
	})

	entries := pageEntries([]tg.MessageClass{m})
	if len(entries) != 1 {
		t.Fatalf("应 1 条，得到 %d", len(entries))
	}
	e := entries[0]
	if e.MessageID != 321 {
		t.Fatalf("MessageID=%d", e.MessageID)
	}
	if !e.Facts.HasMedia || e.Facts.MediaKind != string(searchindex.ClassVideo) {
		t.Fatalf("媒体事实不对: %+v", e.Facts)
	}
	if e.DocumentID != 555 {
		t.Fatalf("DocumentID 应来自 tg.Document.ID，得到 %d", e.DocumentID)
	}
	if e.Size != 123456 {
		t.Fatalf("Size 应来自媒体实体，得到 %d", e.Size)
	}
	if e.Mime != "video/mp4" {
		t.Fatalf("Mime 不对: %q", e.Mime)
	}
	if e.Facts.FileName != "修仙-3.mp4" {
		t.Fatalf("FileName 应取上传原始名，得到 %q", e.Facts.FileName)
	}
	if e.Facts.Text != "第3集 1080p" {
		t.Fatalf("Text 应取 caption，得到 %q", e.Facts.Text)
	}
	if e.Date.IsZero() {
		t.Fatalf("Date 不该是零值")
	}
}

func TestC4PageEntryTextListingKeepsLinks(t *testing.T) {
	text := "本周清单：\n01.mp4 t.me/chan1/101\n02.mkv t.me/chan1/102"
	m := &tg.Message{ID: 99, Date: 1767000100, Message: text}

	entries := pageEntries([]tg.MessageClass{m})
	if len(entries) != 1 {
		t.Fatalf("应 1 条，得到 %d", len(entries))
	}
	e := entries[0]
	if e.Facts.HasMedia {
		t.Fatalf("纯文本不该被标成有媒体")
	}
	if e.DocumentID != 0 || e.Size != 0 || e.Mime != "" {
		t.Fatalf("纯文本的身份字段必须留空: doc=%d size=%d mime=%q", e.DocumentID, e.Size, e.Mime)
	}
	if len(e.Links) != 2 {
		t.Fatalf("应抽出 2 条 t.me 链接，得到 %v", e.Links)
	}
	if e.Links[0] != "https://t.me/chan1/101" && e.Links[0] != "t.me/chan1/101" {
		t.Fatalf("链接归一结果不合预期: %v", e.Links)
	}
}

func TestC4PageEntrySkipsServiceMessages(t *testing.T) {
	raw := []tg.MessageClass{
		&tg.MessageService{ID: 10, Date: 1767000000},
		&tg.Message{ID: 11, Date: 1767000001, Message: "hi"},
		&tg.MessageEmpty{ID: 12},
	}
	entries := pageEntries(raw)
	if len(entries) != 1 || entries[0].MessageID != 11 {
		t.Fatalf("应只剩真实消息 11，得到 %+v", entries)
	}
}

func TestC4MapFetchErrorUsesTypes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"private", tgerr.New(400, "CHANNEL_PRIVATE"), searchindex.ErrChannelPrivate},
		{"invalid", tgerr.New(400, "CHANNEL_INVALID"), searchindex.ErrChannelInvalid},
		{"peerInvalid", tgerr.New(400, "PEER_ID_INVALID"), searchindex.ErrChannelInvalid},
	}
	for _, c := range cases {
		got := mapFetchError(c.err)
		if !errors.Is(got, c.want) {
			t.Errorf("%s: 应映射成 %v，得到 %v", c.name, c.want, got)
		}
	}

	// FLOOD_WAIT 走类型，落成 *ErrFloodWait 且带秒数。
	got := mapFetchError(tgerr.New(420, "FLOOD_WAIT_37"))
	var flood *searchindex.ErrFloodWait
	if !errors.As(got, &flood) {
		t.Fatalf("FLOOD_WAIT 应映射成 *ErrFloodWait，得到 %v", got)
	}
	if flood.Seconds != 37 {
		t.Fatalf("FLOOD_WAIT 秒数应为 37，得到 %d", flood.Seconds)
	}

	// 普通错误原样透传（采集内核会按 StoppedError 处理，不会被误判成权限问题）。
	plain := errors.New("network down")
	if errors.Is(mapFetchError(plain), searchindex.ErrChannelPrivate) {
		t.Fatalf("普通错误不该被映射成权限错误")
	}
}

func TestC4MapPeerErrorSplitsRecoverable(t *testing.T) {
	// 邀请链接：既是 invalid（链接不合格），又是 join_required（可恢复）。
	invite := acquireErr(t, "https://t.me/+abcdefghijklmn")
	if !IsPeerJoinRequired(invite) {
		t.Fatalf("邀请链接应带 ErrPeerJoinRequired")
	}
	if got := mapPeerError(invite); !errors.Is(got, searchindex.ErrChannelPrivate) {
		t.Fatalf("邀请链接应映射成 ErrChannelPrivate（join_required），得到 %v", got)
	}

	// 网页链接：不可恢复 → invalid。
	web := acquireErr(t, "https://example.com/a/b")
	if got := mapPeerError(web); !errors.Is(got, searchindex.ErrChannelInvalid) {
		t.Fatalf("网页链接应映射成 ErrChannelInvalid，得到 %v", got)
	}
}

func TestC4SourcePeersCachesAndForgets(t *testing.T) {
	res := &fakeResolver{peer: newFakePeer()}
	acq := &PeerAcquirer{Resolver: res}
	sp := NewSourcePeers(acq, map[string]string{"src:1": "t.me/some_movie_channel"})

	ctx := context.Background()
	if _, _, err := sp.InputPeer(ctx, "src:1"); err != nil {
		t.Fatalf("首次解析失败: %v", err)
	}
	if _, _, err := sp.InputPeer(ctx, "src:1"); err != nil {
		t.Fatalf("第二次解析失败: %v", err)
	}
	if len(res.resolved) != 1 {
		t.Fatalf("同一源应只解析一次，实际 %d 次", len(res.resolved))
	}

	sp.Forget("src:1")
	if _, _, err := sp.InputPeer(ctx, "src:1"); err != nil {
		t.Fatalf("Forget 后再解析失败: %v", err)
	}
	if len(res.resolved) != 2 {
		t.Fatalf("Forget 后应重新解析，实际 %d 次", len(res.resolved))
	}

	// 没有 ref 的源必须明确报错，不能悄悄用别的源。
	if _, _, err := sp.InputPeer(ctx, "src:missing"); err == nil {
		t.Fatalf("缺 ref 的源应报错")
	}
}

// acquireErr 用假解析器跑一次 Acquire，返回错误（不碰网络）。
func acquireErr(t *testing.T, link string) error {
	t.Helper()
	acq := &PeerAcquirer{Resolver: &fakeResolver{}}
	if _, err := acq.Acquire(context.Background(), link); err != nil {
		return err
	}
	t.Fatalf("%s 本该失败", link)
	return nil
}
