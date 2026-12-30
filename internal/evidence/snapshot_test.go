package evidence

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bodyForStatus 造一份结构完整的单条搜索正文，meta.status 与头区保持一致
// （深校验会交叉比对两处状态，不一致直接判 VALIDATION_FAILED）。
func bodyForStatus(status string) []byte {
	errCode := "null"
	if status != StatusSuccess {
		errCode = `"` + status + `"`
	}
	return []byte(fmt.Sprintf(`{"chatId":3925969589,"chatTitle":"测试频道","query":"第二季",`+
		`"kind":"all","total":3,"scanned":40,"hasMore":false,`+
		`"hits":[{"id":12,"text":"第二季 第 1 集","date":1766000000,"groupedId":0,`+
		`"album":[{"id":12,"kind":"video","file":"第二季01.mp4","ext":"mp4","size":1048576,`+
		`"duration":60,"width":1280,"height":720,"text":"第二季 第 1 集"}]}],`+
		`"meta":{"readMode":"local","databaseLocked":false,"readAt":"2026-12-31T02:00:00Z",`+
		`"status":"%s","errorCode":%s}}`, status, errCode))
}

// testBody 是默认的健康正文（SUCCESS）。
var testBody = bodyForStatus(StatusSuccess)

// writeHealthy 在临时目录写一份完整可信的快照，返回路径。
// 正文里的 meta.status 会跟着头区状态一起改，保证两处自洽。
func writeHealthy(t *testing.T, dir, name string, meta Meta) string {
	t.Helper()
	status := meta.Status
	if status == "" {
		status = StatusSuccess
	}
	path := filepath.Join(dir, name)
	if err := WriteSnapshot(path, bodyForStatus(status), meta); err != nil {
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
	if string(res.Body) != string(testBody) {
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

	second := bodyForStatus(StatusPartialSuccess)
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
		if string(res.Body) != string(testBody) {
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
				_ = os.WriteFile(path, testBody, 0o644)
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
				buf.Write(testBody)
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

	err := WriteSnapshot(path, testBody, Meta{Status: StatusSuccess})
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

// deepCase 是深校验（正文结构 / 计数口径）的一条用例。
type deepCase struct {
	name string
	body string
}

// TestDeepValidation 深校验正文结构：字段类型错、计数自相矛盾必须判 VALIDATION_FAILED；
// 相册展开（成员数超过服务端命中数）是合法的，不许误判。
func TestDeepValidation(t *testing.T) {
	hit := func(id string) string {
		return `{"id":` + id + `,"text":"第 1 集","date":1766000000,"groupedId":0,` +
			`"album":[{"id":12,"kind":"video","file":"a.mp4"}]}`
	}
	page := func(total, scanned string, hasMore bool, hits string) string {
		return fmt.Sprintf(`{"chatId":1,"chatTitle":"c","query":"q","kind":"all",`+
			`"total":%s,"scanned":%s,"hasMore":%t,"hits":[%s],`+
			`"meta":{"readMode":"local","databaseLocked":false,"readAt":"2026-12-31T02:00:00Z",`+
			`"status":"SUCCESS","errorCode":null}}`, total, scanned, hasMore, hits)
	}

	good := []deepCase{
		{name: "正常单条", body: page("3", "40", false, hit("12"))},
		{name: "相册展开 9 条而服务端命中 1", body: page("1", "40", false, albumHit())},
		{name: "空命中且 total 0", body: page("0", "0", false, "")},
	}
	bad := []deepCase{
		{name: "hits 的 id 写成字符串", body: page("3", "40", false, hit(`"12"`))},
		{name: "hits 缺 text", body: page("3", "40", false, `{"id":12,"date":1,"groupedId":0,"album":[]}`)},
		{name: "album 不是数组", body: page("3", "40", false, `{"id":12,"text":"x","date":1,"groupedId":0,"album":{}}`)},
		{name: "total 与 hits 条数矛盾", body: page("1", "40", false, hit("12")+","+hit("13")+","+hit("14"))},
		{name: "有命中却 scanned 0", body: page("3", "0", false, hit("12"))},
		{name: "hasMore 为真但条数已达 total", body: page("1", "40", true, hit("12"))},
		{name: "hasMore 写成字符串", body: `{"chatId":1,"chatTitle":"c","query":"q","kind":"all","total":1,"scanned":2,"hasMore":"yes","hits":[],"meta":{"readMode":"local","databaseLocked":false,"readAt":"2026-12-31T02:00:00Z","status":"SUCCESS","errorCode":null}}`},
		{name: "kind 不在枚举", body: `{"chatId":1,"chatTitle":"c","query":"q","kind":"voice","total":1,"scanned":2,"hasMore":false,"hits":[],"meta":{"readMode":"local","databaseLocked":false,"readAt":"2026-12-31T02:00:00Z","status":"SUCCESS","errorCode":null}}`},
		{name: "正文 meta.status 与头区不一致", body: `{"chatId":1,"chatTitle":"c","query":"q","kind":"all","total":0,"scanned":0,"hasMore":false,"hits":[],"meta":{"readMode":"local","databaseLocked":false,"readAt":"2026-12-31T02:00:00Z","status":"PARTIAL_SUCCESS","errorCode":"PARTIAL_SUCCESS"}}`},
		{name: "成功态却带 errorCode", body: `{"chatId":1,"chatTitle":"c","query":"q","kind":"all","total":0,"scanned":0,"hasMore":false,"hits":[],"meta":{"readMode":"local","databaseLocked":false,"readAt":"2026-12-31T02:00:00Z","status":"SUCCESS","errorCode":"SUCCESS"}}`},
		{name: "批量条目缺 page/hits/ok", body: `[{"chat":"t.me/x"}]`},
	}
	_ = bad

	for _, c := range good {
		dir := t.TempDir()
		path := filepath.Join(dir, "ok.json")
		if err := WriteSnapshot(path, []byte(c.body), Meta{Tool: "tgsearch"}); err != nil {
			t.Fatalf("%s：写快照失败: %v", c.name, err)
		}
		res, err := ReadSnapshot(path)
		if err != nil {
			t.Fatalf("%s：结构合规的正文不应报错，实际 %v", c.name, err)
		}
		if res.Status != StatusSuccess {
			t.Fatalf("%s：应为 SUCCESS，实际 %s", c.name, res.Status)
		}
	}

	for _, c := range bad {
		dir := t.TempDir()
		path := filepath.Join(dir, "bad.json")
		// 头区状态按 SUCCESS 写（除「正文 meta 与头区不一致」那条本身就该露馅）。
		if err := WriteSnapshot(path, []byte(c.body), Meta{Tool: "tgsearch"}); err != nil {
			t.Fatalf("%s：写快照失败: %v", c.name, err)
		}
		res, err := ReadSnapshot(path)
		code := ErrorCode(err)
		if res != nil {
			code = res.Status
		}
		if code == StatusSuccess {
			t.Fatalf("%s：深校验没拦住，被判 SUCCESS", c.name)
		}
		if code != StatusValidationFailed {
			t.Fatalf("%s：期望 VALIDATION_FAILED，实际 %s（err=%v）", c.name, code, err)
		}
	}
	t.Logf("深校验：合规 %d 条全过，不合规 %d 条全部判 VALIDATION_FAILED", len(good), len(bad))
}

// albumHit 造一条相册展开后的命中：同一 groupedId，album 里 9 个成员。
func albumHit() string {
	members := make([]string, 0, 9)
	for i := 0; i < 9; i++ {
		members = append(members, fmt.Sprintf(`{"id":%d,"kind":"video","file":"e%d.mp4"}`, 100+i, i+1))
	}
	return `{"id":100,"text":"第 1 集","date":1766000000,"groupedId":777,"album":[` +
		strings.Join(members, ",") + `]}`
}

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
