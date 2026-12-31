package evidence

// body_pages_test.go：正文深校验对「多页合并」两个新字段（pages / nextCursor）的口径。
//
// 为什么是可选而不是必填：直连路径（下载器进程内只读接口）与只读快照的正文里
// 根本没有这两个字段，定必填会让所有直连快照一律 VALIDATION_FAILED；
// 但一旦出现就必须类型正确、且与 hasMore 自洽——「说还有下一页却没给游标」
// 这种半截结果不许被当成功。

import (
	"fmt"
	"strings"
	"testing"
)

// bodyWithPages 造一份健康正文，可按参数塞进 pages / nextCursor。
// extraPages 为 "" 表示不带该字段（等价于直连路径的正文）。
func bodyWithPages(extraPages, extraNext string, hasMore bool) []byte {
	pages, next := "", ""
	if extraPages != "" {
		pages = `"pages":` + extraPages + `,`
	}
	if extraNext != "" {
		next = `"nextCursor":` + extraNext + `,`
	}
	return []byte(fmt.Sprintf(`{"chatId":3925969589,"chatTitle":"测试频道","query":"第二季",`+
		`"kind":"media","total":900,"scanned":2400,"hasMore":%t,`+
		`%s%s`+
		`"hits":[{"id":12,"text":"第二季 第 1 集","date":1766000000,"groupedId":0,`+
		`"album":[{"id":12,"kind":"video","file":"第二季01.mp4","ext":"mp4","size":1048576}]}],`+
		`"meta":{"readMode":"local","databaseLocked":false,"readAt":"2026-12-31T02:00:00Z",`+
		`"status":"SUCCESS","errorCode":null}}`, hasMore, pages, next))
}

func TestBodyPagesOptionalForDirectPath(t *testing.T) {
	// 直连路径没有 pages / nextCursor：不许报任何问题。
	if got := ValidateBody(bodyWithPages("", "", false), Meta{Tool: "tgsearch", Status: StatusSuccess}); len(got) != 0 {
		t.Fatalf("直连正文不该被这两字段卡住: %v", got)
	}
}

func TestBodyPagesTypeAndConsistency(t *testing.T) {
	cases := []struct {
		name     string
		pages    string
		next     string
		hasMore  bool
		wantPath string // 期望命中的问题路径，"" 表示应通过
	}{
		{"两页带游标", "2", `"1798314621|3472522363|channel|3835748"`, true, ""},
		{"到底了游标为空", "3", `""`, false, ""},
		{"pages 写成字符串", `"2"`, `"1798314621|3472522363|channel|3835748"`, true, "body.pages"},
		{"pages 为 0", "0", `""`, false, "body.pages"},
		{"pages 为小数", "1.5", `""`, false, "body.pages"},
		{"hasMore 却没给游标", "2", `""`, true, "body.nextCursor"},
		{"到底了却留着游标", "3", `"1798314621|3472522363|channel|3835748"`, false, "body.nextCursor"},
		{"游标段数不对", "3", `"3835748"`, true, "body.nextCursor"},
		{"游标写成数字", "3", `3835748`, true, "body.nextCursor"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ValidateBody(bodyWithPages(c.pages, c.next, c.hasMore), Meta{Tool: "tgsearch", Status: StatusSuccess})
			if c.wantPath == "" {
				if len(got) != 0 {
					t.Fatalf("应通过，实际: %v", got)
				}
				return
			}
			joined := strings.Join(got, "; ")
			if !strings.Contains(joined, c.wantPath) {
				t.Fatalf("应命中 %s，实际: %v", c.wantPath, got)
			}
		})
	}
}
