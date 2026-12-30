package evidence

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const testBody = `{"chatId":3925969589,"chatTitle":"测试频道","query":"第二季","total":3,"hits":[{"id":12,"text":"第二季 第 1 集"}]}`

// writeHealthy 在临时目录写一份完整可信的快照，返回路径。
func writeHealthy(t *testing.T, dir, name string, meta Meta) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := WriteSnapshot(path, []byte(testBody), meta); err != nil {
		t.Fatalf("写快照失败: %v", err)
	}
	return path
}

// readMetaFile 直接读回伴随元信息（绕过 ReadSnapshot，供故障注入改字段）。
func readMetaFile(t *testing.T, path string) Meta {
	t.Helper()
	raw, err := os.ReadFile(MetaPath(path))
	if err != nil {
		t.Fatalf("读伴随 meta 失败: %v", err)
	}
	var m Meta
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("解析伴随 meta 失败: %v", err)
	}
	return m
}

// writeMetaFile 直接覆写伴随 meta（不经过 WriteSnapshot 的哈希流程）。
func writeMetaFile(t *testing.T, path string, m Meta) {
	t.Helper()
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("序列化 meta 失败: %v", err)
	}
	if err := os.WriteFile(MetaPath(path), raw, 0o600); err != nil {
		t.Fatalf("覆写 meta 失败: %v", err)
	}
}

// TestRoundTripHealthy 完整快照：回读成功，正文与指纹一致，状态 SUCCESS。
func TestRoundTripHealthy(t *testing.T) {
	dir := t.TempDir()
	path := writeHealthy(t, dir, "result.json", Meta{Tool: "tgsearch", Status: StatusSuccess})

	res, err := ReadSnapshot(path)
	if err != nil {
		t.Fatalf("健康快照不应报错: %v", err)
	}
	if res.Status != StatusSuccess {
		t.Fatalf("状态应为 SUCCESS，实际 %s", res.Status)
	}
	if string(res.Body) != testBody {
		t.Fatalf("正文回读不一致:\n got=%s\n want=%s", res.Body, testBody)
	}
	if res.Meta.SHA256 == "" || res.Meta.Size == 0 {
		t.Fatal("伴随 meta 必须带 sha256 与 size")
	}

	// 不应残留临时文件。
	for _, p := range []string{path + ".tmp", MetaPath(path) + ".tmp"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("临时文件残留: %s", p)
		}
	}
}

// TestAtomicReplaceOverwrites 二次落盘覆盖旧正文与 meta，不残留临时文件。
func TestAtomicReplaceOverwrites(t *testing.T) {
	dir := t.TempDir()
	path := writeHealthy(t, dir, "result.json", Meta{Status: StatusSuccess})

	second := []byte(`{"chatId":1,"total":1,"hits":[]}`)
	if err := WriteSnapshot(path, second, Meta{Status: StatusPartialSuccess}); err != nil {
		t.Fatalf("二次写快照失败: %v", err)
	}
	res, err := ReadSnapshot(path)
	if err != nil {
		t.Fatalf("覆盖后回读失败: %v", err)
	}
	if string(res.Body) != string(second) {
		t.Fatalf("覆盖后正文不一致: %s", res.Body)
	}
	if res.Status != StatusPartialSuccess {
		t.Fatalf("覆盖后状态应为 PARTIAL_SUCCESS，实际 %s", res.Status)
	}
	for _, p := range []string{path + ".tmp", MetaPath(path) + ".tmp"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("二次写后临时文件残留: %s", p)
		}
	}
}

// TestHundredReadsNoCrash 连续 100 次读取同一份健康快照：无 panic、无崩溃、
// 每次都判 SUCCESS。这是验收口径之一。
func TestHundredReadsNoCrash(t *testing.T) {
	dir := t.TempDir()
	path := writeHealthy(t, dir, "result.json", Meta{Status: StatusSuccess})

	crashes := 0
	falseSuccess := 0
	for i := 0; i < 100; i++ {
		var res *Result
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					crashes++
				}
			}()
			res, err = ReadSnapshot(path)
		}()
		if crashes > 0 {
			break
		}
		if err != nil {
			t.Fatalf("第 %d 次读取报错: %v", i, err)
		}
		if res.Status != StatusSuccess {
			if res.Status != StatusSuccess {
				falseSuccess++
			}
			t.Fatalf("第 %d 次读取状态应为 SUCCESS，实际 %s", i, res.Status)
		}
		if string(res.Body) != testBody {
			t.Fatalf("第 %d 次读取正文不一致", i)
		}
	}
	if crashes != 0 {
		t.Fatalf("100 次读取发生 %d 次崩溃", crashes)
	}
	if falseSuccess != 0 {
		t.Fatalf("健康快照被误判非成功态 %d 次", falseSuccess)
	}
	t.Logf("连续 100 次读取：崩溃 0，误判 0")
}

// faultCase 是七态故障注入矩阵中的一条。
type faultCase struct {
	name     string
	mutate   func(t *testing.T, path string)
	wantCode string
}

// TestFaultInjectionNeverSuccess 对每一类损坏/异常注入故障，断言：
// 任何损坏快照都不会被判 SUCCESS；同时核对预期状态码。
//
// 故障只发生在 t.TempDir() 的临时目录里，不触碰真实 kv.db 与下载产物。
func TestFaultInjectionNeverSuccess(t *testing.T) {
	cases := []faultCase{
		{
			name: "正文截断",
			mutate: func(t *testing.T, path string) {
				body, _ := os.ReadFile(path)
				half := body[:len(body)/2]
				_ = os.WriteFile(path, half, 0o644)
			},
			wantCode: StatusValidationFailed,
		},
		{
			name: "正文字节翻转",
			mutate: func(t *testing.T, path string) {
				body, _ := os.ReadFile(path)
				body[len(body)/2] ^= 0xFF
				_ = os.WriteFile(path, body, 0o644)
			},
			wantCode: StatusValidationFailed,
		},
		{
			name: "meta 记录的 SHA-256 不符",
			mutate: func(t *testing.T, path string) {
				m := readMetaFile(t, path)
				m.SHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
				writeMetaFile(t, path, m)
			},
			wantCode: StatusValidationFailed,
		},
		{
			name: "伴随 meta 缺失",
			mutate: func(t *testing.T, path string) {
				_ = os.Remove(MetaPath(path))
			},
			wantCode: StatusValidationFailed,
		},
		{
			name: "正文空文件",
			mutate: func(t *testing.T, path string) {
				_ = os.WriteFile(path, []byte{}, 0o644)
			},
			wantCode: StatusValidationFailed,
		},
		{
			name: "meta 记录的字节数不符",
			mutate: func(t *testing.T, path string) {
				m := readMetaFile(t, path)
				m.Size = m.Size + 1
				writeMetaFile(t, path, m)
			},
			wantCode: StatusValidationFailed,
		},
		{
			name: "meta JSON 损坏",
			mutate: func(t *testing.T, path string) {
				_ = os.WriteFile(MetaPath(path), []byte("{\"sha256\": \"未闭合"), 0o600)
			},
			wantCode: StatusValidationFailed,
		},
		{
			name: "正文文件缺失",
			mutate: func(t *testing.T, path string) {
				_ = os.Remove(path)
			},
			wantCode: StatusResourceMissing,
		},
		{
			name:     "记录 PARTIAL_SUCCESS（快照兜底）",
			mutate:   func(t *testing.T, path string) {},
			wantCode: StatusPartialSuccess,
		},
		{
			name:     "记录 DATA_STALE（数据过期）",
			mutate:   func(t *testing.T, path string) {},
			wantCode: StatusDataStale,
		},
		{
			name:     "记录 RESOURCE_LOCKED",
			mutate:   func(t *testing.T, path string) {},
			wantCode: StatusResourceLocked,
		},
		{
			name:     "记录 RESOURCE_MISSING",
			mutate:   func(t *testing.T, path string) {},
			wantCode: StatusResourceMissing,
		},
		{
			name:     "记录 VALIDATION_FAILED",
			mutate:   func(t *testing.T, path string) {},
			wantCode: StatusValidationFailed,
		},
		{
			name:     "记录 UNKNOWN_ERROR",
			mutate:   func(t *testing.T, path string) {},
			wantCode: StatusUnknownError,
		},
	}

	// 记录型非成功态在写入时就把 wantCode 带进 meta。
	recorded := map[string]bool{
		StatusPartialSuccess:   true,
		StatusDataStale:        true,
		StatusResourceLocked:   true,
		StatusResourceMissing:  true,
		StatusValidationFailed: true,
		StatusUnknownError:     true,
	}

	falseSuccess := 0
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			meta := Meta{Tool: "tgsearch"}
			if recorded[c.wantCode] {
				meta.Status = c.wantCode
			}
			path := writeHealthy(t, dir, "result.json", meta)
			c.mutate(t, path)

			res, err := ReadSnapshot(path)
			code := ""
			if res != nil {
				code = res.Status
			}
			if ec := ErrorCode(err); ec != "" {
				code = ec
			}
			// 核心断言：任何损坏/异常都不许落到 SUCCESS。
			if code == StatusSuccess {
				falseSuccess++
				t.Fatalf("损坏快照被判 SUCCESS：%s", c.name)
			}
			if code != c.wantCode {
				t.Fatalf("%s：期望状态 %s，实际 %s（err=%v）", c.name, c.wantCode, code, err)
			}
		})
	}
	if falseSuccess != 0 {
		t.Fatalf("故障注入中有 %d 次被误判 SUCCESS", falseSuccess)
	}
	t.Logf("故障注入矩阵：%d 条用例，误判 SUCCESS 0 次", len(cases))
}

// TestClassifyReadErr 错误归类口径：缺文件 → MISSING，权限 → LOCKED，其余 → UNKNOWN。
func TestClassifyReadErr(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{os.ErrNotExist, StatusResourceMissing},
		{os.ErrPermission, StatusResourceLocked},
		{errors.New("some unexpected io fault"), StatusUnknownError},
	}
	for _, c := range cases {
		if got := classifyReadErr(c.err); got != c.want {
			t.Fatalf("错误 %v 应归 %s，实际 %s", c.err, c.want, got)
		}
	}
}
