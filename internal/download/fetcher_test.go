package download

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-faster/errors"
)

// fakeSource 用确定性字节流模拟 Telegram 分片接口。
type fakeSource struct {
	size     int64
	failAt   int64 // 命中该偏移时返回一次错误
	failed   bool
	failures int
}

func (f *fakeSource) payload(offset, limit int64) []byte {
	end := offset + limit
	if end > f.size {
		end = f.size
	}
	out := make([]byte, end-offset)
	for i := range out {
		out[i] = byte((offset+int64(i))*31 + 7)
	}
	return out
}

func (f *fakeSource) Chunk(_ context.Context, offset int64, limit int64) ([]byte, error) {
	if !f.failed && f.failAt >= 0 && offset == f.failAt {
		f.failed = true
		f.failures++
		return nil, errors.New("模拟网络中断")
	}
	return f.payload(offset, limit), nil
}

func TestFetchFileFromZero(t *testing.T) {
	const size = 3*ChunkSize + 12345
	src := &fakeSource{size: size, failAt: -1}

	f, err := os.Create(filepath.Join(t.TempDir(), "a.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var last int64
	written, err := fetchFile(context.Background(), src, f, size, 0, 4, func(n int64) {
		if n < last {
			t.Fatalf("进度回退：%d → %d", last, n)
		}
		last = n
	})
	if err != nil {
		t.Fatalf("fetchFile 失败: %v", err)
	}
	if written != size || last != size {
		t.Fatalf("written=%d last=%d, want %d", written, last, size)
	}

	got, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, src.payload(0, size)) {
		t.Fatal("落盘内容与源数据不一致")
	}
}

func TestFetchFileResumesFromOffset(t *testing.T) {
	const size = 5 * ChunkSize
	src := &fakeSource{size: size, failAt: -1}

	// 预置前两片（模拟上一次取消后留下的 .tmp）。
	start := 2 * ChunkSize
	f, err := os.Create(filepath.Join(t.TempDir(), "b.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.WriteAt(src.payload(0, start), 0); err != nil {
		t.Fatal(err)
	}

	var first int64
	written, err := fetchFile(context.Background(), src, f, size, start, 3, func(n int64) {
		if first == 0 && n > 0 {
			first = n
		}
	})
	if err != nil {
		t.Fatalf("续传失败: %v", err)
	}
	if written != size {
		t.Fatalf("written=%d, want %d", written, size)
	}
	// 第一次进度回调必须从断点开始，而不是从 0。
	if first < start {
		t.Fatalf("首个进度 %d 小于断点 %d，说明没有真正续传", first, start)
	}

	got, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, src.payload(0, size)) {
		t.Fatal("续传后的文件内容被破坏")
	}
}

func TestFetchFileReportsContiguousPrefixOnError(t *testing.T) {
	const size = 6 * ChunkSize
	// 在第 5 个分片（索引 4）处失败，前面的分片应已完成。
	src := &fakeSource{size: size, failAt: 4 * ChunkSize}

	f, err := os.Create(filepath.Join(t.TempDir(), "c.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	written, err := fetchFile(context.Background(), src, f, size, 0, 2, nil)
	if err == nil {
		t.Fatal("期望返回错误")
	}
	if written >= size {
		t.Fatalf("失败时不应报告全部完成：written=%d", written)
	}
	if written%ChunkSize != 0 {
		t.Fatalf("连续前缀必须是整片：%d", written)
	}
}
