package store

import (
	"context"
	"path/filepath"
	"testing"
)

// openTestIndex 打开一个临时历史库并返回索引仓储。
func openTestIndex(t *testing.T) *Index {
	t.Helper()
	dir := t.TempDir()
	h, err := OpenHistory(filepath.Join(dir, "history.db"))
	if err != nil {
		t.Fatalf("OpenHistory: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h.Index()
}

// sampleEntries 造三条不同会话 / 类型 / 大小的索引条目。
func sampleEntries(chatID int64) []MsgEntry {
	return []MsgEntry{
		{ChatID: chatID, MessageID: 10, Date: 1000, Kind: "video", DocumentID: 1,
			Size: 300, Mime: "video/mp4", Name: "第01集.mp4", Caption: "《某剧》EP01"},
		{ChatID: chatID, MessageID: 11, Date: 2000, Kind: "photo", DocumentID: 2,
			Size: 50, Mime: "image/jpeg", Name: "封面.jpg", Caption: "封面 100%"},
		{ChatID: chatID, MessageID: 12, Date: 3000, Kind: "file", DocumentID: 3,
			Size: 800, Mime: "application/zip", Name: "合集.zip", Caption: ""},
	}
}

func TestIndexUpsertIdempotent(t *testing.T) {
	ix := openTestIndex(t)
	ctx := context.Background()

	written, added, err := ix.Upsert(ctx, 100, "频道A", "channel", sampleEntries(100))
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if written != 3 || added != 3 {
		t.Fatalf("first upsert written=%d added=%d, want 3/3", written, added)
	}

	// 同一批再写一次：不新增行，只更新元数据。
	entries := sampleEntries(100)
	entries[0].Name = "第01集-改名.mp4"
	written, added, err = ix.Upsert(ctx, 100, "频道A", "channel", entries)
	if err != nil {
		t.Fatalf("Upsert again: %v", err)
	}
	if written != 3 || added != 0 {
		t.Fatalf("second upsert written=%d added=%d, want 3/0", written, added)
	}

	stat, ok, err := ix.ChatStat(ctx, 100)
	if err != nil || !ok {
		t.Fatalf("ChatStat: ok=%v err=%v", ok, err)
	}
	if stat.Messages != 3 {
		t.Fatalf("messages = %d, want 3", stat.Messages)
	}
	if stat.Bytes != 1150 {
		t.Fatalf("bytes = %d, want 1150", stat.Bytes)
	}
	if stat.MaxMessageID != 12 || stat.MinMessageID != 10 {
		t.Fatalf("range = %d..%d, want 10..12", stat.MinMessageID, stat.MaxMessageID)
	}

	// 改名确实写进去了（upsert 会覆盖 name）。
	rows, err := ix.Search(ctx, MsgQuery{ChatID: 100, Keyword: "改名"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(rows) != 1 || rows[0].Name != "第01集-改名.mp4" {
		t.Fatalf("renamed row = %+v", rows)
	}
}

func TestIndexSearchFilters(t *testing.T) {
	ix := openTestIndex(t)
	ctx := context.Background()

	if _, _, err := ix.Upsert(ctx, 100, "频道A", "channel", sampleEntries(100)); err != nil {
		t.Fatalf("Upsert chat 100: %v", err)
	}
	if _, _, err := ix.Upsert(ctx, 200, "群组B", "group", []MsgEntry{
		{ChatID: 200, MessageID: 20, Date: 4000, Kind: "video", DocumentID: 9,
			Size: 5000, Mime: "video/mp4", Name: "第02集.mp4", Caption: "《某剧》EP02"},
	}); err != nil {
		t.Fatalf("Upsert chat 200: %v", err)
	}

	// 跨会话查询：ChatTitle 从 chat_index 关联出来。
	all, err := ix.Search(ctx, MsgQuery{})
	if err != nil {
		t.Fatalf("Search all: %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("search all = %d rows, want 4", len(all))
	}
	// 默认按时间倒序：最新的是 4000。
	if all[0].MessageID != 20 {
		t.Fatalf("first row messageId = %d, want 20", all[0].MessageID)
	}
	if all[0].ChatTitle != "群组B" {
		t.Fatalf("chat title = %q, want 群组B", all[0].ChatTitle)
	}

	// 限定会话 + 类型。
	videos, err := ix.Search(ctx, MsgQuery{ChatID: 100, Kinds: []string{"video"}})
	if err != nil {
		t.Fatalf("Search videos: %v", err)
	}
	if len(videos) != 1 || videos[0].MessageID != 10 {
		t.Fatalf("videos = %+v", videos)
	}

	// 关键词要在文件名与文案里都能命中。
	byCaption, err := ix.Search(ctx, MsgQuery{Keyword: "某剧"})
	if err != nil {
		t.Fatalf("Search caption: %v", err)
	}
	if len(byCaption) != 2 {
		t.Fatalf("caption hits = %d, want 2", len(byCaption))
	}

	// LIKE 通配符必须转义：搜 "%" 只能命中真的含 % 的那条，不能命中全部。
	pct, err := ix.Search(ctx, MsgQuery{Keyword: "%"})
	if err != nil {
		t.Fatalf("Search percent: %v", err)
	}
	if len(pct) != 1 || pct[0].Name != "封面.jpg" {
		t.Fatalf("percent hits = %+v", pct)
	}

	// 大小区间 + 大文件优先。
	big, err := ix.Search(ctx, MsgQuery{MinSize: 300, Order: "big"})
	if err != nil {
		t.Fatalf("Search big: %v", err)
	}
	if len(big) != 3 || big[0].Size != 5000 {
		t.Fatalf("big rows = %+v", big)
	}

	// 计数与分页条件一致。
	total, err := ix.CountQuery(ctx, MsgQuery{Keyword: "某剧"})
	if err != nil {
		t.Fatalf("CountQuery: %v", err)
	}
	if total != 2 {
		t.Fatalf("total = %d, want 2", total)
	}

	page, err := ix.Search(ctx, MsgQuery{Order: "new", Limit: 2, Offset: 2})
	if err != nil {
		t.Fatalf("Search page: %v", err)
	}
	if len(page) != 2 || page[0].MessageID != 11 {
		t.Fatalf("page = %+v", page)
	}

	// 类型计数。
	kinds, err := ix.KindCounts(ctx, 100)
	if err != nil {
		t.Fatalf("KindCounts: %v", err)
	}
	if kinds["video"] != 1 || kinds["photo"] != 1 || kinds["file"] != 1 {
		t.Fatalf("kinds = %+v", kinds)
	}
}

func TestIndexClearChat(t *testing.T) {
	ix := openTestIndex(t)
	ctx := context.Background()

	if _, _, err := ix.Upsert(ctx, 100, "频道A", "channel", sampleEntries(100)); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := ix.ClearChat(ctx, 100); err != nil {
		t.Fatalf("ClearChat: %v", err)
	}
	if _, ok, err := ix.ChatStat(ctx, 100); err != nil || ok {
		t.Fatalf("ChatStat after clear: ok=%v err=%v", ok, err)
	}
	rows, err := ix.Search(ctx, MsgQuery{ChatID: 100})
	if err != nil {
		t.Fatalf("Search after clear: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("rows after clear = %d, want 0", len(rows))
	}
	chats, err := ix.Chats(ctx)
	if err != nil {
		t.Fatalf("Chats: %v", err)
	}
	if len(chats) != 0 {
		t.Fatalf("chats after clear = %d, want 0", len(chats))
	}
}
