package main

// resources.go 是 v0.3.0「双来源资源发现」的命令行入口（Phase C4）。
//
// 为什么单独一个文件、而不是塞进 main.go：main.go 里的 11 个 flag 与它们的 JSON 形状
// 被外部脚本（视频追更管家 OMIYRA）当成契约在用，一个字段都不能动；资源子命令是**并行的
// 第二套模式**（-mode resources），必须能在不改动原搜索链路的前提下独立演进。
//
// 分层纪律：
//   - 这里不写 INSERT / UPDATE / DELETE —— 所有写库走 internal/searchindex.Store（C3 的
//     页级事务 + C4 的候选池 CRUD）；
//   - 一次进程只建一个 Telegram client，且只在 crawl / probe 这两个需要真连接的动作里建；
//   - 采集前必须先 acquirePeer 现场拿 peer，**绝不读 source_channels.access_hash**。
//
// 退出码（稳定契约，脚本靠它分流）：
//
//	0 成功 / 1 一般失败 / 2 kv.db 被 GUI 独占 / 3 频道需先加入（private）
//	4 频道无效（invalid） / 5 会话语义无法解析（unresolvable）
import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/pczx/telegram-downloader/internal/appcfg"
	"github.com/pczx/telegram-downloader/internal/searchindex"
)

const (
	exitOK               = 0
	exitFail             = 1
	exitKvLocked         = 2
	exitPeerPrivate      = 3
	exitPeerInvalid      = 4
	exitPeerUnresolvable = 5
)

// 资源子命令的动作名。
const (
	actCrawl      = "crawl"
	actSources    = "sources"
	actCandidates = "candidates"
	actProbe      = "probe"
	actConfirm    = "confirm"
	actStats      = "stats"
	actPrune      = "prune"
)

// resFlags 是 -mode resources 用到的全部参数（flag 本体在 main.go 注册）。
type resFlags struct {
	action     string
	source     string
	ref        string
	note       string
	dbPath     string
	sessionDir string
	out        string
	all        bool
	confirm    bool
	timeout    int
}

// sourceOut 是 -action sources 的一行。
type sourceOut struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Ref           string `json:"ref"`
	Title         string `json:"title"`
	AccessStatus  string `json:"accessStatus"`
	Enabled       bool   `json:"enabled"`
	RetryCount    int    `json:"retryCount"`
	NextRetryAt   string `json:"nextRetryAt"`
	LastErrorKind string `json:"lastErrorKind"`
}

// crawlOut 是一轮采集的结果（契约字段与 C3 的 CrawlResult 一一对应，另加失败诊断）。
type crawlOut struct {
	SourceID   string `json:"sourceId"`
	Pages      int    `json:"pages"`
	Messages   int    `json:"messages"`
	Inserted   int    `json:"inserted"`
	Updated    int    `json:"updated"`
	Resources  int    `json:"resources"`
	Hints      int    `json:"hints"`
	Stopped    string `json:"stopped"`
	NextOffset int64  `json:"nextOffset"`
	// AccessStatus / LastErrorKind 只在失败时出现（private / invalid / unresolvable）。
	AccessStatus  string `json:"accessStatus,omitempty"`
	LastErrorKind string `json:"lastErrorKind,omitempty"`
	Error         string `json:"error,omitempty"`
}

// statsOut 是 -action stats 的输出。
type statsOut struct {
	SchemaVersion int            `json:"schemaVersion"`
	DBPath        string         `json:"dbPath"`
	Tables        map[string]int `json:"tables"`
	UnknownText   unknownTextOut `json:"unknownText"`
	SessionKV     sessionKVOut   `json:"sessionKv"`
}

type unknownTextOut struct {
	Total    int `json:"total"`
	Recent7d int `json:"recent7d"`
}

// sessionKVOut 是会话库（kv.db）的指纹采样。
//
// 只做**只读采样**：不打开 bbolt（那会抢 GUI 的独占锁），直接按字节读；
// 读不到（被其它进程以独占方式打开）就明确报 LOCKED，绝不因此崩掉整个 stats。
type sessionKVOut struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	SHA256x16 string `json:"sha256Prefix16"`
	Locked    bool   `json:"locked"`
}

// runResources 执行 -mode resources 的一次调用，返回进程退出码。
func runResources(f resFlags) int {
	ctx := context.Background()
	action := strings.ToLower(strings.TrimSpace(f.action))
	if action == "" {
		action = actStats
	}

	switch action {
	case actSources, actCandidates, actConfirm, actStats, actPrune:
		// 只读 / 只写索引库，不需要 Telegram 连接。
	case actCrawl, actProbe:
		return runCrawlOrProbe(ctx, f, action)
	default:
		fmt.Fprintf(os.Stderr, "[tgsearch] 未知 -action=%q；可用：%s\n", action, actionList())
		return exitFail
	}

	st, dbPath, err := openIndexStore(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch] 打开索引库失败:", err)
		return exitFail
	}
	defer st.Close()

	switch action {
	case actSources:
		items, err := listSourceOuts(ctx, st)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 列源失败:", err)
			return exitFail
		}
		if err := emitJSON(items, f.out); err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 写结果失败:", err)
			return exitFail
		}
		fmt.Fprintf(os.Stderr, "[tgsearch] %d 个源 | %s\n", len(items), dbPath)
		return exitOK

	case actCandidates:
		items, err := st.ListCandidates(ctx, "", 500)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 列候选失败:", err)
			return exitFail
		}
		if err := emitJSON(items, f.out); err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 写结果失败:", err)
			return exitFail
		}
		fmt.Fprintf(os.Stderr, "[tgsearch] %d 个候选 | %s\n", len(items), dbPath)
		return exitOK

	case actConfirm:
		ref := strings.TrimSpace(f.ref)
		if ref == "" {
			fmt.Fprintln(os.Stderr, "[tgsearch] -action confirm 需要 -ref")
			return exitFail
		}
		srcID, created, err := st.ConfirmCandidate(ctx, ref, osUser())
		if err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 晋升候选失败:", err)
			return exitFail
		}
		got := map[string]any{
			"ref":      ref,
			"sourceId": srcID,
			"created":  created,
			"actor":    "human",
			"actorRef": osUser(),
		}
		if err := emitJSON(got, f.out); err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 写结果失败:", err)
			return exitFail
		}
		fmt.Fprintf(os.Stderr, "[tgsearch] %s -> 源 %s（新建=%v）\n", ref, srcID, created)
		return exitOK

	case actPrune:
		rep, err := st.PruneCandidates(ctx, osUser(), f.confirm)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 清理候选失败:", err)
			return exitFail
		}
		if err := emitJSON(rep, f.out); err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 写结果失败:", err)
			return exitFail
		}
		if !rep.Applied {
			fmt.Fprintf(os.Stderr, "[tgsearch] dry-run：将清理 %d 行（加 -confirm 才真删）\n", rep.Candidates)
		} else {
			fmt.Fprintf(os.Stderr, "[tgsearch] 已清理 %d 行\n", rep.Candidates)
		}
		return exitOK

	case actStats:
		out, err := buildStats(ctx, st, dbPath, f)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 统计失败:", err)
			return exitFail
		}
		if err := emitJSON(out, f.out); err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 写结果失败:", err)
			return exitFail
		}
		fmt.Fprintf(os.Stderr, "[tgsearch] 统计完成 | %s\n", dbPath)
		return exitOK
	}
	return exitFail
}

// runCrawlOrProbe 执行需要真 Telegram 连接的两个动作。
//
// C4 分两个提交交付：本提交只落地 CLI 骨架与候选池 CRUD，crawl / probe 在
// 「真 fetcher 与 peer 接线」那个提交里接到 internal/telegram.HistoryFetcher。
func runCrawlOrProbe(_ context.Context, f resFlags, action string) int {
	fmt.Fprintf(os.Stderr, "[tgsearch] -action %s 需要真 Telegram 连接，本提交尚未接线\n", action)
	return exitFail
}

// actionList 返回可用动作（帮助文案与报错共用一份，避免两处漂移）。
func actionList() string {
	return strings.Join([]string{actCrawl, actSources, actCandidates, actProbe,
		actConfirm, actStats, actPrune}, "|")
}

// openIndexStore 打开资源索引库：-db 给了就用它，否则用 %APPDATA% 下的默认库。
//
// 「给了 -db 就完全不碰 %APPDATA%」是硬约束：这里只有没给 -db 时才去 appcfg.Load()
// （它会读 %APPDATA% 来算默认路径）。
func openIndexStore(f resFlags) (*searchindex.Store, string, error) {
	if p := strings.TrimSpace(f.dbPath); p != "" {
		if dir := filepath.Dir(p); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, p, fmt.Errorf("建库目录失败: %w", err)
			}
		}
		st, err := searchindex.Open(p)
		return st, p, err
	}
	cfg, err := appcfg.Load()
	if err != nil {
		return nil, "", fmt.Errorf("配置加载失败: %w", err)
	}
	p := cfg.SearchIndexPath()
	if dir := filepath.Dir(p); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, p, fmt.Errorf("建库目录失败: %w", err)
		}
	}
	st, err := searchindex.Open(p)
	return st, p, err
}

// listSourceOuts 列源。retry_* / next_retry_at / last_error_kind 是 C1 追加的列，
// model.SourceChannel 没带它们，所以这里单独查（只读，不写库）。
func listSourceOuts(ctx context.Context, st *searchindex.Store) ([]sourceOut, error) {
	rows, err := st.DB().QueryContext(ctx, `
SELECT id, kind, ref, title, access_status, enabled, retry_count, next_retry_at, last_error_kind
  FROM source_channels ORDER BY kind ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]sourceOut, 0, 8)
	for rows.Next() {
		var s sourceOut
		var enabled int
		if err := rows.Scan(&s.ID, &s.Kind, &s.Ref, &s.Title, &s.AccessStatus,
			&enabled, &s.RetryCount, &s.NextRetryAt, &s.LastErrorKind); err != nil {
			return nil, err
		}
		s.Enabled = enabled != 0
		out = append(out, s)
	}
	return out, rows.Err()
}

// buildStats 汇总五张表的行数、unknown_text 总量与近 7 日增量、以及会话库指纹。
func buildStats(ctx context.Context, st *searchindex.Store, dbPath string, f resFlags) (statsOut, error) {
	out := statsOut{DBPath: dbPath, Tables: map[string]int{}}
	if v, err := searchindex.SchemaVersion(ctx, st.DB()); err == nil {
		out.SchemaVersion = v
	} else {
		return out, err
	}
	for name, q := range map[string]string{
		"indexedMessages":     `SELECT COUNT(*) FROM indexed_messages`,
		"discoveredResources": `SELECT COUNT(*) FROM discovered_resources`,
		"resourceSources":     `SELECT COUNT(*) FROM resource_sources`,
		"candidateChannels":   `SELECT COUNT(*) FROM candidate_channels`,
		"listingHints":        `SELECT COUNT(*) FROM listing_hints`,
	} {
		var n int
		if err := st.DB().QueryRowContext(ctx, q).Scan(&n); err != nil {
			return out, err
		}
		out.Tables[name] = n
	}

	total, recent, err := st.CountUnknownText(ctx, 7)
	if err != nil {
		return out, err
	}
	out.UnknownText = unknownTextOut{Total: total, Recent7d: recent}

	kvPath := filepath.Join(sessionDirOf(f), "kv.db")
	out.SessionKV = sampleSessionKV(kvPath)
	return out, nil
}

// sessionDirOf 取会话库目录：-session-dir 优先，否则用 %APPDATA% 下的默认目录。
func sessionDirOf(f resFlags) string {
	if p := strings.TrimSpace(f.sessionDir); p != "" {
		return p
	}
	cfg, err := appcfg.Load()
	if err != nil {
		return ""
	}
	return cfg.SessionDir()
}

// sampleSessionKV 只读采样 kv.db：大小 + SHA256 前 16 位；被独占就标记 locked。
//
// 刻意**不**用 bbolt 打开：bolt 的 Open 会拿文件锁，stats 这种只读动作绝不能去抢
// GUI 手里的锁，否则用户在采集时跑一次 stats 就能把下载器顶掉。
func sampleSessionKV(path string) sessionKVOut {
	out := sessionKVOut{Path: path}
	if path == "" {
		out.Locked = true
		return out
	}
	info, err := os.Stat(path)
	if err != nil {
		// 文件不存在不是「被占用」，如实留空即可。
		return out
	}
	out.Size = info.Size()

	fh, err := os.Open(path)
	if err != nil {
		out.Locked = true
		return out
	}
	defer fh.Close()

	h := sha256.New()
	if _, err := io.Copy(h, fh); err != nil {
		out.Locked = true
		return out
	}
	out.SHA256x16 = hex.EncodeToString(h.Sum(nil))[:16]
	return out
}

// emitJSON 把结果写到 -out（没给就打到标准输出）。
func emitJSON(v any, outPath string) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if strings.TrimSpace(outPath) == "" {
		_, err := os.Stdout.Write(b)
		return err
	}
	return os.WriteFile(outPath, b, 0o644)
}

// osUser 取当前操作系统用户名（maintenance_log.actor_ref）。
func osUser() string {
	for _, k := range []string{"USERNAME", "USER"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return "unknown"
}
