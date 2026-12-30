// Package evidence 负责「结果快照文件」的落盘与回读校验。
//
// 背景：tgsearch 把一次搜索结果写成 JSON 文件交给外部脚本（追更管家等）。
// 这个文件在调用方眼里就是一份「快照」：中途断电、被截断、被改写后，调用方
// 不能把它当成一份可信的成功结果继续用。
//
// 本包只做三件事：
//  1. 原子落盘：正文与头区元信息合并在同一个文件里，写同目录临时文件、fsync
//     后做一次原子替换，不存在「正文已新、头区仍旧」的中间态；
//  2. 完整性指纹：SHA-256、字节数与运行元信息写在文件头部头区，随正文一起提交；
//  3. 先校验后解析：回读时先确认文件存在、头区可解析、正文非空、字节数与
//     指纹一致，任何一项不过都判非成功态，绝不允许回落到 SUCCESS。
//
// 本包不接触下载链路，也不写 session/kv.db，可被 CLI 与单测独立使用。
package evidence

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Magic 是快照文件首行的固定标识，用来把证据快照和普通 JSON 文件区分开。
const Magic = "# tgsearch-evidence v1"

// 七个统一状态码（与 tgsearch 的 readMeta 状态一一对齐）。
//
// 这里只放字符串常量，不依赖 CLI main 包，避免形成循环导入；
// 状态码的语义映射见 docs/evidence-schema.md。
const (
	// StatusSuccess 快照完整、可读、内容可信。
	StatusSuccess = "SUCCESS"
	// StatusPartialSuccess 结果来自只读快照兜底（会话库被占用），可用但非直连。
	StatusPartialSuccess = "PARTIAL_SUCCESS"
	// StatusDataStale 快照完整，但数据年龄超过调用方给定阈值。
	StatusDataStale = "DATA_STALE"
	// StatusResourceLocked 资源被其它进程独占，连读都读不到。
	StatusResourceLocked = "RESOURCE_LOCKED"
	// StatusResourceMissing 快照正文文件不存在。
	StatusResourceMissing = "RESOURCE_MISSING"
	// StatusValidationFailed 完整性校验未过：头区缺失/损坏、正文截断、字节被改写、指纹不符等。
	StatusValidationFailed = "VALIDATION_FAILED"
	// StatusUnknownError 未归类的读取错误。
	StatusUnknownError = "UNKNOWN_ERROR"
)

// Meta 是写在快照文件头区的运行元信息与完整性指纹。
//
// 文件布局（单文件，一次原子提交）：
//
//	# tgsearch-evidence v1          // 首行 Magic
//	{"tool":"tgsearch",...}         // 头区 Meta JSON（单行）
//	                                 // 空行分隔
//	<结果正文 JSON>                  // 正文
type Meta struct {
	// Tool 产出这份快照的工具名，固定 "tgsearch"。
	Tool string `json:"tool"`
	// Version 产出工具的版本号（internal/version.Version）。
	Version string `json:"version,omitempty"`
	// WrittenAt 快照落盘时刻，RFC3339 UTC。
	WrittenAt string `json:"writtenAt"`
	// Status 落盘时记录的读取状态（七态之一）。回读校验通过后原样带出。
	Status string `json:"status"`
	// ReadMode 读取路径：direct / local / snapshot。
	ReadMode string `json:"readMode,omitempty"`
	// SourceDBMtime 源会话库最后一次写入时间（RFC3339 UTC），仅 local/snapshot 模式有。
	SourceDBMtime string `json:"sourceDbMtime,omitempty"`
	// DataAgeSeconds 源库距今秒数，仅 local/snapshot 模式有。
	DataAgeSeconds *int64 `json:"dataAgeSeconds,omitempty"`
	// Warnings 非致命提醒。
	Warnings []string `json:"warnings,omitempty"`
	// SHA256 正文的十六进制 SHA-256，回读时必须与重算值一致。
	SHA256 string `json:"sha256"`
	// Size 正文字节数，回读时必须与实际长度一致。
	Size int64 `json:"size"`
}

// SnapError 把非成功态状态码挂在错误上，便于调用方用 errors.As 取码。
type SnapError struct {
	Code string
	Err  error
}

func (e *SnapError) Error() string {
	if e.Err == nil {
		return e.Code
	}
	return e.Code + ": " + e.Err.Error()
}

func (e *SnapError) Unwrap() error { return e.Err }

// ErrorCode 从错误里取出状态码；不是 SnapError 时返回空串。
func ErrorCode(err error) string {
	var se *SnapError
	if errors.As(err, &se) {
		return se.Code
	}
	return ""
}

// fail 构造一个带状态码的 SnapError。
func fail(code string, err error) error {
	return &SnapError{Code: code, Err: err}
}

// errInvalid 是头区/正文结构不合规的内部错误。
var errInvalid = errors.New("快照结构不合规")

// afterTmpHook 仅供测试注入：临时文件写完、尚未 rename 时调用。
// 返回非 nil 就模拟「这一步之后进程崩溃」，不做原子替换。
var afterTmpHook func(path string) error

// WriteSnapshot 原子落盘一份结果快照。
//
// 流程：正文与头区合并成单文件 → 在同目录写临时文件并 fsync → 一次原子替换
// 为正式文件。头区和正文在同一次 rename 里提交，要么都新、要么都旧，
// 不存在「正文已落新文件、头区还是旧的」可被读成 SUCCESS 的中间态。
//
// meta 里的 sha256 / size 由正文计算后覆盖写入；status 留空记 SUCCESS。
func WriteSnapshot(path string, body []byte, meta Meta) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fail(StatusUnknownError, err)
	}

	sum := sha256.Sum256(body)
	meta.SHA256 = hex.EncodeToString(sum[:])
	meta.Size = int64(len(body))
	if meta.WrittenAt == "" {
		meta.WrittenAt = time.Now().UTC().Format(time.RFC3339)
	}
	if meta.Status == "" {
		meta.Status = StatusSuccess
	}

	headerRaw, err := json.Marshal(meta)
	if err != nil {
		return fail(StatusUnknownError, err)
	}

	var buf bytes.Buffer
	buf.WriteString(Magic)
	buf.WriteByte('\n')
	buf.Write(headerRaw)
	buf.WriteByte('\n')
	buf.WriteByte('\n')
	buf.Write(body)
	content := buf.Bytes()

	tmpBody := path + ".tmp"
	if err := writeFileSync(tmpBody, content, 0o644); err != nil {
		return fail(StatusUnknownError, err)
	}

	// 测试注入点：临时文件已写但 rename 之前崩溃。
	if afterTmpHook != nil {
		if hookErr := afterTmpHook(tmpBody); hookErr != nil {
			_ = os.Remove(tmpBody)
			return fail(StatusUnknownError, hookErr)
		}
	}

	if err := atomicReplace(tmpBody, path); err != nil {
		_ = os.Remove(tmpBody)
		return fail(StatusUnknownError, err)
	}
	return nil
}

// Result 是回读一份快照的结果。
type Result struct {
	Body []byte
	Meta Meta
	// Status 是校验后给出的七态状态码；校验未过时为对应失败码。
	Status string
}

// ReadSnapshot 先校验后解析地回读一份快照。
//
// 校验顺序：文件存在 → 头区可解析 → 正文可读 → 正文非空 → 字节数一致 →
// SHA-256 一致。任一环节失败都返回非成功态，绝不返回 SUCCESS。
// 完整性校验通过后，状态码沿用 meta 里记录的状态（例如 DATA_STALE /
// PARTIAL_SUCCESS 不会被升级成 SUCCESS）。
func ReadSnapshot(path string) (*Result, error) {
	// 1. 文件是否存在、能不能 stat。
	if _, err := os.Stat(path); err != nil {
		return nil, fail(classifyReadErr(err), err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fail(classifyReadErr(err), err)
	}

	meta, body, err := ParseSnapshot(data)
	if err != nil {
		return nil, fail(StatusValidationFailed, err)
	}

	// 2. 空文件不可信。
	if len(body) == 0 {
		return nil, fail(StatusValidationFailed, errors.New("快照正文为空"))
	}
	// 3. 字节数比对。
	if meta.Size != int64(len(body)) {
		return nil, fail(StatusValidationFailed, errors.New("元信息记录的字节数与正文不符"))
	}
	// 4. 指纹比对。
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != meta.SHA256 {
		return nil, fail(StatusValidationFailed, errors.New("SHA-256 指纹不符"))
	}

	res := &Result{Body: body, Meta: meta}
	res.Status = meta.Status
	if res.Status == "" {
		res.Status = StatusSuccess
	}
	return res, nil
}

// ParseSnapshot 从字节内容里拆出头区 Meta 与正文，不做完整性校验。
// 供自查脚本等入口复用解析逻辑。
func ParseSnapshot(data []byte) (Meta, []byte, error) {
	nl1 := bytes.IndexByte(data, '\n')
	if nl1 < 0 {
		return Meta{}, nil, errInvalid
	}
	if string(data[:nl1]) != Magic {
		return Meta{}, nil, errInvalid
	}
	rest := data[nl1+1:]
	nl2 := bytes.IndexByte(rest, '\n')
	if nl2 < 0 {
		return Meta{}, nil, errInvalid
	}
	headerRaw := rest[:nl2]
	rest2 := rest[nl2+1:]
	if !bytes.HasPrefix(rest2, []byte("\n")) {
		return Meta{}, nil, errInvalid
	}
	body := rest2[1:]

	var meta Meta
	if err := json.Unmarshal(headerRaw, &meta); err != nil {
		return Meta{}, nil, err
	}
	return meta, body, nil
}

// classifyReadErr 把读取期错误归到七态：缺文件 → RESOURCE_MISSING，
// 权限/占用 → RESOURCE_LOCKED，其余 → UNKNOWN_ERROR。
func classifyReadErr(err error) string {
	switch {
	case os.IsNotExist(err):
		return StatusResourceMissing
	case os.IsPermission(err):
		return StatusResourceLocked
	default:
		return StatusUnknownError
	}
}

// writeFileSync 写临时文件并 fsync，保证内容真的落盘后再做替换。
func writeFileSync(path string, body []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(body); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// atomicReplace 同目录原子替换。临时文件与目标在同一目录，不跨盘；
// Windows 上 os.Rename 走 MoveFileEx(MOVEFILE_REPLACE_EXISTING)，可覆盖目标。
func atomicReplace(tmp, dst string) error {
	return os.Rename(tmp, dst)
}
