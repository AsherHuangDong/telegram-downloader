package telegram

import (
	"testing"

	"github.com/gotd/td/tg"
)

func altDoc(id int64, w, h int, size int64) *tg.Document {
	return &tg.Document{
		ID:   id,
		Size: size,
		Attributes: []tg.DocumentAttributeClass{
			&tg.DocumentAttributeVideo{W: w, H: h},
		},
	}
}

func TestCollectAltDocsDedupesByResolution(t *testing.T) {
	main := altDoc(1, 1920, 1080, 9000)
	alts := []tg.DocumentClass{
		altDoc(1, 1920, 1080, 9000),  // 原画自己，应该被剔掉
		altDoc(8, 1920, 1080, 7000),  // 和原画同分辨率，也应剔掉
		altDoc(2, 1080, 1920, 5000),  // 竖屏 1080×1920
		altDoc(3, 1080, 1920, 4200),  // 同分辨率更小，应该保留它
		altDoc(4, 720, 1280, 2500),   // 竖屏 720×1280
		altDoc(5, 720, 1280, 2300),   // 同分辨率更小
		altDoc(6, 480, 854, 1200),    // 480 宽
		altDoc(7, 0, 0, 3*1024*1024), // 没有尺寸，退回体积标签
	}

	got := collectAltDocs(main, alts)
	if len(got) != 4 {
		t.Fatalf("want 4 unique qualities, got %d: %+v", len(got), got)
	}
	if got[0].Label != "1080×1920" || got[0].ID != 3 || got[0].Size != 4200 {
		t.Fatalf("largest quality should be 1080×1920 with smallest dup, got %+v", got[0])
	}
	if got[1].Label != "720×1280" || got[1].ID != 5 {
		t.Fatalf("second should be 720×1280 with smallest dup, got %+v", got[1])
	}
	if got[2].Label != "480×854" {
		t.Fatalf("third should be 480×854, got %+v", got[2])
	}
	if got[3].Label != "3.0MB" {
		t.Fatalf("unknown dims should fall back to size label, got %+v", got[3])
	}
}

func TestCollectAltDocsEmpty(t *testing.T) {
	if got := collectAltDocs(nil, nil); got != nil {
		t.Fatalf("no alts should return nil, got %+v", got)
	}
}