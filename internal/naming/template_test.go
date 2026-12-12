package naming

import "testing"

func TestRenderDefaultTemplate(t *testing.T) {
	got, err := Render(DefaultTemplate, Data{
		DialogID:  -1001234567890,
		MessageID: 42,
		FileName:  "爱情公寓 第58集.mp4",
	})
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	want := "-1001234567890_42_爱情公寓 第58集.mp4"
	if got != want {
		t.Fatalf("渲染结果 = %q, 期望 %q", got, want)
	}
}

func TestRenderFunctions(t *testing.T) {
	cases := []struct {
		tpl  string
		want string
	}{
		{`{{ upper .FileName }}`, "ABC.TXT"},
		{`{{ lower "ABC" }}`, "abc"},
		{`{{ snakecase "HelloWorld Foo" }}`, "hello_world_foo"},
		{`{{ kebabcase "HelloWorldFoo" }}`, "hello-world-foo"},
		{`{{ camelcase "hello_world foo" }}`, "helloWorldFoo"},
		{`{{ repeat "ab" 3 }}`, "ababab"},
		{`{{ replace "Test" "t" "T" "e" "E" }}`, "TEsT"},
		{`{{ filenamify "a/b:c*d?.mp4" }}`, "a_b_c_d_.mp4"},
		{`{{ filenamify "abcdefgh" 4 }}`, "abcd"},
		{`{{ .FileSize }}`, "1.0 KB"},
	}
	data := Data{FileName: "abc.txt", FileSize: "1.0 KB"}
	for _, c := range cases {
		got, err := Render(c.tpl, data)
		if err != nil {
			t.Fatalf("%s 渲染失败: %v", c.tpl, err)
		}
		if got != c.want {
			t.Fatalf("%s = %q, 期望 %q", c.tpl, got, c.want)
		}
	}
}

func TestRenderEmptyFallsBackToFileName(t *testing.T) {
	got, err := Render("", Data{FileName: "a.mp4"})
	if err != nil || got != "a.mp4" {
		t.Fatalf("空模板应回退文件名，got=%q err=%v", got, err)
	}
}

func TestValidateRejectsBadTemplate(t *testing.T) {
	if err := Validate("{{ .FileName "); err == nil {
		t.Fatal("语法错误的模板应当报错")
	}
	if err := Validate(DefaultTemplate); err != nil {
		t.Fatalf("默认模板应当合法: %v", err)
	}
}

func TestDescribeSize(t *testing.T) {
	cases := map[int64]string{
		512:              "512 B",
		1024:             "1.0 KB",
		1024 * 1024:      "1.0 MB",
		1024 * 1024 * 10: "10.0 MB",
	}
	for in, want := range cases {
		if got := DescribeSize(in); got != want {
			t.Fatalf("DescribeSize(%d) = %q, 期望 %q", in, got, want)
		}
	}
}