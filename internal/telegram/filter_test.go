package telegram

import "testing"

func TestParseMessageLink(t *testing.T) {
	cases := []struct {
		raw        string
		username   string
		internalID int64
		messageID  int
		threadID   int
		commentID  int
	}{
		{raw: "https://t.me/xck999/123", username: "xck999", messageID: 123},
		{raw: "t.me/xck999/123", username: "xck999", messageID: 123},
		{raw: "https://t.me/xck999/123?single", username: "xck999", messageID: 123},
		{raw: "https://t.me/xck999/999/123", username: "xck999", messageID: 123, threadID: 999},
		{raw: "https://t.me/c/1234567890/55", internalID: 1234567890, messageID: 55},
		{raw: "https://t.me/c/1234567890/55?thread=2", internalID: 1234567890, messageID: 55, threadID: 2},
		{raw: "https://t.me/xck999/123?comment=77", username: "xck999", messageID: 123, commentID: 77},
	}

	for _, c := range cases {
		got, err := ParseMessageLink(c.raw)
		if err != nil {
			t.Fatalf("%s 解析失败: %v", c.raw, err)
		}
		if got.Username != c.username || got.InternalID != c.internalID ||
			got.MessageID != c.messageID {
			t.Fatalf("%s = %+v, 期望 username=%s internal=%d msg=%d",
				c.raw, got, c.username, c.internalID, c.messageID)
		}
		if c.threadID != 0 && got.ThreadID != c.threadID {
			t.Fatalf("%s threadId = %d, 期望 %d", c.raw, got.ThreadID, c.threadID)
		}
		if c.commentID != 0 && got.CommentID != c.commentID {
			t.Fatalf("%s commentId = %d, 期望 %d", c.raw, got.CommentID, c.commentID)
		}
	}
}

func TestParseMessageLinkRejects(t *testing.T) {
	bad := []string{
		"",
		"https://example.com/a/1",
		"https://t.me/xck999",
		"https://t.me/c/abc/1",
	}
	for _, raw := range bad {
		if _, err := ParseMessageLink(raw); err == nil {
			t.Fatalf("%q 应当解析失败", raw)
		}
	}
}

func TestCompileFilter(t *testing.T) {
	cases := []struct {
		expr string
		env  FilterEnv
		want bool
	}{
		{expr: "true", env: FilterEnv{}, want: true},
		{expr: "false", env: FilterEnv{}, want: false},
		{expr: `Media.Size > 1000000`, env: FilterEnv{MediaSize: 2000000}, want: true},
		{expr: `Media.Size > 1000000`, env: FilterEnv{MediaSize: 10}, want: false},
		{expr: `Media.Name endsWith ".mp4"`, env: FilterEnv{MediaName: "a.MP4"}, want: false},
		{expr: `Media.Name endsWith ".mp4"`, env: FilterEnv{MediaName: "a.mp4"}, want: true},
		{expr: `Message contains "短剧"`, env: FilterEnv{Message: "黄果短剧合集"}, want: true},
		{expr: `ID > 100 && Media.Size > 1000`, env: FilterEnv{ID: 200, MediaSize: 5000}, want: true},
		{expr: `ID < 100 || Media.Size > 1000`, env: FilterEnv{ID: 200, MediaSize: 100}, want: false},
		{expr: `!(ID > 100)`, env: FilterEnv{ID: 50}, want: true},
		{expr: `(ID > 100 || ID == 1) && Media.Name contains "mp4"`,
			env: FilterEnv{ID: 1, MediaName: "x.mp4"}, want: true},
		{expr: `Date >= 1700000000`, env: FilterEnv{Date: 1700000001}, want: true},
	}

	for _, c := range cases {
		f, err := CompileFilter(c.expr)
		if err != nil {
			t.Fatalf("%s 编译失败: %v", c.expr, err)
		}
		if got := f.Match(c.env); got != c.want {
			t.Fatalf("%s 匹配 = %v, 期望 %v", c.expr, got, c.want)
		}
	}
}

func TestCompileFilterRejectsUnknownField(t *testing.T) {
	if _, err := CompileFilter(`Foo == "x"`); err == nil {
		t.Fatal("未知字段应当报错，而不是静默返回 false")
	}
	if _, err := CompileFilter(`ID >`); err == nil {
		t.Fatal("不完整的表达式应当报错")
	}
	if _, err := CompileFilter(`(ID > 1`); err == nil {
		t.Fatal("括号不闭合应当报错")
	}
}

func TestParseExportFile(t *testing.T) {
	dir := t.TempDir()

	tdlFile := dir + "/tdl.json"
	tdlBody := `{"id": 123456, "messages": [{"id": 10, "file": "a.mp4"}, {"id": 11}]}`
	if err := writeFile(tdlFile, tdlBody); err != nil {
		t.Fatal(err)
	}
	chats, err := ParseExportFile(tdlFile)
	if err != nil {
		t.Fatalf("解析 tdl 导出失败: %v", err)
	}
	if len(chats) != 1 || chats[0].ChatID != 123456 || len(chats[0].Messages) != 1 {
		t.Fatalf("解析结果不对: %+v", chats)
	}

	official := dir + "/result.json"
	officialBody := `{"id": 998877, "messages": [{"id": 5, "file": "files/x.jpg", "file_name": "x.jpg", "media_type": "photo"}]}`
	if err := writeFile(official, officialBody); err != nil {
		t.Fatal(err)
	}
	chats, err = ParseExportFile(official)
	if err != nil {
		t.Fatalf("解析官方导出失败: %v", err)
	}
	if chats[0].ChatID != 998877 || chats[0].Messages[0].File != "x.jpg" {
		t.Fatalf("官方导出解析结果不对: %+v", chats[0])
	}

	if _, err = ParseExportFile(dir + "/missing.json"); err == nil {
		t.Fatal("不存在的文件应当报错")
	}
}