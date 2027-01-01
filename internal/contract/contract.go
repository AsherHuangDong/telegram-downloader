// Package contract 把 tgsearch 的「对外契约」从源码里抽出来，供 schemacheck 比对基线。
//
// 为什么要它：tgsearch 的 flag 与输出 JSON 是下游（追更管家）的唯一接口，
// 「旧字段一个字不动」这条以前只写在文档里，靠人肉记。这里把三样东西变成可执行契约：
//
//   - flags：cmd/tgsearch 里所有 `flag.Xxx("name", ...)` 注册的 flag 名（11 个旧 flag + 资源模式新增）；
//   - structs：cmd/tgsearch 里带 json tag 的结构体字段名（hits 每条、album 每条、meta、资源模式各命令输出）；
//   - payload：搜索正文 map 的键集（按函数名 `searchPayload` 定位，见 cmd/tgsearch/main.go）。
//
// 抽取只读源码、不跑二进制、不触网；基线落在 internal/contract/baseline.json，
// 比对由 `go run ./cmd/schemacheck -check-contract` 执行，少键/改键即 rc=1。
package contract

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// Snapshot 是一份契约快照：全部有序，比对与 diff 输出才稳定。
type Snapshot struct {
	Flags   []string            `json:"flags"`
	Structs map[string][]string `json:"structs"`
	Payload map[string][]string `json:"payload"`
}

const (
	// BaselineRelPath 是基线文件相对仓库根的路径（入库，随契约变更显式更新）。
	BaselineRelPath = "internal/contract/baseline.json"
	// tgsearchDir 是被抽取的 CLI 目录，相对仓库根。
	tgsearchDir = "cmd/tgsearch"
	// PayloadFunc 是搜索正文的组装函数名：改这个名字等于让门禁失效，别改。
	PayloadFunc = "searchPayload"
)

// flagFuncs 是 flag 包里「注册一个 flag」的函数名白名单。
var flagFuncs = map[string]bool{
	"String": true, "Int": true, "Int64": true, "Bool": true, "Float64": true, "Uint": true, "Duration": true,
	"StringVar": true, "IntVar": true, "Int64Var": true, "BoolVar": true, "Float64Var": true, "UintVar": true, "DurationVar": true,
}

// flagHolders 是允许挂 flag 的接收者名（flag 包本体，以及可能的 FlagSet 变量）。
var flagHolders = map[string]bool{"flag": true, "fs": true, "flagSet": true, "resFs": true}

// Build 从仓库根抽当前契约。
func Build(repoRoot string) (Snapshot, error) {
	dir := filepath.Join(repoRoot, tgsearchDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Snapshot{}, fmt.Errorf("读 %s 失败: %w", tgsearchDir, err)
	}
	snap := Snapshot{Structs: map[string][]string{}, Payload: map[string][]string{}}
	seenFlag := map[string]bool{}
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			return Snapshot{}, fmt.Errorf("解析 %s 失败: %w", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.CallExpr:
				if name, ok := flagName(v); ok {
					seenFlag[name] = true
				}
			case *ast.TypeSpec:
				if st, ok := v.Type.(*ast.StructType); ok {
					if fields := jsonFields(st); len(fields) > 0 {
						snap.Structs[v.Name.Name] = append(snap.Structs[v.Name.Name], fields...)
					}
				}
			case *ast.FuncDecl:
				if v.Name != nil && v.Name.Name == PayloadFunc && v.Body != nil {
					if keys := mapKeys(v.Body); len(keys) > 0 {
						snap.Payload[v.Name.Name] = append(snap.Payload[v.Name.Name], keys...)
					}
				}
			}
			return true
		})
	}
	for f := range seenFlag {
		snap.Flags = append(snap.Flags, f)
	}
	sort.Strings(snap.Flags)
	for k, v := range snap.Structs {
		snap.Structs[k] = uniqSorted(v)
	}
	for k, v := range snap.Payload {
		snap.Payload[k] = uniqSorted(v)
	}
	if len(snap.Flags) == 0 {
		return Snapshot{}, fmt.Errorf("没抽到任何 flag，抽取器与源码结构可能已脱节（检查 flag 注册写法）")
	}
	if len(snap.Payload[PayloadFunc]) == 0 {
		return Snapshot{}, fmt.Errorf("没抽到 %s 的正文键集（函数名或 map 字面量写法变了？）", PayloadFunc)
	}
	return snap, nil
}

// flagName 判断一个调用是不是 `flag.Xxx("name", ...)` 形式，返回 flag 名（不含前导 -）。
func flagName(call *ast.CallExpr) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !flagFuncs[sel.Sel.Name] {
		return "", false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || !flagHolders[id.Name] {
		return "", false
	}
	if len(call.Args) == 0 {
		return "", false
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	name, err := strconv.Unquote(lit.Value)
	if err != nil || name == "" {
		return "", false
	}
	return name, true
}

// jsonFields 取结构体字段的 json 名（忽略 `json:"-"` 与无 tag 的字段）。
func jsonFields(st *ast.StructType) []string {
	var out []string
	for _, f := range st.Fields.List {
		if f.Tag == nil {
			continue
		}
		tag, err := strconv.Unquote(f.Tag.Value)
		if err != nil {
			continue
		}
		name := strings.Split(reflect.StructTag(tag).Get("json"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		if len(f.Names) == 0 { // 内嵌字段：只记类型名
			if id, ok := f.Type.(*ast.Ident); ok {
				out = append(out, id.Name)
			}
			continue
		}
		out = append(out, name)
	}
	return out
}

// mapKeys 在函数体里找 `map[string]any{...}` 字面量的键。
func mapKeys(body *ast.BlockStmt) []string {
	var out []string
	ast.Inspect(body, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if !isStringAnyMap(lit.Type) {
			return true
		}
		for _, el := range lit.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.BasicLit)
			if !ok || key.Kind != token.STRING {
				continue
			}
			if s, err := strconv.Unquote(key.Value); err == nil && s != "" {
				out = append(out, s)
			}
		}
		return true
	})
	return out
}

// isStringAnyMap 判断类型表达式是不是 map[string]any（含 map[string]interface{}）。
func isStringAnyMap(expr ast.Expr) bool {
	m, ok := expr.(*ast.MapType)
	if !ok {
		return false
	}
	key, ok := m.Key.(*ast.Ident)
	if !ok || key.Name != "string" {
		return false
	}
	switch v := m.Value.(type) {
	case *ast.Ident:
		return v.Name == "any"
	case *ast.InterfaceType:
		return len(v.Methods.List) == 0
	}
	return false
}

// Diff 比对两份快照，返回人可读的差异项（空 = 一致）。
func Diff(baseline, current Snapshot) []string {
	var problems []string
	for _, f := range missing(baseline.Flags, current.Flags) {
		problems = append(problems, fmt.Sprintf("flag 被删或改名: -%s", f))
	}
	for _, f := range missing(current.Flags, baseline.Flags) {
		problems = append(problems, fmt.Sprintf("flag 新增（需确认不破坏旧语义并更新基线）: -%s", f))
	}
	for _, fn := range sortedKeys(baseline.Payload) {
		base := baseline.Payload[fn]
		cur, ok := current.Payload[fn]
		if !ok {
			problems = append(problems, fmt.Sprintf("正文组装函数 %s 不见了（契约无法核对）", fn))
			continue
		}
		for _, k := range missing(base, cur) {
			problems = append(problems, fmt.Sprintf("%s 正文键被删或改名: %s", fn, k))
		}
		for _, k := range missing(cur, base) {
			problems = append(problems, fmt.Sprintf("%s 正文新增键（需登记并更新基线）: %s", fn, k))
		}
	}
	for _, s := range sortedKeys(baseline.Structs) {
		base := baseline.Structs[s]
		cur, ok := current.Structs[s]
		if !ok {
			problems = append(problems, fmt.Sprintf("结构体 %s 不见了（契约字段无法核对）", s))
			continue
		}
		for _, f := range missing(base, cur) {
			problems = append(problems, fmt.Sprintf("结构体 %s 字段被删或改名: %s", s, f))
		}
		for _, f := range missing(cur, base) {
			problems = append(problems, fmt.Sprintf("结构体 %s 新增字段（需登记并更新基线）: %s", s, f))
		}
	}
	for _, s := range sortedKeys(current.Structs) {
		if _, ok := baseline.Structs[s]; !ok {
			problems = append(problems, fmt.Sprintf("结构体 %s 是新增的（新增 JSON 结构也算契约变更）", s))
		}
	}
	for _, fn := range sortedKeys(current.Payload) {
		if _, ok := baseline.Payload[fn]; !ok {
			problems = append(problems, fmt.Sprintf("正文组装函数 %s 是新增的（需登记）", fn))
		}
	}
	return problems
}

// Marshal 把快照序列化成基线文件内容（末尾带换行，缩进 2 空格）。
func Marshal(s Snapshot) ([]byte, error) {
	if s.Structs == nil {
		s.Structs = map[string][]string{}
	}
	if s.Payload == nil {
		s.Payload = map[string][]string{}
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// Load 读基线文件。
func Load(path string) (Snapshot, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Snapshot{}, err
	}
	var s Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return Snapshot{}, fmt.Errorf("基线文件不是合法 JSON: %w", err)
	}
	return s, nil
}

// missing 返回 a 里有、b 里没有的项（保持 a 的顺序）。
func missing(a, b []string) []string {
	has := map[string]bool{}
	for _, v := range b {
		has[v] = true
	}
	var out []string
	for _, v := range a {
		if !has[v] {
			out = append(out, v)
		}
	}
	return out
}

func uniqSorted(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
