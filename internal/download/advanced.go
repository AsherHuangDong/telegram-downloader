package download

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gabriel-vasile/mimetype"
	"github.com/iyear/tdl/core/tmedia"

	"github.com/pczx/telegram-downloader/internal/naming"
)

// AdvancedOptions 是 tdl 下载参数在本应用里的对应集合。
//
// 这些选项都来自 `tdl download` 的 flag，对齐关系见 docs/Phase7-对齐tdl功能.md：
//   - Template   ← --template
//   - Include    ← -i/--include
//   - Exclude    ← -e/--exclude
//   - SkipSame   ← --skip-same
//   - RewriteExt ← --rewrite-ext
type AdvancedOptions struct {
	// Template 文件名模板，空表示沿用「原始名/自定义名」的老规则。
	Template string `json:"template"`
	// Include 扩展名白名单（不含点，大小写不敏感）。
	Include []string `json:"include"`
	// Exclude 扩展名黑名单（与 Include 互斥，同时给时以 Include 为准）。
	Exclude []string `json:"exclude"`
	// SkipSame 跳过「同名（去扩展）+ 同大小」的已有文件。
	SkipSame bool `json:"skipSame"`
	// RewriteExt 按文件头 MIME 纠正扩展名。
	RewriteExt bool `json:"rewriteExt"`
	// Dedupe 同内容只存一份：本地已有同一份文件（document_id 相同）时不再走网络，
	// 直接硬链接 / 复制到目标位置，历史里记一句「秒传」。
	Dedupe bool `json:"dedupe"`
}

// SetAdvanced 更新高级下载选项（对之后发起的下载生效）。
func (m *Manager) SetAdvanced(opts AdvancedOptions) {
	m.cfgMu.Lock()
	m.template = strings.TrimSpace(opts.Template)
	m.include = normalizeExtList(opts.Include)
	m.exclude = normalizeExtList(opts.Exclude)
	m.skipSame = opts.SkipSame
	m.rewriteExt = opts.RewriteExt
	m.dedupe = opts.Dedupe
	m.cfgMu.Unlock()
}

// advanced 读取当前高级选项。
func (m *Manager) advanced() AdvancedOptions {
	m.cfgMu.RLock()
	defer m.cfgMu.RUnlock()
	return AdvancedOptions{
		Template:   m.template,
		Include:    append([]string(nil), m.include...),
		Exclude:    append([]string(nil), m.exclude...),
		SkipSame:   m.skipSame,
		RewriteExt: m.rewriteExt,
		Dedupe:     m.dedupe,
	}
}

// skipSameOn 读取「同名同大小跳过」开关。
func (m *Manager) skipSameOn() bool {
	m.cfgMu.RLock()
	defer m.cfgMu.RUnlock()
	return m.skipSame
}

// rewriteExtOn 读取「按 MIME 纠正扩展名」开关。
func (m *Manager) rewriteExtOn() bool {
	m.cfgMu.RLock()
	defer m.cfgMu.RUnlock()
	return m.rewriteExt
}

// dedupeOn 读取「同内容只存一份（秒传）」开关。
func (m *Manager) dedupeOn() bool {
	m.cfgMu.RLock()
	defer m.cfgMu.RUnlock()
	return m.dedupe
}

// normalizeExtList 统一扩展名写法：去点、小写、去空白。
func normalizeExtList(list []string) []string {
	out := make([]string, 0, len(list))
	for _, raw := range list {
		// 支持 "mp4,mp3" 这种一笔写进来的形式。
		for _, part := range strings.Split(raw, ",") {
			ext := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), ".")))
			if ext == "" {
				continue
			}
			out = append(out, ext)
		}
	}
	return out
}

// extOf 取文件名的扩展名（小写、不含点）。
func extOf(name string) string {
	return strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
}

// extAllowed 按白/黑名单判断扩展名是否放行。
//
// 与 tdl 一致：只看文件名，不看 MIME；两者都配时白名单优先。
func extAllowed(name string, include, exclude []string) bool {
	ext := extOf(name)
	if len(include) > 0 {
		for _, want := range include {
			if ext == want {
				return true
			}
		}
		return false
	}
	if len(exclude) > 0 {
		for _, ban := range exclude {
			if ext == ban {
				return false
			}
		}
	}
	return true
}

// FilterItems 按扩展名白/黑名单过滤待下载条目。
func (m *Manager) FilterItems(items []ItemSpec) []ItemSpec {
	adv := m.advanced()
	if len(adv.Include) == 0 && len(adv.Exclude) == 0 {
		return items
	}
	out := make([]ItemSpec, 0, len(items))
	for _, item := range items {
		if extAllowed(item.OriginalName, adv.Include, adv.Exclude) {
			out = append(out, item)
		}
	}
	return out
}

// saveNameFor 决定落盘文件名：自定义名 > 模板 > 原始名。
func (m *Manager) saveNameFor(item ItemSpec, media *tmedia.Media) string {
	original := strings.TrimSpace(media.Name)
	if original == "" {
		// 图片等没有服务端文件名：先造一个，保证模板至少有 FileName 可用。
		original = "file_" + itoa(item.MessageID)
	}

	if strings.TrimSpace(item.CustomName) != "" {
		return ResolveSaveName(media.Name, item.CustomName, item.MessageID)
	}

	adv := m.advanced()
	if adv.Template == "" {
		return ResolveSaveName(media.Name, "", item.MessageID)
	}

	rendered, err := naming.Render(adv.Template, naming.Data{
		DialogID:     item.ChatID,
		MessageID:    item.MessageID,
		MessageDate:  media.Date,
		FileName:     filepath.Base(original),
		FileCaption:  item.Caption,
		FileSize:     naming.DescribeSize(media.Size),
		DownloadDate: time.Now().Unix(),
	})
	if err != nil {
		// 模板写错不该让下载失败：退回原始文件名，并把原因记在任务上不可行，
		// 因此这里只做静默降级，模板错误在设置页保存时就已校验。
		rendered = original
	}

	name := SanitizeFileName(rendered)
	if name == "" {
		name = SanitizeFileName(original)
	}
	if name == "" {
		name = "file_" + itoa(item.MessageID)
	}

	// 模板没写扩展名时补上原始扩展名，避免产出没有扩展名的文件。
	if filepath.Ext(name) == "" {
		if ext := filepath.Ext(original); ext != "" {
			name += ext
		}
	}
	return name
}

// FindSameFile 查找「同名（去扩展）+ 同大小」的已有文件。
//
// 对应 tdl 的 --skip-same：模板里通常带 MessageID，不会撞名；
// 不带 ID 的模板（如 {{ .FileName }}）重跑时靠这个开关避免重复下载。
func FindSameFile(dir, name string, size int64) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}

	want := naming.StripExt(name)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		base := entry.Name()
		if strings.HasSuffix(strings.ToLower(base), TempExt) {
			continue
		}
		candidate := naming.StripExt(base)
		// "a (1)" 这种同名副本也视为同名。
		if candidate != want && !strings.HasPrefix(candidate, want+" (") {
			continue
		}
		info, statErr := entry.Info()
		if statErr != nil || info.Size() != size {
			continue
		}
		return filepath.Join(dir, base), true
	}
	return "", false
}

// rewriteExt 按文件头 MIME 纠正扩展名，对应 tdl 的 --rewrite-ext。
//
// 返回纠正后的文件名（不需要纠正时返回原名）。
// 已知副作用与 tdl 一致：apk 这类其实是 zip 的文件会被改成 .zip。
func rewriteExt(path, name string) string {
	detected, err := mimetype.DetectFile(path)
	if err != nil {
		return name
	}
	ext := strings.TrimPrefix(detected.Extension(), ".")
	if ext == "" {
		return name
	}
	current := extOf(name)
	if current == ext {
		return name
	}
	// 只在这两类情况下改：原先没有扩展名，或者 MIME 与扩展名明显不一致。
	stem := naming.StripExt(name)
	if stem == "" {
		return name
	}
	return stem + "." + ext
}