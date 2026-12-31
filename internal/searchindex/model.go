// Package searchindex 是 v0.3.0「双来源影视资源发现」的独立索引库（search_index.db）。
//
// 它与 GUI 的 history.db 完全分离：history.db 记录「下载过什么」，本库记录
// 「发现过什么、来自哪里」。分离的理由是写入频率与体量都不同（采集是高频写），
// 混库会与下载历史/治理巡检抢 SQLite 写锁。
//
// # 三层身份（不可合并的三件事）
//
//  1. content_key —— **媒体内容身份**。只有 DocumentID 相同才算「同一个文件」
//     （doc:<documentID>）。Telegram 的 DocumentID 在转发时保持不变，是唯一可信的
//     强关联依据。拿不到 DocumentID 时（网页/预览路径）只能算「疑似」，
//     用 suspect_key（nm:<sha1(归一标题|大小|MIME)>）表达，**它不进 content_key，
//     也不能据此合并或删源**。
//  2. episode_key —— **作品+季+集的身份**（<归一标题>#S<季>E<集>）。它用于聚合展示，
//     不表示同一文件：同一集的高清/标清/不同编码/不同字幕版本必须并存。
//  3. resource_source —— **来源身份**（频道 + 消息 ID）。一条资源可以来自多个频道，
//     一个频道消息也可以承载多个资源（相册）。
//
// # 三条不变式（写死在代码里，不允许被「优化」掉）
//
//	I1. 同 episode_key ≠ 同一文件：聚合展示只做「归组」，不合并行、不删行。
//	I2. 不同清晰度/编码/字幕版本必须并存：quality/codec/subtitle 参与区分，
//	    绝不以「标题相同」为由删掉其中一条。
//	I3. 聚合展示不得删除任何 resource_source 行：来源消失只能 alive=0 标记。
package searchindex

import (
	"crypto/sha1"
	"encoding/hex"
	"strconv"
	"strings"
	"unicode"
)

// SourceKind 是来源类型（Phase A 定稿：双来源独立管理，共用采集引擎）。
type SourceKind string

const (
	// SourceJoined 账号已加入的频道/群：走 MTProto 历史扫描。
	SourceJoined SourceKind = "joined_channel"
	// SourceSearch 未加入的公开频道：resolveUsername 后直接读历史（仅广播频道可行）。
	SourceSearch SourceKind = "search_channel"
)

// Valid 判断来源类型是否合法。
func (k SourceKind) Valid() bool {
	return k == SourceJoined || k == SourceSearch
}

// AccessStatus 是「这个源当前能否读到消息」的真实结论。
//
// Phase B 实测（C:\Users\Public\phaseB\h1-result.txt）：
//   - 未加入的**广播频道**：readable（@durov count=510 读到 504 条；@telegram 带 doc 元信息）
//   - 未加入的**群(megagroup)**：join_required（@tdlibchat count=137794 但消息 0 条）
//   - 私有 t.me/c 且无 accessHash：invalid（CHANNEL_INVALID）
type AccessStatus string

const (
	AccessUnknown      AccessStatus = "unknown"
	AccessReadable     AccessStatus = "readable"
	AccessJoinRequired AccessStatus = "join_required"
	AccessPrivate      AccessStatus = "private"
	AccessInvalid      AccessStatus = "invalid"
)

// ParseStatus 是「消息是否已被解析成资源」的状态（与资源状态、下载状态分开）。
type ParseStatus string

const (
	ParsePending ParseStatus = "pending"
	ParseOK      ParseStatus = "parsed"
	ParseSkip    ParseStatus = "skipped"
	ParseFailed  ParseStatus = "failed"
)

// ResourceStatus 是资源本身的可获得性。
type ResourceStatus string

const (
	ResDiscovered   ResourceStatus = "discovered"
	ResParsed       ResourceStatus = "parsed"
	ResAccessible   ResourceStatus = "accessible"
	ResDownloadable ResourceStatus = "downloadable"
	ResUnavailable  ResourceStatus = "unavailable"
)

// DownloadStatus 是下载状态（Phase B 只落状态，不下载）。
type DownloadStatus string

const (
	DlNone        DownloadStatus = "none"
	DlQueued      DownloadStatus = "queued"
	DlDownloading DownloadStatus = "downloading"
	DlDownloaded  DownloadStatus = "downloaded"
	DlFailed      DownloadStatus = "failed"
)

// SourceChannel 是一个来源频道（双来源共用一张表，靠 kind 区分）。
type SourceChannel struct {
	ID           string       `json:"id"`
	Kind         SourceKind   `json:"kind"`
	Ref          string       `json:"ref"`
	ChatID       int64        `json:"chatId"`
	AccessHash   int64        `json:"-"`
	Username     string       `json:"username"`
	Title        string       `json:"title"`
	ChatKind     string       `json:"chatKind"` // broadcast|megagroup|group|user|bot
	Enabled      bool         `json:"enabled"`
	AccessStatus AccessStatus `json:"accessStatus"`
	CrawlMode    string       `json:"crawlMode"`
	CrawlPages   int          `json:"crawlPages"`
	IntervalMin  int          `json:"intervalMin"`
	LastCrawlAt  string       `json:"lastCrawlAt"`
	LastStatus   string       `json:"lastStatus"`
	CursorTop    int          `json:"cursorTop"`
	CursorOldest int          `json:"cursorOldest"`
	AddedAt      string       `json:"addedAt"`
	UpdatedAt    string       `json:"updatedAt"`
}

// IndexedMessage 是一条已采集的消息。
type IndexedMessage struct {
	SourceID   string
	ChatID     int64
	MessageID  int
	Date       int64
	Kind       string
	DocumentID int64
	Size       int64
	Mime       string
	Name       string
	Caption    string
	GroupedID  int64
	Duration   int
	Width      int
	Height     int
	FwdChatID  int64
	FwdName    string
	FwdMsgID   int
	EditDate   int64
	Deleted    bool
	Parse      ParseStatus
	ContentKey string
	IndexedAt  string
}

// Resource 是一条「发现的资源」（一部剧的一集、一个文件）。
type Resource struct {
	ID             string
	ContentKey     string // doc:<id>，可为空（无 DocumentID）
	SuspectKey     string // nm:<sha1>，仅标记疑似
	EpisodeKey     string
	Title          string
	NormTitle      string
	Season         int
	Episode        int
	Quality        string
	Codec          string
	Subtitle       string
	Kind           string
	Size           int64
	Mime           string
	DocumentID     int64
	SourceCount    int
	Parse          ParseStatus
	ResourceStatus ResourceStatus
	DownloadStatus DownloadStatus
	FirstSeenAt    string
	LastSeenAt     string
}

// ResourceSource 是「资源 × 来源」的一条具体证据（频道 + 消息）。
type ResourceSource struct {
	ResourceID string
	SourceID   string
	ChatID     int64
	MessageID  int
	DocumentID int64
	Size       int64
	Name       string
	Caption    string
	Link       string
	SeenAt     string
	Alive      bool
}

// CrawlState 记录一次采集的进度（断点续采）。
type CrawlState struct {
	SourceID   string
	Phase      string
	NextOffset int
	Scanned    int
	Parsed     int
	Resources  int
	StartedAt  string
	UpdatedAt  string
	Note       string
}

// ContentKeyDoc 生成内容强关联键；documentID<=0 时返回空串（表示「内容身份未知」）。
func ContentKeyDoc(documentID int64) string {
	if documentID <= 0 {
		return ""
	}
	return "doc:" + strconv.FormatInt(documentID, 10)
}

// SuspectKey 生成「疑似重复」标记；它**不是**内容身份，不能用于合并。
// size<=0 时返回空串（没有大小就没有可比性）。
func SuspectKey(title string, size int64, mime string) string {
	if size <= 0 {
		return ""
	}
	sum := sha1.Sum([]byte(NormalizeTitle(title) + "|" + strconv.FormatInt(size, 10) + "|" + strings.ToLower(strings.TrimSpace(mime))))
	return "nm:" + hex.EncodeToString(sum[:])
}

// EpisodeKey 生成「作品+季+集」键；标题为空时返回空串（不能只凭集数聚合）。
func EpisodeKey(normTitle string, season, episode int) string {
	if normTitle == "" {
		return ""
	}
	return normTitle + "#S" + strconv.Itoa(season) + "E" + strconv.Itoa(episode)
}

// NormalizeTitle 归一化标题：全角转半角、去空白与常见标点、转小写。
// 只用于「找同名的疑似/聚合线索」，不用于判定文件相同。
func NormalizeTitle(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		// 全角 → 半角（ASCII 区）
		if r >= 0xFF01 && r <= 0xFF5E {
			r -= 0xFEE0
		}
		if r == 0x3000 { // 全角空格
			continue
		}
		if unicode.IsSpace(r) {
			continue
		}
		switch r {
		case '.', ',', '，', '。', '、', '·', '-', '_', '—', '–', ':', '：', ';', '；',
			'!', '！', '?', '？', '(', ')', '（', '）', '[', ']', '【', '】', '{', '}',
			'"', '\'', '“', '”', '‘', '’', '《', '》', '<', '>', '/', '\\', '|', '+', '*', '#', '~':
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}
