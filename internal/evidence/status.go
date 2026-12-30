package evidence

// 本文件是「七态状态码 / readMode / 头区必填字段」的唯一定义处。
//
// 以前状态码在 Go 常量、docs/evidence-schema.md 的表格、schemacheck 的正则三处
// 各写一遍，文档表格一改就抽不到，schema 自查静默失效。现在：
//
//   - 字符串字面量只出现在本文件；
//   - schemacheck 直接调用 StatusCodes() / ReadModes() / MetaRequiredFields()；
//   - 文档里的表格由 `go run ./cmd/schemacheck -print-tables` 生成，
//     `go run ./cmd/schemacheck -check-docs` 校验文档与代码一致。
//
// 状态码的语义映射见 docs/evidence-schema.md 第 2 节。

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

// StatusDoc 是状态码表格里的一行：代码里定义，文档表格由它生成。
type StatusDoc struct {
	// Code 状态码本体。
	Code string
	// Meaning 一句话含义。
	Meaning string
	// Trigger 典型触发条件。
	Trigger string
	// Retry 调用方该不该重试。
	Retry string
}

// statusDocs 是状态码表格的权威内容（docs/evidence-schema.md 第 2 节表格据此生成）。
var statusDocs = []StatusDoc{
	{StatusSuccess, "快照完整、可读、内容可信", "直连正常返回，或本地直连会话库正常读取", "—"},
	{StatusPartialSuccess, "结果来自只读快照兜底，可用但非直连", "会话库被下载器独占，已复制只读副本读取", "可重试；若直连恢复下轮即回到 `SUCCESS`"},
	{StatusDataStale, "快照完整，但数据年龄超过 `-stale-after` 阈值", "`sourceDbMtime` 距今秒数超过给定阈值", "一般不重试；按业务决定是否继续采信"},
	{StatusResourceLocked, "资源被其它进程独占，连读都读不到", "文件被对方以独占共享模式打开；或读取命中权限异常", "可退避后重试"},
	{StatusResourceMissing, "快照正文文件不存在", "结果文件被删除、路径错误", "不重试；检查输出路径"},
	{StatusValidationFailed, "完整性校验未过", "正文截断、字节被改写、指纹不符、头区缺失/损坏、字节数不符、空文件、正文结构不合规（hits 字段类型错、total/scanned/hasMore 与条数矛盾）、会话库本身损坏", "不重试；产物不可信，需重新生成"},
	{StatusUnknownError, "未归类的读取/序列化错误", "未列入上述分类的异常", "可重试；仍失败转人工排查"},
}

// StatusDocs 返回状态码表格的权威内容副本。
func StatusDocs() []StatusDoc { return append([]StatusDoc(nil), statusDocs...) }

// statusOrder 是状态码的权威顺序，文档表格按这个顺序排，不许另行排序。
var statusOrder = []string{
	StatusSuccess,
	StatusPartialSuccess,
	StatusDataStale,
	StatusResourceLocked,
	StatusResourceMissing,
	StatusValidationFailed,
	StatusUnknownError,
}

// StatusCodes 返回七态状态码的副本（按权威顺序）。
func StatusCodes() []string { return append([]string(nil), statusOrder...) }

// IsStatusCode 判断取值是否属于七态。
func IsStatusCode(v string) bool {
	for _, c := range statusOrder {
		if c == v {
			return true
		}
	}
	return false
}

// 读取路径三态。
const (
	// ReadModeDirect 走下载器进程内的只读接口。
	ReadModeDirect = "direct"
	// ReadModeLocal 本地直接打开会话库。
	ReadModeLocal = "local"
	// ReadModeSnapshot 会话库被占用，读只读副本。
	ReadModeSnapshot = "snapshot"
)

var readModes = []string{ReadModeDirect, ReadModeLocal, ReadModeSnapshot}

// ReadModes 返回读取路径三态的副本。
func ReadModes() []string { return append([]string(nil), readModes...) }

// IsReadMode 判断取值是否属于读取路径三态。
func IsReadMode(v string) bool {
	for _, m := range readModes {
		if m == v {
			return true
		}
	}
	return false
}

// metaRequiredFields 是快照头区 Meta 的必填字段（文档 4.1 的 required 以这里为准）。
var metaRequiredFields = []string{"tool", "writtenAt", "status", "sha256", "size"}

// MetaRequiredFields 返回头区必填字段的副本。
func MetaRequiredFields() []string { return append([]string(nil), metaRequiredFields...) }
