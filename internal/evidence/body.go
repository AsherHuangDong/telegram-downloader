package evidence

// 本文件是快照正文的「深校验」：光有合法 JSON 不算合格，还要逐字段验结构、
// 验计数口径是否自相矛盾。任何一条不过都返回问题项，由调用方判 VALIDATION_FAILED。
//
// 覆盖两类东西：
//  1. 结构：必填项、字段类型（整数字段不许写成字符串/小数）、kind/readMode/status 枚举、
//     hits 每条命中及其 album 里每条媒体的字段类型；
//  2. 口径一致：total / scanned / hasMore 与 hits 条数不能互相矛盾
//     （相册展开补出来的成员不计入「服务端命中条数」，见 effectiveHits）。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// joinProblems 把问题项拼成一行（只列前几条，避免错误信息过长）。
func joinProblems(problems []string) string {
	const maxShown = 5
	if len(problems) <= maxShown {
		return strings.Join(problems, "; ")
	}
	return strings.Join(problems[:maxShown], "; ") + fmt.Sprintf(" …（共 %d 条）", len(problems))
}

// ValidateBody 深校验快照正文；header 是快照头区 Meta，用于和正文 meta 交叉对齐。
// 返回空切片表示合格；每条问题都带字段路径（body.xxx / body[i].page.xxx）。
func ValidateBody(body []byte, header Meta) []string {
	root, err := decodeBody(body)
	if err != nil {
		return []string{"body: 正文不可解析: " + err.Error()}
	}

	c := &checker{}
	switch v := root.(type) {
	case map[string]any:
		c.page(v, "body", true, header)
	case []any:
		if len(v) == 0 {
			c.addf("body", "批量结果不能是空数组")
		}
		for i, item := range v {
			path := fmt.Sprintf("body[%d]", i)
			m, ok := item.(map[string]any)
			if !ok {
				c.addf(path, "批量条目必须是对象")
				continue
			}
			if page, has := m["page"]; has {
				pm, ok := page.(map[string]any)
				if !ok {
					c.addf(path+".page", "必须是对象")
					continue
				}
				c.page(pm, path+".page", true, header)
				continue
			}
			if _, has := m["hits"]; has {
				// 直连批量：page 字段直接摊在条目上，ok=false 的条目可以没有 page。
				c.page(m, path, false, header)
				continue
			}
			if _, has := m["ok"]; !has {
				c.addf(path, "批量条目既没有 page 也没有 hits，也缺 ok")
			}
		}
	default:
		c.addf("body", "顶层必须是对象（单条搜索）或数组（批量）")
	}
	return c.problems
}

// checker 收集问题项。
type checker struct{ problems []string }

func (c *checker) addf(path, format string, args ...any) {
	c.problems = append(c.problems, path+": "+fmt.Sprintf(format, args...))
}

// decodeBody 严格解 JSON：不许尾部有多余内容。
func decodeBody(body []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("JSON 之后还有多余内容")
	}
	return root, nil
}

// page 校验一份「搜索结果页」。strict=true 时要求单条搜索的全部必填字段。
func (c *checker) page(m map[string]any, path string, strict bool, header Meta) {
	if strict {
		c.stringField(m, path, "chatTitle", true)
		c.intField(m, path, "chatId", true)
		c.stringField(m, path, "query", true)
		if kind, ok := c.stringField(m, path, "kind", true); ok {
			c.enumField(path+".kind", kind, []string{"all", "media", "photo", "document"})
		}
	}
	total, hasTotal := c.intField(m, path, "total", strict)
	scanned, hasScanned := c.intField(m, path, "scanned", strict)
	if hasTotal && total < 0 {
		c.adf(path+".total", "不能为负数（实际 %d）", total)
	}
	if hasScanned && scanned < 0 {
		c.adf(path+".scanned", "不能为负数（实际 %d）", scanned)
	}
	hasMore, hasHasMore := c.boolField(m, path, "hasMore", strict)

	// hits：必填数组，每条命中逐项验。
	rawHits, hasHits := m["hits"]
	var hits []any
	if !hasHits {
		if strict {
			c.adf(path+".hits", "必填字段缺失")
		}
	} else if list, ok := rawHits.([]any); !ok {
		c.adf(path+".hits", "必须是数组")
	} else {
		hits = list
		for i, h := range hits {
			c.hit(h, fmt.Sprintf("%s.hits[%d]", path, i))
		}
	}

	// 计数口径：hits 里由相册展开补出来的成员不算「服务端命中」，先扣掉再比。
	extra := albumExtra(hits)
	eff := int64(len(hits)) - extra
	if eff < 0 {
		eff = 0
	}
	if hasTotal && total > 0 && eff > total {
		c.adf(path+".hits", "条数 %d（扣除相册展开 %d）超过 total %d", len(hits), extra, total)
	}
	if len(hits) > 0 && hasScanned && scanned == 0 {
		c.adf(path+".scanned", "有 %d 条命中却声称扫描了 0 条消息", len(hits))
	}
	if hasHasMore && hasMore && hasTotal && total > 0 && eff >= total {
		c.adf(path+".hasMore", "声称还有下一页，但命中条数已达 total %d", total)
	}

	// pages / nextCursor 是多页合并（旧模式 -pages / -cursor，2026-12-31）才有的字段：
	// 直连与只读接口的快照正文没有它们，所以是**可选**；一旦出现就验类型与自洽，
	// 免得「写到 hasMore=true 却没给游标」这种半截结果被当成功。
	if pages, ok := c.intField(m, path, "pages", false); ok && pages < 1 {
		c.adf(path+".pages", "至少为 1（实际 %d）", pages)
	}
	if next, ok := c.stringField(m, path, "nextCursor", false); ok {
		if hasHasMore {
			switch {
			case hasMore && next == "":
				c.adf(path+".nextCursor", "hasMore 为 true 却没给下一页游标")
			case !hasMore && next != "":
				c.adf(path+".nextCursor", "hasMore 为 false 却给了游标 %q（调用方会以为还能翻）", next)
			}
		}
		if next != "" && strings.Count(next, "|") != 3 {
			c.adf(path+".nextCursor", "游标应为四段 rate|peerId|peerKind|offsetId（实际 %q）", next)
		}
	}

	// meta 块：与头区交叉对齐。
	if rawMeta, has := m["meta"]; !has {
		if strict {
			c.adf(path+".meta", "必填字段缺失")
		}
	} else if mm, ok := rawMeta.(map[string]any); !ok {
		c.adf(path+".meta", "必须是对象")
	} else {
		c.meta(mm, path+".meta", strict, header)
	}
}

// meta 校验正文 meta 块。
func (c *checker) meta(m map[string]any, path string, strict bool, header Meta) {
	if mode, ok := c.stringField(m, path, "readMode", strict); ok {
		c.enumField(path+".readMode", mode, ReadModes())
	}
	c.boolField(m, path, "databaseLocked", strict)
	if at, ok := c.stringField(m, path, "readAt", strict); ok && at == "" {
		c.adf(path+".readAt", "不能为空")
	}
	status, hasStatus := c.stringField(m, path, "status", strict)
	if hasStatus {
		c.enumField(path+".status", status, StatusCodes())
		if header.Status != "" && status != header.Status {
			c.adf(path+".status", "正文记录 %q，头区记录 %q，两处不一致", status, header.Status)
		}
	}
	// errorCode：成功态必须为 null/缺省，非成功态必须与 status 同值。
	if raw, has := m["errorCode"]; has {
		switch v := raw.(type) {
		case nil:
			if hasStatus && status != StatusSuccess {
				c.adf(path+".errorCode", "非成功态 %s 必须是同值错误码，实际为 null", status)
			}
		case string:
			if hasStatus && status == StatusSuccess {
				c.adf(path+".errorCode", "成功态不应带错误码（实际 %q）", v)
			} else if hasStatus && v != status {
				c.adf(path+".errorCode", "与 status %q 不同值（实际 %q）", status, v)
			}
		default:
			c.adf(path+".errorCode", "必须是字符串或 null")
		}
	} else if hasStatus && status != StatusSuccess {
		c.adf(path+".errorCode", "非成功态 %s 缺 errorCode", status)
	}
	if raw, has := m["dataAgeSeconds"]; has && raw != nil {
		if n, ok := asInt(raw); ok {
			if n < 0 {
				c.adf(path+".dataAgeSeconds", "不能为负数")
			}
		} else {
			c.adf(path+".dataAgeSeconds", "必须是整数或 null")
		}
	}
	if raw, has := m["warnings"]; has && raw != nil {
		list, ok := raw.([]any)
		if !ok {
			c.adf(path+".warnings", "必须是字符串数组")
		} else {
			for i, w := range list {
				if _, ok := w.(string); !ok {
					c.adf(fmt.Sprintf("%s.warnings[%d]", path, i), "必须是字符串")
				}
			}
		}
	}
}

// hit 校验一条命中。
func (c *checker) hit(v any, path string) {
	m, ok := v.(map[string]any)
	if !ok {
		c.adf(path, "必须是对象")
		return
	}
	c.intField(m, path, "id", true)
	c.stringField(m, path, "text", true)
	c.intField(m, path, "date", true)
	c.intField(m, path, "groupedId", true)
	c.intField(m, path, "chatId", false)
	c.stringField(m, path, "chatTitle", false)
	c.stringField(m, path, "chatUsername", false)
	c.stringField(m, path, "chatKind", false)

	rawAlbum, has := m["album"]
	if !has {
		c.adf(path+".album", "必填字段缺失")
		return
	}
	album, ok := rawAlbum.([]any)
	if !ok {
		c.adf(path+".album", "必须是数组")
		return
	}
	for i, item := range album {
		c.media(item, fmt.Sprintf("%s.album[%d]", path, i))
	}
}

// media 校验相册里的一条媒体。
func (c *checker) media(v any, path string) {
	m, ok := v.(map[string]any)
	if !ok {
		c.adf(path, "必须是对象")
		return
	}
	c.intField(m, path, "id", false)
	c.stringField(m, path, "kind", false)
	c.stringField(m, path, "file", false)
	c.stringField(m, path, "ext", false)
	c.intField(m, path, "size", false)
	c.intField(m, path, "duration", false)
	c.intField(m, path, "width", false)
	c.intField(m, path, "height", false)
	c.stringField(m, path, "text", false)
}

// stringField 取字符串字段：required 时缺失/为空都要报。
func (c *checker) stringField(m map[string]any, path, key string, required bool) (string, bool) {
	raw, has := m[key]
	if !has {
		if required {
			c.adf(path+"."+key, "必填字段缺失")
		}
		return "", false
	}
	s, ok := raw.(string)
	if !ok {
		c.adf(path+"."+key, "必须是字符串")
		return "", false
	}
	return s, true
}

// intField 取整数字段：json.Number 且必须是整数，浮点/字符串一律判错。
func (c *checker) intField(m map[string]any, path, key string, required bool) (int64, bool) {
	raw, has := m[key]
	if !has {
		if required {
			c.adf(path+"."+key, "必填字段缺失")
		}
		return 0, false
	}
	n, ok := asInt(raw)
	if !ok {
		c.adf(path+"."+key, "必须是整数")
		return 0, false
	}
	return n, true
}

// boolField 取布尔字段。
func (c *checker) boolField(m map[string]any, path, key string, required bool) (bool, bool) {
	raw, has := m[key]
	if !has {
		if required {
			c.adf(path+"."+key, "必填字段缺失")
		}
		return false, false
	}
	b, ok := raw.(bool)
	if !ok {
		c.adf(path+"."+key, "必须是布尔值")
		return false, false
	}
	return b, true
}

// enumField 判断取值是否在允许集合内。
func (c *checker) enumField(path, v string, allowed []string) {
	for _, a := range allowed {
		if a == v {
			return
		}
	}
	c.adf(path, "值 %q 不在 %v 内", v, allowed)
}

// adf 是 addf 的简写。
func (c *checker) adf(path, format string, args ...any) { c.addf(path, format, args...) }

// asInt 把 json.Number 转成 int64，非整数返回 false。
func asInt(raw any) (int64, bool) {
	num, ok := raw.(json.Number)
	if !ok {
		return 0, false
	}
	if n, err := num.Int64(); err == nil {
		return n, true
	}
	f, err := num.Float64()
	if err != nil || math.Trunc(f) != f || f < math.MinInt64 || f > math.MaxInt64 {
		return 0, false
	}
	return int64(f), true
}

// albumExtra 统计「相册展开补出来的成员数」：每条带 groupedId 的命中，album 里
// 除它自己之外的成员都不来自服务端本页命中，算作展开补出来的。
func albumExtra(hits []any) int64 {
	var extra int64
	for _, h := range hits {
		m, ok := h.(map[string]any)
		if !ok {
			continue
		}
		grouped, ok := asInt(m["groupedId"])
		if !ok || grouped == 0 {
			continue
		}
		album, ok := m["album"].([]any)
		if !ok || len(album) <= 1 {
			continue
		}
		extra += int64(len(album) - 1)
	}
	return extra
}
