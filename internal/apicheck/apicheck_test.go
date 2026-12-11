package apicheck_test

import (
	"testing"

	"github.com/iyear/tdl/core/downloader"
)

// TestMaxPartSize 锁定分片大小常量。
// 上游若调整分片策略，这里会失败，提示同步检查 GUI 端的进度换算逻辑。
func TestMaxPartSize(t *testing.T) {
	if downloader.MaxPartSize != 1024*1024 {
		t.Fatalf("downloader.MaxPartSize = %d, want %d", downloader.MaxPartSize, 1024*1024)
	}
}
