// schemacheck 是 evidence 快照的只读自查程序：
//
//   - 状态码 / readMode / 头区必填字段一律取自 internal/evidence 里的唯一定义，
//     不再用正则从 markdown 表格里抽（文档表格改了也不影响自查程序）；
//     反过来，文档表格与代码定义是否一致由 -check-docs 校验，表格由 -print-tables 生成；
//   - 校验快照头区 Meta，并深校验正文结构（hits 每条字段类型/必填项、
//     total/scanned/hasMore 与 hits 条数是否自相矛盾）；
//   - 不符合时打印具体字段路径（meta.<field> / body.<field>），以非 0 退出。
//
// 用法：
//
//	go run ./cmd/schemacheck -snapshot <快照路径>
//	go run ./cmd/schemacheck -snapshot <快照路径> -schema docs/evidence-schema.md
//	go run ./cmd/schemacheck -check-docs     # 只校验文档与代码定义一致
//	go run ./cmd/schemacheck -print-tables   # 打印应由代码生成的文档表格
//	go run ./cmd/schemacheck -check-contract # 校验 tgsearch 对外契约（flag / JSON 字段）与基线一致
//	go run ./cmd/schemacheck -print-contract # 打印当前契约快照（JSON）
//	go run ./cmd/schemacheck -write-contract # 契约有意变更时重写基线（显式动作）
//
// 程序只读快照、文档与源码；唯一会写文件的是显式的 -write-contract。
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pczx/telegram-downloader/internal/contract"
	"github.com/pczx/telegram-downloader/internal/evidence"
)

var (
	reCell  = regexp.MustCompile(`\|`)
	reHex   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	reReq   = regexp.MustCompile(`"required"\s*:\s*\[([^\]]*)\]`)
	reQuote = regexp.MustCompile(`"([^"]+)"`)
)

func main() {
	snapshotPath := flag.String("snapshot", "", "待校验的 evidence 快照文件路径")
	schemaPath := flag.String("schema", "", "evidence-schema.md 路径（默认按仓库根定位）")
	checkDocs := flag.Bool("check-docs", false, "只校验文档表格与代码里的定义一致")
	printTables := flag.Bool("print-tables", false, "打印应由代码生成的文档表格")
	checkContract := flag.Bool("check-contract", false, "校验 tgsearch 对外契约（flag / JSON 字段）与 internal/contract/baseline.json 一致")
	printContract := flag.Bool("print-contract", false, "打印当前 tgsearch 契约快照（JSON）")
	writeContract := flag.Bool("write-contract", false, "把当前契约写成基线（契约有意变更时显式执行）")
	flag.Parse()

	if *printTables {
		fmt.Print(renderTables())
		return
	}

	if *checkContract || *printContract || *writeContract {
		runContract(*printContract, *writeContract)
		return
	}

	// 代码里的定义是唯一事实来源。
	decl := declarations{
		statusCodes: evidence.StatusCodes(),
		readModes:   evidence.ReadModes(),
		required:    evidence.MetaRequiredFields(),
	}

	if !*checkDocs && *snapshotPath == "" {
		fmt.Fprintln(os.Stderr, "error: 必须用 -snapshot 指定待校验的快照文件（或用 -check-docs / -print-tables）")
		os.Exit(2)
	}

	if *snapshotPath != "" || *checkDocs {
		root, err := repoRoot()
		if err == nil {
			if *schemaPath == "" {
				*schemaPath = filepath.Join(root, "docs", "evidence-schema.md")
			}
		} else if *schemaPath == "" {
			fmt.Fprintln(os.Stderr, "error: 定位仓库根目录失败:", err)
			os.Exit(2)
		}
		docProblems, err := checkDocsConsistency(*schemaPath, decl)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error: 读取 schema 文档失败:", err)
			os.Exit(2)
		}
		if len(docProblems) > 0 {
			fmt.Printf("schemacheck: 文档与代码定义不一致 %d 处\n", len(docProblems))
			for _, p := range docProblems {
				fmt.Println("  " + p)
			}
			fmt.Println("提示: 用 `go run ./cmd/schemacheck -print-tables` 重新生成表格")
			os.Exit(1)
		}
	}

	if *checkDocs {
		fmt.Printf("schemacheck: 文档一致（状态码 %d 个、readMode %d 个、头区必填字段 %d 个，均取自 internal/evidence）\n",
			len(decl.statusCodes), len(decl.readModes), len(decl.required))
		return
	}

	problems := checkSnapshot(*snapshotPath, decl)
	if len(problems) > 0 {
		fmt.Printf("schemacheck: 发现 %d 处不符合项\n", len(problems))
		for _, p := range problems {
			fmt.Println("  " + p)
		}
		os.Exit(1)
	}

	fmt.Printf("schemacheck: 通过（状态码 %d 个、readMode %d 个、必填字段 %d 个；快照 %s 头区与正文均符合声明）\n",
		len(decl.statusCodes), len(decl.readModes), len(decl.required), *snapshotPath)
}

// declarations 是校验用的声明：全部来自代码。
type declarations struct {
	statusCodes []string
	required    []string
	readModes   []string
}

// renderTables 生成文档里该由代码提供的两块内容。
func renderTables() string {
	var b strings.Builder
	b.WriteString("<!-- 以下两张表由 `go run ./cmd/schemacheck -print-tables` 生成，改定义请改 internal/evidence/status.go -->\n\n")
	b.WriteString("| 状态码 | 含义 | 典型触发条件 | 调用方可否重试 |\n| --- | --- | --- | --- |\n")
	for _, d := range evidence.StatusDocs() {
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", d.Code, d.Meaning, d.Trigger, d.Retry)
	}
	b.WriteString("\n")
	b.WriteString("readMode 枚举：" + inlineCodes(evidence.ReadModes()) + "\n\n")
	b.WriteString("头区必填字段：" + inlineCodes(evidence.MetaRequiredFields()) + "\n")
	return b.String()
}

func inlineCodes(list []string) string {
	out := make([]string, 0, len(list))
	for _, v := range list {
		out = append(out, "`"+v+"`")
	}
	return strings.Join(out, "、")
}

// checkDocsConsistency 校验文档表格与代码定义逐格一致。
func checkDocsConsistency(path string, decl declarations) ([]string, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	md := string(text)
	var problems []string

	// 第 2 节状态码表。
	got := parseStatusTable(section(md, "## 2.", "## 3."))
	want := evidence.StatusDocs()
	if len(got) != len(want) {
		problems = append(problems, fmt.Sprintf("状态码表行数 %d，代码定义 %d 个", len(got), len(want)))
	}
	for i := 0; i < len(got) && i < len(want); i++ {
		if got[i][0] != want[i].Code {
			problems = append(problems, fmt.Sprintf("状态码表第 %d 行代码为 %q，代码定义为 %q", i+1, got[i][0], want[i].Code))
			continue
		}
		for col, name := range []string{"含义", "典型触发条件", "调用方可否重试"} {
			if got[i][col+1] != pick(want[i], col) {
				problems = append(problems, fmt.Sprintf("状态码表 `%s` 的「%s」与代码定义不一致", want[i].Code, name))
			}
		}
	}

	// 4.1 的 required 列表。
	sec := section(md, "### 4.1", "### 4.2")
	if m := reReq.FindStringSubmatch(sec); m != nil {
		docReq := quotedList(m[1])
		if strings.Join(docReq, ",") != strings.Join(decl.required, ",") {
			problems = append(problems, fmt.Sprintf("4.1 required %v 与代码定义的 %v 不一致", docReq, decl.required))
		}
	} else {
		problems = append(problems, "4.1 里没找到 required 字段列表")
	}

	// readMode 枚举出现在 4.1 的 readMode.enum 里。
	if !strings.Contains(sec, `"`+evidence.ReadModeDirect+`", "`+evidence.ReadModeLocal+`", "`+evidence.ReadModeSnapshot+`"`) {
		problems = append(problems, "4.1 readMode 枚举与代码定义 direct/local/snapshot 不一致")
	}
	return problems, nil
}

// pick 取状态码表格第 col 列（0 含义、1 触发条件、2 重试建议）的代码定义值。
func pick(d evidence.StatusDoc, col int) string {
	switch col {
	case 0:
		return d.Meaning
	case 1:
		return d.Trigger
	default:
		return d.Retry
	}
}

// parseStatusTable 从第 2 节 markdown 里抽出状态码表的数据行（跳过表头与分隔行）。
func parseStatusTable(sec string) [][4]string {
	var rows [][4]string
	for _, line := range strings.Split(sec, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") || !strings.Contains(line, "`") {
			continue
		}
		cells := splitCells(line)
		if len(cells) < 4 {
			continue
		}
		code := strings.Trim(cells[0], "`")
		if !evidence.IsStatusCode(code) {
			continue
		}
		rows = append(rows, [4]string{code, cells[1], cells[2], cells[3]})
	}
	return rows
}

// splitCells 按表竖线切单元格并去掉首尾空白。
func splitCells(line string) []string {
	parts := reCell.Split(line, -1)
	// 首尾各有一个空片段（行首行尾的竖线）。
	if len(parts) >= 2 {
		parts = parts[1 : len(parts)-1]
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, strings.TrimSpace(p))
	}
	return out
}

// runContract 处理契约动作：打印 / 重写基线 / 比对（默认）。
//
// 比对基线放在仓库里（internal/contract/baseline.json），契约有意变更时用
// -write-contract 显式重写并同 commit 提交——这样「字段变了」一定留痕。
func runContract(printOnly, write bool) {
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: 定位仓库根目录失败:", err)
		os.Exit(2)
	}
	cur, err := contract.Build(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: 抽取 tgsearch 契约失败:", err)
		os.Exit(2)
	}
	basePath := filepath.Join(root, filepath.FromSlash(contract.BaselineRelPath))

	if printOnly {
		raw, err := contract.Marshal(cur)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error: 序列化契约失败:", err)
			os.Exit(2)
		}
		fmt.Print(string(raw))
		return
	}
	if write {
		raw, err := contract.Marshal(cur)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error: 序列化契约失败:", err)
			os.Exit(2)
		}
		if err := os.WriteFile(basePath, raw, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "error: 写契约基线失败:", err)
			os.Exit(2)
		}
		fmt.Printf("schemacheck: 已重写契约基线 %s（flag %d 个、结构体 %d 个、正文键 %d 个）\n",
			contract.BaselineRelPath, len(cur.Flags), len(cur.Structs), len(cur.Payload[contract.PayloadFunc]))
		return
	}

	base, err := contract.Load(basePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: 读契约基线失败（不存在就先跑 -write-contract）:", err)
		os.Exit(2)
	}
	if problems := contract.Diff(base, cur); len(problems) > 0 {
		fmt.Printf("schemacheck: 契约与基线不一致 %d 处\n", len(problems))
		for _, p := range problems {
			fmt.Println("  " + p)
		}
		fmt.Println("提示: 契约有意变更时用 `go run ./cmd/schemacheck -write-contract` 重写基线，并在契约登记稿里说明")
		os.Exit(1)
	}
	fmt.Printf("schemacheck: 契约一致（flag %d 个、结构体 %d 个、正文键 %d 个，基线 %s）\n",
		len(cur.Flags), len(cur.Structs), len(cur.Payload[contract.PayloadFunc]), contract.BaselineRelPath)
}

// repoRoot 从当前目录向上找包含 go.mod 的目录。
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", fmt.Errorf("未在当前目录及其上级找到 go.mod")
}

func section(md, start, end string) string {
	i := strings.Index(md, start)
	if i < 0 {
		return ""
	}
	j := strings.Index(md[i:], end)
	if j < 0 {
		return md[i:]
	}
	return md[i : i+j]
}

func quotedList(s string) []string {
	var out []string
	for _, q := range reQuote.FindAllStringSubmatch(s, -1) {
		out = append(out, q[1])
	}
	return out
}

// checkSnapshot 校验快照文件，返回字段路径级别的问题列表。
func checkSnapshot(path string, decl declarations) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return []string{fmt.Sprintf("meta: 无法读取快照文件: %v", err)}
	}

	meta, body, err := evidence.ParseSnapshot(raw)
	if err != nil {
		return []string{fmt.Sprintf("meta: 快照头区不可解析: %v", err)}
	}

	var problems []string

	// 必填字段非空。
	for _, f := range decl.required {
		if !metaHasValue(meta, f) {
			problems = append(problems, fmt.Sprintf("meta.%s: 必填字段缺失或为空", f))
		}
	}

	// status 必须在七态内。
	if !evidence.IsStatusCode(meta.Status) {
		problems = append(problems, fmt.Sprintf("meta.status: 值 %q 不在状态码枚举 %v 内", meta.Status, decl.statusCodes))
	}

	// readMode（可选字段）在三态内。
	if meta.ReadMode != "" && !evidence.IsReadMode(meta.ReadMode) {
		problems = append(problems, fmt.Sprintf("meta.readMode: 值 %q 不在 %v 内", meta.ReadMode, decl.readModes))
	}

	// sha256 格式。
	if meta.SHA256 != "" && !reHex.MatchString(meta.SHA256) {
		problems = append(problems, "meta.sha256: 不是 64 位小写十六进制")
	}

	// size 非负且与正文长度一致。
	if meta.Size < 0 {
		problems = append(problems, "meta.size: 不能为负数")
	}
	if int64(len(body)) != meta.Size {
		problems = append(problems, fmt.Sprintf("meta.size: 记录 %d，正文实际 %d 字节", meta.Size, len(body)))
	}

	// 完整性指纹：重算正文 SHA-256 比对。
	sum := sha256.Sum256(body)
	want := hex.EncodeToString(sum[:])
	if meta.SHA256 != "" && want != meta.SHA256 {
		problems = append(problems, "meta.sha256: 与正文重算的 SHA-256 不符")
	}

	// 正文必须是可解析的 JSON。
	if len(body) == 0 {
		problems = append(problems, "body: 正文为空")
	} else {
		// 深校验：命中体逐字段 + 计数口径一致性。
		problems = append(problems, evidence.ValidateBody(body, meta)...)
	}

	return problems
}

// metaHasValue 按字段名取头区 Meta 的标量值，判断是否非空。
func metaHasValue(m evidence.Meta, field string) bool {
	switch field {
	case "tool":
		return m.Tool != ""
	case "version":
		return true // 可选
	case "writtenAt":
		return m.WrittenAt != ""
	case "status":
		return m.Status != ""
	case "readMode":
		return true // 可选
	case "sha256":
		return m.SHA256 != ""
	case "size":
		return m.Size > 0
	default:
		return true
	}
}
