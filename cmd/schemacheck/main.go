// schemacheck 是 evidence 快照的只读自查程序：
//
//   - 从 docs/evidence-schema.md 解析声明的状态码枚举、run metadata 字段、
//     头区必填字段（不引入第三方 JSON Schema 库，按字段手写结构化校验）；
//   - 校验本工具实际产出的快照文件头区 Meta 是否符合声明；
//   - 不符合时打印具体字段路径（meta.<field>），以非 0 退出。
//
// 用法：
//
//	go run ./cmd/schemacheck -snapshot <快照路径>
//	go run ./cmd/schemacheck -snapshot <快照路径> -schema docs/evidence-schema.md
//
// 程序只读快照与文档，不写任何文件。
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pczx/telegram-downloader/internal/evidence"
)

var (
	reCodeRow  = regexp.MustCompile(`\|\s*` + "`" + `([A-Z_]+)` + "`" + `\s*\|`)
	reFieldRow = regexp.MustCompile(`\|\s*` + "`" + `([a-zA-Z]+)` + "`" + `\s*\|`)
	reRequired = regexp.MustCompile(`"required"\s*:\s*\[([^\]]*)\]`)
	reQuoted   = regexp.MustCompile(`"([^"]+)"`)
	reHex      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	reReadMode = regexp.MustCompile(`"enum"\s*:\s*\[([^\]]*direct[^\]]*)\]`)
)

// declarations 是从 schema 文档解析出的声明。
type declarations struct {
	statusCodes []string
	metaFields  []string
	required    []string
	readModes   []string
}

func main() {
	snapshotPath := flag.String("snapshot", "", "待校验的 evidence 快照文件路径（必填）")
	schemaPath := flag.String("schema", "", "evidence-schema.md 路径（默认按仓库根定位）")
	flag.Parse()

	if *snapshotPath == "" {
		fmt.Fprintln(os.Stderr, "error: 必须用 -snapshot 指定待校验的快照文件")
		os.Exit(2)
	}

	root, err := repoRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: 定位仓库根目录失败:", err)
		os.Exit(2)
	}
	if *schemaPath == "" {
		*schemaPath = filepath.Join(root, "docs", "evidence-schema.md")
	}

	decl, err := loadDeclarations(*schemaPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: 解析 schema 文档失败:", err)
		os.Exit(2)
	}

	problems := checkSnapshot(*snapshotPath, decl)
	if len(problems) > 0 {
		fmt.Printf("schemacheck: 发现 %d 处不符合项\n", len(problems))
		for _, p := range problems {
			fmt.Println("  " + p)
		}
		os.Exit(1)
	}

	fmt.Printf("schemacheck: 通过（状态码 %d 个、元信息字段 %d 个、必填字段 %d 个；快照 %s 符合声明）\n",
		len(decl.statusCodes), len(decl.metaFields), len(decl.required), *snapshotPath)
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

// loadDeclarations 解析 markdown 里的声明。
func loadDeclarations(path string) (declarations, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return declarations{}, err
	}
	md := string(text)

	// 第 2 节：七态状态码。
	sec2 := section(md, "## 2.", "## 3.")
	decl := declarations{
		statusCodes: uniqueMatches(reCodeRow, sec2),
		metaFields:  uniqueMatches(reFieldRow, section(md, "## 3.", "## 4.")),
		readModes:   readModes(md),
	}

	// 4.1 头区必填字段。
	if m := reRequired.FindStringSubmatch(sec41(md)); m != nil {
		decl.required = quotedList(m[1])
	}
	if len(decl.required) == 0 {
		return declarations{}, fmt.Errorf("schema 文档里没解析到 required 字段")
	}
	return decl, nil
}

func section(md, start, end string) string {
	i := strings.Index(md, start)
	if i < 0 {
		return ""
	}
	j := strings.Index(md, end)
	if j < 0 || j < i {
		return md[i:]
	}
	return md[i:j]
}

func sec41(md string) string {
	return section(md, "### 4.1", "### 4.2")
}

func readModes(md string) []string {
	if m := reReadMode.FindStringSubmatch(md); m != nil {
		return quotedList(m[1])
	}
	return []string{"direct", "local", "snapshot"}
}

func quotedList(s string) []string {
	var out []string
	for _, q := range reQuoted.FindAllStringSubmatch(s, -1) {
		out = append(out, q[1])
	}
	return out
}

func uniqueMatches(re *regexp.Regexp, text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// checkSnapshot 校验快照文件，返回字段路径级别的问题列表。
func checkSnapshot(path string, decl declarations) []string {
	var problems []string

	raw, err := os.ReadFile(path)
	if err != nil {
		return []string{fmt.Sprintf("meta: 无法读取快照文件: %v", err)}
	}

	meta, body, err := evidence.ParseSnapshot(raw)
	if err != nil {
		return []string{fmt.Sprintf("meta: 快照头区不可解析: %v", err)}
	}

	// 必填字段非空。
	for _, f := range decl.required {
		if !metaHasValue(meta, f) {
			problems = append(problems, fmt.Sprintf("meta.%s: 必填字段缺失或为空", f))
		}
	}

	// status 必须在声明枚举内。
	if !contains(decl.statusCodes, meta.Status) {
		problems = append(problems, fmt.Sprintf("meta.status: 值 %q 不在声明的状态码枚举 %v 内", meta.Status, decl.statusCodes))
	}

	// readMode（可选字段）在声明枚举内。
	if meta.ReadMode != "" && !contains(decl.readModes, meta.ReadMode) {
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

	// 正文必须是可解析的 JSON（单条为对象，批量为数组）。
	var bodyAny any
	if len(body) == 0 {
		problems = append(problems, "body: 正文为空")
	} else if err := json.Unmarshal(body, &bodyAny); err != nil {
		problems = append(problems, fmt.Sprintf("body: 不是合法 JSON: %v", err))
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

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
