package searchindex

// search_ingest_test.go 覆盖 Phase E 新增的「搜索页落库」路径：
// 跨频道一页、不动历史游标、重复写幂等。

import (
	"context"
	"testing"
)

// TestSearchIngestUsesPerEntryChatID 验证一页里跨频道的消息各自挂在真实频道上。
//
// 为什么这条是红线：搜索结果一页可能横跨好几个频道，如果统一用 source 的 chat_id，
// 资源会挂到错误的频道，点下载/预览就定位不到消息。
func TestSearchIngestUsesPerEntryChatID(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 8001) // 这个 source 自己的 chat_id = 8001
	ctx := context.Background()

	entries := []PageEntry{
		videoPE(101, "跨频道-a.mp4"),
		videoPE(102, "跨频道-b.mp4"),
	}
	entries[0].ChatID = 8001
	entries[1].ChatID = 8002 // 另一条腿搜到的另一个频道

	c := NewCrawler(s, nil, newClock())
	res, err := c.IngestSearchPage(ctx, src, entries)
	if err != nil {
		t.Fatalf("IngestSearchPage: %v", err)
	}
	if res.Resources != 2 {
		t.Fatalf("resources = %d, want 2", res.Resources)
	}

	got := map[int]int64{}
	rows, err := s.DB().QueryContext(ctx,
		`SELECT message_id, chat_id FROM resource_sources WHERE source_id = ?`, src)
	if err != nil {
		t.Fatalf("query resource_sources: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var mid int
		var cid int64
		if err := rows.Scan(&mid, &cid); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got[mid] = cid
	}
	if got[101] != 8001 {
		t.Fatalf("msg 101 chat_id = %d, want 8001", got[101])
	}
	if got[102] != 8002 {
		t.Fatalf("msg 102 chat_id = %d, want 8002（逐条 chat_id 没生效）", got[102])
	}
}

// TestSearchIngestKeepsHistoryCursor 验证搜索结果不会污染历史采集游标。
//
// 搜索结果按相关性排序，最大 message_id 跟「这个频道扫到哪」毫无关系；
// 一旦写进 cursor_top，下一次历史采集会以为已经扫到很高位置而漏消息。
func TestSearchIngestKeepsHistoryCursor(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 8003)
	ctx := context.Background()

	// 先跑一轮历史采集：第 1 页 3 条，next_offset=28、cursor_top=30。
	ff := &fakeFetcher{pages: pageMap(map[int64][]PageEntry{
		0: {videoPE(30, "h-03.mp4"), videoPE(29, "h-02.mp4"), videoPE(28, "h-01.mp4")},
		28: {},
	})}
	c := NewCrawler(s, ff, newClock())
	if _, err := c.CrawlOnce(ctx, src); err != nil {
		t.Fatalf("CrawlOnce: %v", err)
	}

	before := loadCursor(t, s, src)

	// 再写一页「搜索命中」，消息 ID 故意比历史里的更大（真实场景里很常见）。
	hit := videoPE(9999, "搜到的.mp4")
	hit.ChatID = 8003
	if _, err := c.IngestSearchPage(ctx, src, []PageEntry{hit}); err != nil {
		t.Fatalf("IngestSearchPage: %v", err)
	}

	after := loadCursor(t, s, src)
	if after.next != before.next {
		t.Fatalf("next_offset 被搜索改动了：%d → %d", before.next, after.next)
	}
	if after.top != before.top {
		t.Fatalf("cursor_top 被搜索改动了：%d → %d", before.top, after.top)
	}
}

// TestSearchIngestIsIdempotent 验证同一页写两次不会重复产资源。
func TestSearchIngestIsIdempotent(t *testing.T) {
	s, _ := openTemp(t)
	src := newSource(t, s, 8004)
	ctx := context.Background()
	c := NewCrawler(s, nil, newClock())

	e := videoPE(201, "重复-01.mp4")
	e.ChatID = 8004
	first, err := c.IngestSearchPage(ctx, src, []PageEntry{e})
	if err != nil {
		t.Fatalf("第一次: %v", err)
	}
	if first.Resources != 1 {
		t.Fatalf("第一次 resources = %d, want 1", first.Resources)
	}
	second, err := c.IngestSearchPage(ctx, src, []PageEntry{e})
	if err != nil {
		t.Fatalf("第二次: %v", err)
	}
	if second.Resources != 0 || second.Inserted != 0 {
		t.Fatalf("第二次 resources=%d inserted=%d, want 0/0（不幂等）",
			second.Resources, second.Inserted)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM resource_sources WHERE message_id = ? AND chat_id = ?`, 201, 8004); n != 1 {
		t.Fatalf("resource_sources 行数 = %d, want 1", n)
	}
}

type cursorSnapshot struct {
	next int64
	top  int64
}

func loadCursor(t *testing.T, s *Store, src string) cursorSnapshot {
	t.Helper()
	var snap cursorSnapshot
	if err := s.DB().QueryRow(`SELECT next_offset FROM crawl_state WHERE source_id = ?`, src).
		Scan(&snap.next); err != nil {
		t.Fatalf("读 next_offset: %v", err)
	}
	if err := s.DB().QueryRow(`SELECT cursor_top FROM source_channels WHERE id = ?`, src).
		Scan(&snap.top); err != nil {
		t.Fatalf("读 cursor_top: %v", err)
	}
	return snap
}
