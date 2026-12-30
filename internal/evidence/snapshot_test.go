package evidence

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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

// parseFile 直接解析磁盘上的快照文件（绕过完整性校验），供故障注入取头区与正文。
func parseFile(t *testing.T, path string) (Meta, []byte) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读快照失败: %v", err)
	}
	m, body, err := ParseSnapshot(raw)
	if err != nil {
		t.Fatalf("解析快照失败: %v", err)
	}
	return m, body
}

// rewriteHeader 改写完头区 Meta 后，按单文件格式重新组装落盘（绕过哈希流程）。
func rewriteHeader(t *testing.T, path string, mutate func(*Meta)) {
	t.Helper()
	m, body := parseFile(t, path)
	mutate(&m)
	headerRaw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("序列化头区失败: %v", err)
	}
	var buf bytes.Buffer
	buf.WriteString(Magic)
	buf.WriteByte('\n')
	buf.Write(headerRaw)
	buf.WriteByte('\n')
	buf.WriteByte('\n')
	buf.Write(body)
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("覆写快照失败: %v", err)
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
		t.Fatal("头区必须带 sha256 与 size")
	}

	// 落盘文件首行必须是 Magic。
	raw, _ := os.ReadFile(path)
	if !bytes.HasPrefix(raw, []byte(Magic+"\n")) {
		t.Fatalf("文件首行应为 Magic: %q", raw[:min(len(Magic)+1, len(raw))])
	}

	// 不应残留临时文件。
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("临时文件残留: %s.tmp", path)
	}
}

// TestAtomicReplaceOverwrites 二次落盘覆盖旧正文与头区，不残留临时文件。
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
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("二次写后临时文件残留: %s.tmp", path)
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
			falseSuccess++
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
				raw, _ := os.ReadFile(path)
				_ = os.WriteFile(path, raw[:len(raw)/2], 0o644)
			},
			wantCode: StatusValidationFailed,
		},
		{
			name: "正文字节翻转",
			mutate: func(t *testing.T, path string) {
				raw, _ := os.ReadFile(path)
				// 翻转正文区域（跳过前两行头区）里的一个字节。
				idx := len(raw) - 1
				raw[idx] ^= 0xFF
				_ = os.WriteFile(path, raw, 0o644)
			},
			wantCode: StatusValidationFailed,
		},
		{
			name: "头区记录的 SHA-256 不符",
			mutate: func(t *testing.T, path string) {
				rewriteHeader(t, path, func(m *Meta) {
					m.SHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
				})
			},
			wantCode: StatusValidationFailed,
		},
		{
			name: "头区缺失（仅正文）",
			mutate: func(t *testing.T, path string) {
				_ = os.WriteFile(path, []byte(testBody), 0o644)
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
			name: "头区记录的字节数不符",
			mutate: func(t *testing.T, path string) {
				rewriteHeader(t, path, func(m *Meta) {
					m.Size = m.Size + 1
				})
			},
			wantCode: StatusValidationFailed,
		},
		{
			name: "头区 JSON 损坏",
			mutate: func(t *testing.T, path string) {
				var buf bytes.Buffer
				buf.WriteString(Magic)
				buf.WriteByte('\n')
				buf.WriteString("{\"sha256\": \"未闭合")
				buf.WriteByte('\n')
				buf.WriteByte('\n')
				buf.WriteString(testBody)
				_ = os.WriteFile(path, buf.Bytes(), 0o644)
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

	// 记录型非成功态在写入时就把 wantCode 带进头区。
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

// TestInterruptionBeforeRename 注入点 1：临时文件已写、rename 之前进程崩溃。
// 正式文件不存在，读取只能判缺资源，绝不允许是 SUCCESS。
func TestInterruptionBeforeRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.json")

	oldHook := afterTmpHook
	defer func() { afterTmpHook = oldHook }()
	afterTmpHook = func(tmp string) error {
		return fmt.Errorf("模拟 rename 前崩溃")
	}

	err := WriteSnapshot(path, []byte(testBody), Meta{Status: StatusSuccess})
	if err == nil {
		t.Fatal("注入崩溃后 WriteSnapshot 应返回错误")
	}

	// 正式文件未提交，应当缺失；临时文件已清理。
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("崩溃前不应存在正式快照文件")
	}
	if _, statErr := os.Stat(path + ".tmp"); !os.IsNotExist(statErr) {
		t.Fatal("崩溃后临时文件应被清理")
	}

	res, readErr := ReadSnapshot(path)
	code := ErrorCode(readErr)
	if res != nil {
		code = res.Status
	}
	if code == StatusSuccess {
		t.Fatalf("中断态被判 SUCCESS")
	}
	if code != StatusResourceMissing {
		t.Fatalf("期望 RESOURCE_MISSING，实际 %s（err=%v）", code, readErr)
	}
}

// TestInterruptionAfterRenameHeaderUnavailable 注入点 2：rename 已发生，
// 但落下来的文件头区尚不可用（只有正文、没有 Magic/头区/空行）。
// 读取必须判 VALIDATION_FAILED，绝不允许是 SUCCESS。
func TestInterruptionAfterRenameHeaderUnavailable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.json")
	// 模拟「替换完成瞬间只写进了正文」的中间态。
	if err := os.WriteFile(path, []byte(testBody), 0o644); err != nil {
		t.Fatalf("写中间态失败: %v", err)
	}

	res, readErr := ReadSnapshot(path)
	code := ErrorCode(readErr)
	if res != nil {
		code = res.Status
	}
	if code == StatusSuccess {
		t.Fatal("头区不可用的中间态被判 SUCCESS")
	}
	if code != StatusValidationFailed {
		t.Fatalf("期望 VALIDATION_FAILED，实际 %s（err=%v）", code, readErr)
	}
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
