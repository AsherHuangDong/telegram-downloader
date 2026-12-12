package telegram

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// FilterEnv 是消息过滤表达式的求值环境。
//
// 字段名对齐 tdl chat export 的 filter 表达式（EnvMessage），
// 但只实现本应用能给出真实值的子集；其余字段一律编译期报错，
// 避免出现「语法通过但永远匹配不到」的假功能。
type FilterEnv struct {
	// ID 消息 ID。
	ID int
	// Date 消息时间戳。
	Date int
	// Message 消息文本。
	Message string
	// MediaName 文件名。
	MediaName string
	// MediaSize 文件大小。
	MediaSize int64
	// MediaDC 文件所在 DC。
	MediaDC int
}

// FilterFields 返回过滤表达式支持的字段，用于界面提示。
func FilterFields() []string {
	return []string{"ID", "Date", "Message", "Media.Name", "Media.Size", "Media.DC"}
}

// filterValue 是表达式里可以比较的值。
type filterValue struct {
	str  string
	num  int64
	kind filterKind
}

type filterKind int

const (
	kindString filterKind = iota
	kindNumber
	kindBool
)

// Filter 是编译好的过滤表达式。
type Filter struct {
	root filterNode
	raw  string
}

// Match 判断一条消息是否满足表达式。
func (f *Filter) Match(env FilterEnv) bool {
	if f == nil || f.root == nil {
		return true
	}
	return truthy(f.root.eval(env))
}

func truthy(v filterValue) bool {
	switch v.kind {
	case kindBool:
		return v.num != 0
	case kindNumber:
		return v.num != 0
	default:
		return v.str != ""
	}
}

// CompileFilter 编译过滤表达式。
//
// 支持的语法（够用且可读）：
//
//	true / false
//	ID > 100 && Media.Size > 1000000
//	Media.Name endsWith ".mp4" || Message contains "短剧"
//	!(Date < 1700000000)
func CompileFilter(expr string) (*Filter, error) {
	text := strings.TrimSpace(expr)
	if text == "" || strings.EqualFold(text, "true") {
		return &Filter{raw: text}, nil
	}
	if strings.EqualFold(text, "false") {
		return &Filter{raw: text, root: constNode{val: filterValue{kind: kindBool}}}, nil
	}

	tokens, err := lexFilter(text)
	if err != nil {
		return nil, err
	}
	p := &filterParser{tokens: tokens, raw: text}
	root, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.pos != len(p.tokens) {
		return nil, fmt.Errorf("过滤表达式有多余内容：%s", p.tokens[p.pos].text)
	}
	return &Filter{root: root, raw: text}, nil
}

// ---- 词法 ----

type filterToken struct {
	kind string // ident / string / number / op / lparen / rparen / and / or / not
	text string
	num  int64
}

func lexFilter(s string) ([]filterToken, error) {
	var out []filterToken
	runes := []rune(s)
	for i := 0; i < len(runes); {
		r := runes[i]
		switch {
		case unicode.IsSpace(r):
			i++
		case r == '(':
			out = append(out, filterToken{kind: "lparen", text: "("})
			i++
		case r == ')':
			out = append(out, filterToken{kind: "rparen", text: ")"})
			i++
		case r == '"' || r == '\'' || r == '`':
			quote := r
			i++
			var b strings.Builder
			closed := false
			for i < len(runes) {
				if runes[i] == quote {
					closed = true
					i++
					break
				}
				if runes[i] == '\\' && i+1 < len(runes) {
					i++
					b.WriteRune(runes[i])
					i++
					continue
				}
				b.WriteRune(runes[i])
				i++
			}
			if !closed {
				return nil, fmt.Errorf("字符串没有闭合的引号")
			}
			out = append(out, filterToken{kind: "string", text: b.String()})
		case r == '&' || r == '|':
			if i+1 < len(runes) && runes[i+1] == r {
				if r == '&' {
					out = append(out, filterToken{kind: "and", text: "&&"})
				} else {
					out = append(out, filterToken{kind: "or", text: "||"})
				}
				i += 2
				continue
			}
			return nil, fmt.Errorf("逻辑运算符要写两个字符：&& 或 ||")
		case r == '!':
			if i+1 < len(runes) && runes[i+1] == '=' {
				out = append(out, filterToken{kind: "op", text: "!="})
				i += 2
				continue
			}
			out = append(out, filterToken{kind: "not", text: "!"})
			i++
		case r == '=' || r == '<' || r == '>':
			op := string(r)
			i++
			if i < len(runes) && runes[i] == '=' {
				op += "="
				i++
			} else if r == '=' {
				// 只写一个 = 视为 ==，减少误输入。
				op = "=="
			}
			out = append(out, filterToken{kind: "op", text: op})
		case unicode.IsDigit(r) || (r == '-' && i+1 < len(runes) && unicode.IsDigit(runes[i+1])):
			start := i
			i++
			for i < len(runes) && (unicode.IsDigit(runes[i]) || runes[i] == '_') {
				i++
			}
			raw := strings.ReplaceAll(string(runes[start:i]), "_", "")
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("数字无法解析：%s", raw)
			}
			out = append(out, filterToken{kind: "number", text: raw, num: n})
		case unicode.IsLetter(r) || r == '_':
			start := i
			i++
			for i < len(runes) && (unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]) || runes[i] == '_' || runes[i] == '.') {
				i++
			}
			word := string(runes[start:i])
			switch strings.ToLower(word) {
			case "and":
				out = append(out, filterToken{kind: "and", text: "and"})
			case "or":
				out = append(out, filterToken{kind: "or", text: "or"})
			case "not":
				out = append(out, filterToken{kind: "not", text: "not"})
			default:
				out = append(out, filterToken{kind: "ident", text: word})
			}
		default:
			return nil, fmt.Errorf("无法识别的字符：%q", string(r))
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("过滤表达式为空")
	}
	return out, nil
}

// ---- 语法 ----

type filterNode interface {
	eval(env FilterEnv) filterValue
}

type constNode struct{ val filterValue }

func (n constNode) eval(FilterEnv) filterValue { return n.val }

type andNode struct{ left, right filterNode }

func (n andNode) eval(env FilterEnv) filterValue {
	if !truthy(n.left.eval(env)) {
		return filterValue{kind: kindBool}
	}
	return n.right.eval(env)
}

type orNode struct{ left, right filterNode }

func (n orNode) eval(env FilterEnv) filterValue {
	if truthy(n.left.eval(env)) {
		return filterValue{kind: kindBool, num: 1}
	}
	return n.right.eval(env)
}

type notNode struct{ inner filterNode }

func (n notNode) eval(env FilterEnv) filterValue {
	if truthy(n.inner.eval(env)) {
		return filterValue{kind: kindBool}
	}
	return filterValue{kind: kindBool, num: 1}
}

type fieldNode struct{ name string }

func (n fieldNode) eval(env FilterEnv) filterValue {
	switch strings.ToLower(n.name) {
	case "id":
		return filterValue{kind: kindNumber, num: int64(env.ID)}
	case "date":
		return filterValue{kind: kindNumber, num: int64(env.Date)}
	case "message":
		return filterValue{kind: kindString, str: env.Message}
	case "media.name", "filename":
		return filterValue{kind: kindString, str: env.MediaName}
	case "media.size", "size":
		return filterValue{kind: kindNumber, num: env.MediaSize}
	case "media.dc", "dc":
		return filterValue{kind: kindNumber, num: int64(env.MediaDC)}
	default:
		return filterValue{}
	}
}

type compareNode struct {
	op          string
	left, right filterNode
}

func (n compareNode) eval(env FilterEnv) filterValue {
	l := n.left.eval(env)
	r := n.right.eval(env)
	res := compareValues(n.op, l, r)
	if res {
		return filterValue{kind: kindBool, num: 1}
	}
	return filterValue{kind: kindBool}
}

func compareValues(op string, l, r filterValue) bool {
	// 任一侧是字符串时按字符串比较。
	if l.kind == kindString || r.kind == kindString {
		ls, rs := l.str, r.str
		switch op {
		case "==":
			return ls == rs
		case "!=":
			return ls != rs
		case "contains":
			return strings.Contains(ls, rs)
		case "startsWith":
			return strings.HasPrefix(ls, rs)
		case "endsWith":
			return strings.HasSuffix(ls, rs)
		case ">":
			return ls > rs
		case "<":
			return ls < rs
		case ">=":
			return ls >= rs
		case "<=":
			return ls <= rs
		default:
			return false
		}
	}

	switch op {
	case "==":
		return l.num == r.num
	case "!=":
		return l.num != r.num
	case ">":
		return l.num > r.num
	case "<":
		return l.num < r.num
	case ">=":
		return l.num >= r.num
	case "<=":
		return l.num <= r.num
	default:
		return false
	}
}

type filterParser struct {
	tokens []filterToken
	pos    int
	raw    string
}

func (p *filterParser) peek() (filterToken, bool) {
	if p.pos >= len(p.tokens) {
		return filterToken{}, false
	}
	return p.tokens[p.pos], true
}

func (p *filterParser) parseOr() (filterNode, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for {
		tok, ok := p.peek()
		if !ok || tok.kind != "or" {
			return left, nil
		}
		p.pos++
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = orNode{left: left, right: right}
	}
}

func (p *filterParser) parseAnd() (filterNode, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for {
		tok, ok := p.peek()
		if !ok || tok.kind != "and" {
			return left, nil
		}
		p.pos++
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		left = andNode{left: left, right: right}
	}
}

func (p *filterParser) parseUnary() (filterNode, error) {
	tok, ok := p.peek()
	if !ok {
		return nil, fmt.Errorf("过滤表达式不完整")
	}
	switch tok.kind {
	case "not":
		p.pos++
		inner, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return notNode{inner: inner}, nil
	case "lparen":
		p.pos++
		inner, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if next, ok := p.peek(); !ok || next.kind != "rparen" {
			return nil, fmt.Errorf("括号没有闭合")
		}
		p.pos++
		return inner, nil
	default:
		return p.parseComparison()
	}
}

func (p *filterParser) parseComparison() (filterNode, error) {
	left, err := p.parseOperand()
	if err != nil {
		return nil, err
	}
	tok, ok := p.peek()
	if !ok {
		return left, nil
	}
	op := strings.ToLower(tok.text)
	switch op {
	case "==", "!=", ">", "<", ">=", "<=", "contains", "startswith", "endswith":
		p.pos++
		right, err := p.parseOperand()
		if err != nil {
			return nil, err
		}
		if op == "startswith" {
			op = "startsWith"
		}
		if op == "endswith" {
			op = "endsWith"
		}
		return compareNode{op: op, left: left, right: right}, nil
	default:
		return left, nil
	}
}

func (p *filterParser) parseOperand() (filterNode, error) {
	tok, ok := p.peek()
	if !ok {
		return nil, fmt.Errorf("过滤器缺少操作数")
	}
	p.pos++
	switch tok.kind {
	case "string":
		return constNode{val: filterValue{kind: kindString, str: tok.text}}, nil
	case "number":
		return constNode{val: filterValue{kind: kindNumber, num: tok.num}}, nil
	case "ident":
		switch strings.ToLower(tok.text) {
		case "true":
			return constNode{val: filterValue{kind: kindBool, num: 1}}, nil
		case "false":
			return constNode{val: filterValue{kind: kindBool}}, nil
		}
		if !isKnownFilterField(tok.text) {
			return nil, fmt.Errorf("不支持的字段 %s，可用字段：%s",
				tok.text, strings.Join(FilterFields(), ", "))
		}
		return fieldNode{name: tok.text}, nil
	default:
		return nil, fmt.Errorf("过滤表达式里出现了意外的符号：%s", tok.text)
	}
}

func isKnownFilterField(name string) bool {
	switch strings.ToLower(name) {
	case "id", "date", "message", "media.name", "filename",
		"media.size", "size", "media.dc", "dc":
		return true
	default:
		return false
	}
}