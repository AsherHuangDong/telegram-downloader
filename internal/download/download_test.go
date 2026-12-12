package download

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iyear/tdl/core/downloader"
	"github.com/iyear/tdl/core/tmedia"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

func TestSanitizeFileName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"普通文件名", "photo.jpg", "photo.jpg"},
		{"含非法字符", `a<b>c:d"e/f\g|h?i*j`, "a_b_c_d_e_f_g_h_i_j"},
		{"去除控制字符", "a\x00b\x01c", "a_b_c"},
		{"去掉结尾的点", "name...", "name"},
		{"去掉结尾空格", "name   ", "name"},
		{"保留中间空格", "my file.txt", "my file.txt"},
		{"保留中文", "我的 文件.mp4", "我的 文件.mp4"},
		{"空字符串", "", ""},
		{"只有空格", "   ", ""},
		{"Windows保留名", "CON", "_CON"},
		{"Windows保留名带后缀", "nul.txt", "_nul.txt"},
		{"中文Windows保留名", "COM1", "_COM1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SanitizeFileName(tt.in)
			if got != tt.want {
				t.Errorf("SanitizeFileName(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestResolveSaveName(t *testing.T) {
	tests := []struct {
		name      string
		original  string
		custom    string
		messageID int
		want      string
	}{
		{"用原始名", "photo.jpg", "", 1, "photo.jpg"},
		{"自定义名优先", "photo.jpg", "my-photo.jpg", 1, "my-photo.jpg"},
		{"自定义名补扩展名", "photo.jpg", "我的照片", 1, "我的照片.jpg"},
		{"自定义名已有扩展名", "photo.jpg", "my.png", 1, "my.png"},
		{"两者都空", "", "", 42, "file_42"},
		{"原始名非法字符", `a:b.jpg`, "", 1, "a_b.jpg"},
		{"自定义名清理", "photo.jpg", "a/b", 1, "a_b.jpg"},
		{"原��无扩展名", "photo", "", 1, "photo"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ResolveSaveName(tt.original, tt.custom, tt.messageID)
			if got != tt.want {
				t.Errorf("ResolveSaveName(%q, %q, %d) = %q, want %q",
					tt.original, tt.custom, tt.messageID, got, tt.want)
			}
		})
	}
}

func TestDescribeSize(t *testing.T) {
	tests := []struct {
		size int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1024, "1.0 KB"},
		{1536, "1.5 KB"},
		{1024 * 1024, "1.0 MB"},
		{1024 * 1024 * 1024, "1.0 GB"},
	}

	for _, tt := range tests {
		got := DescribeSize(tt.size)
		if got != tt.want {
			t.Errorf("DescribeSize(%d) = %q, want %q", tt.size, got, tt.want)
		}
	}
}

func TestUniquePath(t *testing.T) {
	dir := t.TempDir()

	// 第一次应返回原始路径。
	got := UniquePath(dir, "a.txt")
	if got != filepath.Join(dir, "a.txt") {
		t.Fatalf("UniquePath = %q, unexpected", got)
	}

	// 创建该文件后，再次请求应追加序号。
	if err := writeFile(got); err != nil {
		t.Fatal(err)
	}
	got2 := UniquePath(dir, "a.txt")
	if got2 == got {
		t.Fatalf("UniquePath returned existing path %q", got2)
	}
	if want := "a (1).txt"; baseOf(got2) != want {
		t.Errorf("UniquePath base = %q, want %q", baseOf(got2), want)
	}
}

func TestSpaceError(t *testing.T) {
	dir := `D:\downloads`

	if err := spaceError(0, 0, dir); err != nil {
		t.Fatalf("零需求不应报错，得到 %v", err)
	}
	if err := spaceError(100<<20, 1<<30, dir); err != nil {
		t.Fatalf("空间充足不应报错，得到 %v", err)
	}
	// 刚好差 64 MB 余量也应该拦下。
	err := spaceError(100<<20, 150<<20, dir)
	if err == nil {
		t.Fatal("空间不足应当报错")
	}
	if code := apperr.CodeOf(err); code != apperr.CodeIO {
		t.Fatalf("错误码 = %s, want %s", code, apperr.CodeIO)
	}
	if msg := apperr.MessageOf(err); !strings.Contains(msg, "磁盘剩余空间不足") {
		t.Fatalf("提示不友好：%q", msg)
	}
}

func TestUniquePathSkipsReservedTempFile(t *testing.T) {
	dir := t.TempDir()
	if err := writeFile(filepath.Join(dir, "report.pdf"+TempExt)); err != nil {
		t.Fatal(err)
	}

	got := UniquePath(dir, "report.pdf")
	if want := filepath.Join(dir, "report (1).pdf"); got != want {
		t.Fatalf("UniquePath = %q, want %q", got, want)
	}
}

func TestProgressUsesDownloadCallbacksAndKeepsMonotonicBytes(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "progress-*.tmp")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var updates []FileProgress
	p := NewProgress(func(fp FileProgress) {
		updates = append(updates, fp)
	})
	elem := &Elem{
		Media:     &tmedia.Media{Size: 100},
		SaveName:  "file.bin",
		Handle:    f,
		TaskID:    "task-1",
		ChatID:    22,
		MessageID: 9,
	}

	p.OnAdd(elem)
	p.OnDownload(elem, downloader.ProgressState{Downloaded: 40, Total: 100})
	p.OnDownload(elem, downloader.ProgressState{Downloaded: 30, Total: 100})
	p.OnDone(elem, nil)

	if len(updates) != 4 {
		t.Fatalf("got %d progress callbacks, want 4", len(updates))
	}
	last := updates[len(updates)-1]
	if last.ChatID != 22 || last.MessageID != 9 {
		t.Fatalf("file identity = (%d, %d), want (22, 9)", last.ChatID, last.MessageID)
	}
	if last.Status != StatusCompleted || last.Downloaded != 100 || last.Total != 100 {
		t.Fatalf("final progress = %+v, want completed 100/100", last)
	}
	if got := updates[2].Downloaded; got != 40 {
		t.Fatalf("downloaded bytes regressed to %d, want 40", got)
	}
}

func TestTrimTmpExt(t *testing.T) {
	if got := TrimTmpExt("photo.jpg.tmp"); got != "photo.jpg" {
		t.Errorf("TrimTmpExt = %q", got)
	}
	if got := TrimTmpExt("photo.jpg"); got != "photo.jpg" {
		t.Errorf("TrimTmpExt = %q", got)
	}
}
