// Package naming 实现与 tdl 对齐的文件名模板。
//
// 模板语法基于 Go text/template，变量与函数集合逐字对齐 tdl：
//
//	https://github.com/iyear/tdl/blob/master/docs/content/zh/guide/template.md
//
// 变量：DialogID / MessageID / MessageDate / FileName / FileCaption / FileSize / DownloadDate
// 函数：repeat / replace / upper / lower / snakecase / camelcase / kebabcase /
//       rand / now / formatDate / filenamify
//
// 本包只做纯文本渲染，不做文件系统相关的清理——调用方渲染完再交给
// download.SanitizeFileName，避免两个包互相依赖。
package naming

import (
	"fmt"
	"math/rand"
	"path"
	"strconv"
	"strings"
	"text/template"
	"time"
	"unicode"
)

// DefaultTemplate 是 tdl 的默认模板，保持逐字一致。
const DefaultTemplate = `{{ .DialogID }}_{{ .MessageID }}_{{ filenamify .FileName }}`

// DateLayout 是 formatDate 的默认格式（tdl 同款）。
const DateLayout = "20060102150405"

// Data 是模板可用的变量集合。
type Data struct {
	// DialogID 会话 ID。
	DialogID int64
	// MessageID 消息 ID。
	MessageID int
	// MessageDate 消息时间戳。
	MessageDate int64
	// FileName 原始文件名。
	FileName string
	// FileCaption 消息文本（tdl 称之为文件说明）。
	FileCaption string
	// FileSize 可读的文件大小，例如 "1.2 GB"。
	FileSize string
	// DownloadDate 下载时间戳。
	DownloadDate int64
}

// Render 用模板渲染文件名。
//
// 模板为空、或渲染结果是空串时，返回 FileName 作为兜底，不返回空名字。
func Render(tpl string, data Data) (string, error) {
	if data.DownloadDate == 0 {
		data.DownloadDate = time.Now().Unix()
	}
	tpl = strings.TrimSpace(tpl)
	if tpl == "" {
		return data.FileName, nil
	}

	t, err := template.New("filename").
		Option("missingkey=zero").
		Funcs(FuncMap()).
		Parse(tpl)
	if err != nil {
		return "", fmt.Errorf("模板语法有误：%w", err)
	}

	var out strings.Builder
	if err = t.Execute(&out, data); err != nil {
		return "", fmt.Errorf("渲染文件名模板失败：%w", err)
	}

	name := strings.TrimSpace(out.String())
	if name == "" {
		return data.FileName, nil
	}
	return name, nil
}

// Validate 只校验模板能否解析，不执行。
func Validate(tpl string) error {
	tpl = strings.TrimSpace(tpl)
	if tpl == "" {
		return nil
	}
	if _, err := template.New("filename").Option("missingkey=zero").Funcs(FuncMap()).Parse(tpl); err != nil {
		return fmt.Errorf("模板语法有误：%w", err)
	}
	return nil
}

// FuncMap 返回模板函数集合（与 tdl 文档一一对应）。
func FuncMap() template.FuncMap {
	return template.FuncMap{
		"repeat":     repeat,
		"replace":    replace,
		"upper":      strings.ToUpper,
		"lower":      strings.ToLower,
		"snakecase":  snakecase,
		"camelcase":  camelcase,
		"kebabcase":  kebabcase,
		"rand":       randInt,
		"now":        func() int64 { return time.Now().Unix() },
		"formatDate": formatDate,
		"filenamify": filenamify,
	}
}

func repeat(s string, n int) string {
	if n <= 0 {
		return ""
	}
	// 上限保护：模板里写个 repeat 1000000 不至于把内存打满。
	if n > 1000 {
		n = 1000
	}
	return strings.Repeat(s, n)
}

// replace 的语义与 tdl 一致：replace STRING PAIRS...
//
// 也就是 {{ replace "Test" "t" "T" "e" "E" }} → "TEST" 里 t→T、e→E。
func replace(s string, pairs ...string) string {
	if len(pairs)%2 != 0 {
		pairs = pairs[:len(pairs)-1]
	}
	if len(pairs) == 0 {
		return s
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// splitWords 把各种分隔风格的字符串拆成单词。
func splitWords(s string) []string {
	var (
		words []string
		cur   []rune
		runes = []rune(s)
	)
	flush := func() {
		if len(cur) > 0 {
			words = append(words, string(cur))
			cur = cur[:0]
		}
	}

	for i, r := range runes {
		switch {
		case r == ' ' || r == '_' || r == '-' || r == '.' || r == '/' || r == '\\':
			flush()
		case unicode.IsUpper(r):
			// 前一个字符是小写/数字时开新词（fooBar → foo Bar）。
			if i > 0 && (unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1])) {
				flush()
			}
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
	}
	flush()
	return words
}

func snakecase(s string) string {
	words := splitWords(s)
	for i := range words {
		words[i] = strings.ToLower(words[i])
	}
	return strings.Join(words, "_")
}

func kebabcase(s string) string {
	words := splitWords(s)
	for i := range words {
		words[i] = strings.ToLower(words[i])
	}
	return strings.Join(words, "-")
}

func camelcase(s string) string {
	words := splitWords(s)
	for i := range words {
		w := strings.ToLower(words[i])
		if i == 0 {
			words[i] = w
			continue
		}
		if w == "" {
			continue
		}
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		words[i] = string(r)
	}
	return strings.Join(words, "")
}

func randInt(min, max int) int {
	if max <= min {
		return min
	}
	return min + rand.Intn(max-min)
}

func formatDate(ts int64, layout ...string) string {
	lay := DateLayout
	if len(layout) > 0 && strings.TrimSpace(layout[0]) != "" {
		lay = layout[0]
	}
	return time.Unix(ts, 0).Local().Format(lay)
}

// filenamify 把任意字符串转成可用的文件名片段。
//
// 第二个参数是可选的 MaxLength（tdl 的用法是 filenamify .FileName 32），
// 由于模板调用是变量参数，这里用切片接收。
func filenamify(s string, maxLength ...int) string {
	out := sanitizeSegment(s)
	if len(maxLength) > 0 && maxLength[0] > 0 {
		out = truncateRunes(out, maxLength[0])
	}
	return strings.Trim(out, " .")
}

// sanitizeSegment 把非法字符替换成下划线。
func sanitizeSegment(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\\' || r == '/' || r == ':' || r == '*' ||
			r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			b.WriteRune('_')
		case r < 0x20 || r == 0x7f:
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// truncateRunes 按字符数截断，保证不会切坏 UTF-8。
func truncateRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// StripExt 去掉扩展名（用于「同名去扩展」比较）。
func StripExt(name string) string {
	return strings.TrimSuffix(name, path.Ext(name))
}

// DescribeSize 把字节数格式化为可读文本，与 tdl 的 SizeToString 输出风格一致。
func DescribeSize(size int64) string {
	const unit = 1024
	if size < unit {
		return strconv.FormatInt(size, 10) + " B"
	}
	div, exp := int64(unit), 0
	for n := size / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(size)/float64(div), "KMGTPE"[exp])
}