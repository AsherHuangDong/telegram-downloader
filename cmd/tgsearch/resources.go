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
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gotd/td/session"
	corestorage "github.com/iyear/tdl/core/storage"

	"github.com/pczx/telegram-downloader/internal/appcfg"
	"github.com/pczx/telegram-downloader/internal/searchindex"
	"github.com/pczx/telegram-downloader/internal/store"
	"github.com/pczx/telegram-downloader/internal/telegram"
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
	actHelp       = "help"
	// actAdd / actReject 是候选池 CRUD 的两个写入口。
	//
	// 为什么在 7 个动作之外多两个：迭代单的 -action 枚举里只给了 confirm，
	// 但 CRUD 要 add / list / confirm / reject 四个都能用 CLI 跑；用超集实现，
	// 既有 7 个动作的语义一个字不动。
	actAdd    = "add"
	actReject = "reject"
	// actSeries 是 D1 新增的只读动作：列 series（剧集条目），支持 -limit。
	actSeries = "series"
	// actSearch 是 Phase E 新增的「真搜索」动作：按关键词搜频道内容并落库。
	//
	// 与 crawl 的根本区别：crawl 是「按频道全量翻历史再本地筛」，
	// search 是「按关键词向服务端发搜索请求、按官方游标翻页」。
	actSearch = "search"
	// actRepair 是数据修复动作：把历史遗留的 chat_id=0 行按来源补齐。
	actRepair = "repair"
)

// actionHelp 是每个动作的一行帮助（-action help 直接打这段，报告与 runbook 引用同一份）。
var actionHelp = []string{
	"crawl       按 C3 内核采一轮：-source <id> 或 -all；输出 {sourceId,pages,messages,inserted,updated,resources,hints,stopped,nextOffset}",
	"sources     列全部来源：id/kind/ref/title/accessStatus/enabled/retryCount/nextRetryAt/lastErrorKind",
	"candidates  列候选频道池（全部状态）",
	"add         登记候选：-ref <ref> [-note 备注]（同一 ref 重复登记幂等）",
	"confirm     候选晋升为来源：-ref <ref>；写 source_channels + maintenance_log(actor=human)",
	"reject      拒绝候选：-ref <ref> [-note 原因]；落 access_status=invalid，不删源",
	"probe       只读探针：-source <id> 或 -all；现场解析 peer 并读 1 条，不改库",
	"stats       五表行数 + unknown_text 总量/近 7 日增量 + series/seriesResources/guessed + kv.db 指纹（读不到打 LOCKED）",
	"series      列剧集（D1）：id/title/season/resourceCount/episodeCount/firstSeenAt/lastSeenAt；支持 -limit",
	"search      真搜索（Phase E）：-query <关键词> 搜频道内容并落库；-scope channels|joined|all；-pages 翻几页；-max-chats 已加入频道最多扫几个",
	"repair      数据修复：把「来源有 chat_id、行却是 0」的历史资源/消息补齐（幂等，可重复跑）",
	"prune       清理被拒候选：默认 dry-run，带 -confirm 才真删并写 maintenance_log(op=prune)",
	"help        打这段帮助",
}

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
	// limit 只是把既有的 -limit 透传进来（-action series 用），不改 flag 本身的语义。
	limit int
	// Phase E 搜索参数（只有 -action search 用）。
	query    string
	scope    string
	pages    int
	maxChats int
	cursor   string
	// perChannel 打开「逐个已加入频道 messages.search」的深度模式（慢，显式开）。
	perChannel bool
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
	// Series 是 D1 的剧集侧数字（行数 / guessed 占比 / 集号来源分布）。
	Series searchindex.SeriesStats `json:"series"`
	// Migration 是本进程 Open 时的迁移轨迹（自动迁移，用户不需要跑命令）。
	Migration migrationOut `json:"migration"`
}

// migrationOut 记录本次 Open 期间的迁移前备份与 v4 回填摘要。
type migrationOut struct {
	Backup   string `json:"backup,omitempty"`
	Backfill string `json:"backfill,omitempty"`
}

type unknownTextOut struct {
	Total    int `json:"total"`
	Recent7d int `json:"recent7d"`
}

// sessionKVOut 是会话库（kv.db）的指纹采样。
//
// 只做**只读采样**：不打开 bbolt（那会抢 GUI 的独占锁），直接按字节读；
// 读不到（被其它进程以独占方式打开）就明确报 LOCKED，绝不因此崩掉整个 stats。
//
// 四种状态互斥，别混：
//   - 没采样：skipped=true，reason="未指定 -session-dir，未采样"（给了 -db 又没给 -session-dir）
//   - 不存在：skipped=true，reason="kv.db 不存在"（路径写错/还没登录过）
//   - 被独占：locked=true（GUI 正在跑，能 stat 到大小但读不出字节）
//   - 正常：size>0 且 sha256Prefix16 非空
type sessionKVOut struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	SHA256x16 string `json:"sha256Prefix16"`
	Locked    bool   `json:"locked"`
	Skipped   bool   `json:"skipped"`
	Reason    string `json:"reason,omitempty"`
}

// newCrawlClient 是「建 Telegram client」的唯一入口。
//
// 抽成变量是为了让 R4-1 的「无 auth key 时一次都不建连」可被测试断言（替换成计数器后应为 0）。
var newCrawlClient = func(cfg appcfg.Config, kv *store.KV) *telegram.Client {
	return telegram.New(cfg, kv)
}

// runResources 执行 -mode resources 的一次调用，返回进程退出码。
func runResources(f resFlags) int {
	ctx := context.Background()
	action := strings.ToLower(strings.TrimSpace(f.action))
	if action == "" {
		action = actStats
	}

	switch action {
	case actHelp:
		fmt.Println("tgsearch -mode resources -action <动作> [参数]")
		for _, line := range actionHelp {
			fmt.Println("  " + line)
		}
		fmt.Println()
		fmt.Println("退出码：0 成功 / 1 一般失败 / 2 kv.db 被 GUI 独占 / 3 需先加入 / 4 频道无效 / 5 无法解析")
		return exitOK

	case actSources, actCandidates, actAdd, actConfirm, actReject, actStats, actSeries, actPrune, actRepair:
		// 只读 / 只写索引库，不需要 Telegram 连接。
	case actCrawl, actProbe:
		return runCrawlOrProbe(ctx, f, action)
	case actSearch:
		return runSearch(ctx, f)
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

	case actRepair:
		rep, err := st.BackfillChatIDs(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 修复 chat_id 失败:", err)
			return exitFail
		}
		out := map[string]any{
			"resources": rep.Resources,
			"messages":  rep.Messages,
			"dbPath":    dbPath,
		}
		if err := emitJSON(out, f.out); err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 写结果失败:", err)
			return exitFail
		}
		fmt.Fprintf(os.Stderr, "[tgsearch] 补齐 chat_id：资源 %d 行 / 消息 %d 行\n", rep.Resources, rep.Messages)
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

	case actAdd:
		ref := strings.TrimSpace(f.ref)
		if ref == "" {
			fmt.Fprintln(os.Stderr, "[tgsearch] -action add 需要 -ref")
			return exitFail
		}
		// R5-2：邀请链接在这一步就拒，绝不收成 username 再等 crawl 报 join_required
		// （那样会先建一个假源，等于把「形态不支持」伪装成「权限问题」）。
		if searchindex.IsInviteRef(ref) {
			return rejectInviteRef(ref, f, "add")
		}
		cand, created, err := st.AddCandidate(ctx, ref, candidateRefKind(ref), f.note, "user")
		if err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 登记候选失败:", err)
			return exitFail
		}
		got := map[string]any{
			"candidate": cand,
			"created":   created,
			"actor":     "human",
			"actorRef":  osUser(),
		}
		if err := emitJSON(got, f.out); err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 写结果失败:", err)
			return exitFail
		}
		fmt.Fprintf(os.Stderr, "[tgsearch] 候选 %s（新建=%v，状态=%s）\n", cand.Ref, created, cand.AccessStatus)
		return exitOK

	case actReject:
		ref := strings.TrimSpace(f.ref)
		if ref == "" {
			fmt.Fprintln(os.Stderr, "[tgsearch] -action reject 需要 -ref")
			return exitFail
		}
		if err := st.RejectCandidate(ctx, ref, f.note, osUser()); err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 拒绝候选失败:", err)
			return exitFail
		}
		got := map[string]any{
			"ref":      ref,
			"status":   searchindex.CandStatusInvalid,
			"reason":   f.note,
			"actor":    "human",
			"actorRef": osUser(),
		}
		if err := emitJSON(got, f.out); err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 写结果失败:", err)
			return exitFail
		}
		fmt.Fprintf(os.Stderr, "[tgsearch] %s 已标记为不再使用（源与资源一行未动）\n", ref)
		return exitOK

	case actConfirm:
		ref := strings.TrimSpace(f.ref)
		if ref == "" {
			fmt.Fprintln(os.Stderr, "[tgsearch] -action confirm 需要 -ref")
			return exitFail
		}
		// R5-2：confirm 同样拒（万一池里有老的邀请链接行，也绝不晋升成源）。
		if searchindex.IsInviteRef(ref) {
			return rejectInviteRef(ref, f, "confirm")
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

	case actSeries:
		limit := f.limit
		if limit <= 0 {
			limit = 50
		}
		items, err := st.ListSeries(ctx, limit)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 列剧集失败:", err)
			return exitFail
		}
		if err := emitJSON(items, f.out); err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 写结果失败:", err)
			return exitFail
		}
		fmt.Fprintf(os.Stderr, "[tgsearch] %d 个剧集（limit %d）| %s\n", len(items), limit, dbPath)
		return exitOK
	}
	return exitFail
}

// runCrawlOrProbe 执行需要真 Telegram 连接的两个动作（crawl / probe）。
//
// 顺序是硬约束：**先 acquirePeer 拿到可读 peer，再进采集内核**。拿不到就直接按
// private / invalid / unresolvable 返回，绝不靠 source_channels.access_hash 硬闯。
func runCrawlOrProbe(ctx context.Context, f resFlags, action string) int {
	dbPath := strings.TrimSpace(f.dbPath)
	if dbPath != "" && strings.TrimSpace(f.sessionDir) == "" {
		// -db 给了就必须同时给会话库目录，否则会话库会落到 %APPDATA%——违反「给了 -db 不碰 %APPDATA%」。
		fmt.Fprintln(os.Stderr, "[tgsearch] 给了 -db 时必须同时给 -session-dir")
		return exitFail
	}

	st, dbPath, err := openIndexStore(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch] 打开索引库失败:", err)
		return exitFail
	}
	defer st.Close()

	ids, refs, err := crawlTargets(ctx, st, f)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch] 选源失败:", err)
		return exitFail
	}
	if len(ids) == 0 {
		fmt.Fprintln(os.Stderr, "[tgsearch] 没有可采集的源（用 -source <id> 或 -all）")
		return exitFail
	}

	sessionDir := sessionDirOf(f)
	if sessionDir == "" {
		fmt.Fprintln(os.Stderr, "[tgsearch] 拿不到会话库目录（-session-dir 为空）")
		return exitFail
	}
	kvPath := filepath.Join(sessionDir, "kv.db")

	// R4-1 第一关：会话库必须**已经存在**。
	//
	// 为什么不能直接 open：bbolt 的 Open 会创建文件。于是 -session-dir 少写一层
	// （指到 %APPDATA%\TelegramDownloader 而不是 …\session）时，会悄悄建出一个空会话库，
	// 再拿它去发 RPC，回报 401 AUTH_KEY_UNREGISTERED——看着像账号异常，实际是路径写错。
	// 所以这里 stat 失败就停，**绝不创建任何文件**。
	if _, statErr := os.Stat(kvPath); statErr != nil {
		if os.IsNotExist(statErr) {
			msg := fmt.Sprintf("会话库不存在：%s（-session-dir 应指向含 kv.db 的目录，通常是 %%APPDATA%%\\TelegramDownloader\\session）", kvPath)
			fmt.Fprintln(os.Stderr, "[tgsearch]", msg)
			_ = emitJSON(map[string]any{
				"status":     "SESSION_MISSING",
				"error":      msg,
				"sessionDir": sessionDir,
				"kvPath":     kvPath,
			}, f.out)
			return exitFail
		}
		fmt.Fprintf(os.Stderr, "[tgsearch] 无法读取会话库 %s: %v\n", kvPath, statErr)
		return exitFail
	}

	kv, err := openKVWithRetry(kvPath, 3)
	if err != nil {
		if isLockTimeout(err) {
			// R8：GUI 正在跑，会话库被独占。绝不开第二个连接强试、也绝不回落快照写库。
			fmt.Fprintln(os.Stderr, "[tgsearch] kv.db LOCKED（GUI 正在运行）")
			if f.out != "" {
				_ = emitJSON(map[string]any{
					"error":  "kv.db LOCKED（GUI 正在运行）",
					"status": "RESOURCE_LOCKED",
				}, f.out)
			}
			return exitKvLocked
		}
		fmt.Fprintln(os.Stderr, "[tgsearch] 打开会话库失败:", err)
		return exitFail
	}

	// R4-1 第二关：库内必须已有 auth key。
	//
	// 只读一遍会话存储（tdl 的 storage.NewSession + gotd 的 session.Loader），
	// 不建连接、不发任何 RPC；没有 key 就停在这里，提示用户先登录。
	hasKey, keyErr := kvHasAuthKey(ctx, kv)
	if keyErr != nil {
		_ = kv.Close()
		msg := fmt.Sprintf("读取会话库 auth key 失败：%v", keyErr)
		fmt.Fprintln(os.Stderr, "[tgsearch]", msg)
		_ = emitJSON(map[string]any{
			"status": "SESSION_UNREADABLE",
			"error":  msg,
			"kvPath": kvPath,
		}, f.out)
		return exitFail
	}
	if !hasKey {
		_ = kv.Close()
		msg := "会话库内没有 auth key：请先用 GUI 登录（登录成功后可直接重跑本命令）"
		fmt.Fprintln(os.Stderr, "[tgsearch]", msg)
		_ = emitJSON(map[string]any{
			"status": "AUTH_REQUIRED",
			"error":  msg,
			"kvPath": kvPath,
		}, f.out)
		return exitFail
	}

	cfg, err := resourcesConfig(f)
	if err != nil {
		_ = kv.Close()
		fmt.Fprintln(os.Stderr, "[tgsearch] 配置加载失败:", err)
		return exitFail
	}
	client := newCrawlClient(cfg, kv)
	timeout := f.timeout
	if timeout <= 0 {
		timeout = 150
	}
	connCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	if err := client.Connect(connCtx); err != nil {
		_ = kv.Close()
		fmt.Fprintln(os.Stderr, "[tgsearch] 连接 Telegram 失败:", err)
		return exitFail
	}
	defer func() {
		client.Disconnect()
		_ = kv.Close()
	}()

	peers := telegram.NewSourcePeers(telegram.NewPeerAcquirer(client.Peers(connCtx)), refs)
	fetcher := telegram.NewHistoryFetcher(client, peers)

	if action == actProbe {
		return runProbe(connCtx, f, ids, peers, fetcher, st)
	}

	crawler := searchindex.NewCrawler(st, fetcher, nil)
	crawler.SetTaskID(taskID())

	outs := make([]crawlOut, 0, len(ids))
	code := exitOK
	for _, id := range ids {
		peers.Forget(id)
		// 采集前先现场解析 peer：失败就不进内核，但**结论照样落库**（R5-1：只打印不持久化是硬伤）。
		_, got, perr := peers.InputPeer(connCtx, id)
		out := crawlOut{SourceID: id}
		if perr != nil {
			applyPeerFailure(&out, perr)
			if perr2 := persistAndReadBack(connCtx, st, id, verdictOf(perr), 0, &out.AccessStatus, &out.LastErrorKind); perr2 != nil {
				return notPersistedOut(f, id, perr2)
			}
			outs = append(outs, out)
			if code == exitOK {
				code = exitCodeForErr(perr)
			}
			continue
		}

		res, cerr := crawler.CrawlOnce(connCtx, id)
		out.Pages = res.Pages
		out.Messages = res.Messages
		out.Inserted = res.Inserted
		out.Updated = res.Updated
		out.Resources = res.Resources
		out.Hints = res.Hints
		out.Stopped = res.Stopped
		out.NextOffset = res.NextOffset
		if cerr != nil {
			applyPeerFailure(&out, cerr)
			if code == exitOK {
				code = exitCodeForErr(cerr)
			}
		}
		// resolve 阶段失败与 fetch 阶段失败走**同一个**持久化函数（不再两套）。
		if perr2 := persistAndReadBack(connCtx, st, id, verdictOf(cerr), got.MarkedChatID, &out.AccessStatus, &out.LastErrorKind); perr2 != nil {
			return notPersistedOut(f, id, perr2)
		}
		outs = append(outs, out)
	}

	var payload any = outs[0]
	if f.all || len(outs) > 1 {
		payload = outs
	}
	if err := emitJSON(payload, f.out); err != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch] 写结果失败:", err)
		return exitFail
	}
	for _, o := range outs {
		fmt.Fprintf(os.Stderr, "[tgsearch] %s | %s | 页 %d / 条 %d / 新增资源 %d / 线索 %d / nextOffset %d\n",
			o.SourceID, o.Stopped, o.Pages, o.Messages, o.Resources, o.Hints, o.NextOffset)
	}
	return code
}

// probeOut 是 -action probe 的结果：只读探针，不改库。
type probeOut struct {
	SourceID      string `json:"sourceId"`
	AccessStatus  string `json:"accessStatus"`
	LastErrorKind string `json:"lastErrorKind,omitempty"`
	PeerKind      string `json:"peerKind,omitempty"`
	ChatID        int64  `json:"chatId,omitempty"`
	Title         string `json:"title,omitempty"`
	Messages      int    `json:"messages"`
	Error         string `json:"error,omitempty"`
}

// runProbe 逐个源做「现场解析 + 读一条」的探针。
//
// R5-1 起 probe **也落库**：probe 是用户加入频道后重新确认权限的手段，
// 如果它不把 readable 写回去，join_required 的源就永远 enabled=0、永远没人去重探。
func runProbe(ctx context.Context, f resFlags, ids []string, peers *telegram.SourcePeers,
	fetcher *telegram.HistoryFetcher, st *searchindex.Store) int {

	outs := make([]probeOut, 0, len(ids))
	code := exitOK
	for _, id := range ids {
		peers.Forget(id) // 探针要拿最新结论，不吃上一轮的缓存
		out := probeOut{SourceID: id}
		_, got, perr := peers.InputPeer(ctx, id)
		if perr != nil {
			applyProbeFailure(&out, perr)
			if perr2 := persistAndReadBack(ctx, st, id, verdictOf(perr), 0, &out.AccessStatus, &out.LastErrorKind); perr2 != nil {
				return notPersistedOut(f, id, perr2)
			}
			if code == exitOK {
				code = exitCodeForErr(perr)
			}
			outs = append(outs, out)
			continue
		}
		out.PeerKind = got.PeerKind
		out.ChatID = got.MarkedChatID
		out.Title = got.Title

		entries, ferr := fetcher.FetchPage(ctx, id, 0, 1)
		if ferr != nil {
			applyProbeFailure(&out, ferr)
			if code == exitOK {
				code = exitCodeForErr(ferr)
			}
		} else {
			out.Messages = len(entries)
		}
		persistErr := persistAndReadBack(ctx, st, id, verdictOf(ferr), got.MarkedChatID, &out.AccessStatus, &out.LastErrorKind)
		if persistErr != nil {
			return notPersistedOut(f, id, persistErr)
		}
		outs = append(outs, out)
	}

	var payload any = outs[0]
	if f.all || len(outs) > 1 {
		payload = outs
	}
	if err := emitJSON(payload, f.out); err != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch] 写结果失败:", err)
		return exitFail
	}
	for _, o := range outs {
		fmt.Fprintf(os.Stderr, "[tgsearch] %s | %s | peer=%s | 读到 %d 条\n",
			o.SourceID, o.AccessStatus, o.PeerKind, o.Messages)
	}
	return code
}

// crawlTargets 选出要采集的源，并取出它们的 ref（现场解析 peer 用）。
func crawlTargets(ctx context.Context, st *searchindex.Store, f resFlags) ([]string, map[string]string, error) {
	refs := map[string]string{}
	var ids []string

	if !f.all {
		id := strings.TrimSpace(f.source)
		if id == "" {
			return nil, refs, fmt.Errorf("需要 -source <id> 或 -all")
		}
		var ref string
		err := st.DB().QueryRowContext(ctx,
			`SELECT ref FROM source_channels WHERE id = ?`, id).Scan(&ref)
		if err != nil {
			return nil, refs, fmt.Errorf("源 %q 不存在: %w", id, err)
		}
		refs[id] = ref
		return []string{id}, refs, nil
	}

	rows, err := st.DB().QueryContext(ctx,
		`SELECT id, ref FROM source_channels WHERE enabled = 1 ORDER BY kind ASC, id ASC`)
	if err != nil {
		return nil, refs, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, ref string
		if err := rows.Scan(&id, &ref); err != nil {
			return nil, refs, err
		}
		ids = append(ids, id)
		refs[id] = ref
	}
	return ids, refs, rows.Err()
}

// resourcesConfig 取连接配置。
//
// -db 给了就自己拼配置，**不调用 appcfg.Load()**——那个函数会 mkdir %APPDATA%\TelegramDownloader。
func resourcesConfig(f resFlags) (appcfg.Config, error) {
	if strings.TrimSpace(f.dbPath) != "" {
		return appcfg.Config{
			AppID:    appcfg.DefaultAppID,
			AppHash:  appcfg.DefaultAppHash,
			Proxy:    os.Getenv(appcfg.EnvProxy),
			Threads:  4,
			PoolSize: 4,
			Limit:    3,
		}, nil
	}
	return appcfg.Load()
}

// openKVWithRetry 打开会话库（bbolt 独占写），重试几次；仍被占用就返回锁超时错误。
//
// 与 main.go 的 openKV 的区别：openKV 在锁冲突时会回落**只读快照**（搜索只读，够了）；
// 采集要写 crawl_state 之外还会让 gotd 更新 auth key，绝不能拿快照冒充会话库。
// 所以这里只重试、不回落，失败就是明确的 LOCKED。
func openKVWithRetry(path string, attempts int) (*store.KV, error) {
	if attempts < 1 {
		attempts = 1
	}
	var last error
	for i := 0; i < attempts; i++ {
		kv, err := store.OpenKVWithTimeout(path, 400*time.Millisecond)
		if err == nil {
			return kv, nil
		}
		last = err
		if !isLockTimeout(err) {
			return nil, err
		}
		if i < attempts-1 {
			time.Sleep(200 * time.Millisecond)
		}
	}
	return nil, last
}

// kvHasAuthKey 只读检查会话库里是否已有 auth key。
//
// 走的是 GUI 登录时写同一份存储的那套解码（tdl storage.NewSession + gotd session.Loader），
// 因此判断口径与真正 Connect 时完全一致：**只读一次 kv，不建连接、不发 RPC**。
// 键不存在（从未登录）→ (false, nil)；解码失败等真错误才返回 err。
func kvHasAuthKey(ctx context.Context, kv *store.KV) (bool, error) {
	data, err := (&session.Loader{Storage: corestorage.NewSession(kv, false)}).Load(ctx)
	if err != nil {
		if errors.Is(err, session.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if data == nil {
		return false, nil
	}
	return len(data.AuthKey) > 0, nil
}

// taskID 生成本进程的唯一标识（maintenance_log.task_id，采集自动操作的审计来源）。
func taskID() string {
	host, _ := os.Hostname()
	return fmt.Sprintf("tgsearch-crawl:%s:%d:%d", host, os.Getpid(), time.Now().UnixNano())
}

// accessVerdict 是「这一轮结束后要落库的最终访问结论」，probe 与 crawl 共用同一份。
//
// Status 为空串表示**不要改 access_status**（flood / 网络抖动这类瞬时错误不该污染权限结论）。
type accessVerdict struct {
	Status      searchindex.AccessStatus
	ErrorKind   string
	Recoverable bool // join_required：可恢复（人去 GUI 加入即可），落库时 enabled=0
}

// verdictOf 把一次采集/探针的错误映射成最终结论（CLI 输出的 accessStatus 也从这份结论读回）。
//
// 关键：unresolvable（链接合法但解析不到会话）与 invalid（链接本身不合格 / 频道确实没了）
// 必须分开——前者重试有意义，后者重试无意义。
func verdictOf(err error) accessVerdict {
	switch {
	case err == nil:
		return accessVerdict{Status: searchindex.AccessReadable}
	case errors.Is(err, searchindex.ErrChannelPrivate):
		return accessVerdict{Status: searchindex.AccessJoinRequired, ErrorKind: "channel_private", Recoverable: true}
	case telegram.IsPeerJoinRequired(err):
		// 邀请链接（t.me/+hash、joinchat）是**链接形态不支持**，不是权限问题（R5-2）：
		// 落 invalid，不能落 join_required —— 否则用户会以为「去 GUI 加入一下就好了」。
		return accessVerdict{Status: searchindex.AccessInvalid, ErrorKind: "invite_link"}
	case errors.Is(err, searchindex.ErrChannelInvalid):
		return accessVerdict{Status: searchindex.AccessInvalid, ErrorKind: "channel_invalid"}
	case telegram.IsPeerUnresolvable(err):
		// v3 起 access_status 允许 unresolvable（R5-3 / R6-1.1）：链接形态合法但解析不到会话，
		// 可重试（1h/6h/24h/72h），与 invalid（链接本身不合格 / 频道确实没了）严格分开。
		return accessVerdict{Status: searchindex.AccessUnresolvable, ErrorKind: "unresolvable"}
	case telegram.IsPeerInvalid(err):
		return accessVerdict{Status: searchindex.AccessInvalid, ErrorKind: "peer_invalid"}
	default:
		var flood *searchindex.ErrFloodWait
		if errors.As(err, &flood) {
			return accessVerdict{ErrorKind: searchindex.ErrKindFlood}
		}
		// 客户端自己连不出去（断网 / DNS / 连不上）记 offline：与采集内核同一处判定，
		// 两者都不动 retry_count（见 searchindex.CountsTowardBackoff）。
		if searchindex.ClientUnreachable(err) {
			return accessVerdict{ErrorKind: searchindex.ErrKindOffline}
		}
		return accessVerdict{ErrorKind: searchindex.ErrKindNetwork}
	}
}

// readSource 按 id 读一行的最终状态（与 -action sources 的字段完全一致）。
func readSource(ctx context.Context, st *searchindex.Store, id string) (sourceOut, error) {
	var s sourceOut
	var enabled int
	err := st.DB().QueryRowContext(ctx, `
SELECT id, kind, ref, title, access_status, enabled, retry_count, next_retry_at, last_error_kind
  FROM source_channels WHERE id = ?`, id).
		Scan(&s.ID, &s.Kind, &s.Ref, &s.Title, &s.AccessStatus, &enabled,
			&s.RetryCount, &s.NextRetryAt, &s.LastErrorKind)
	if err != nil {
		return s, err
	}
	s.Enabled = enabled != 0
	return s, nil
}

// persistAccess 是**唯一的访问结论落库点**（probe 与 crawl、resolve 阶段与 fetch 阶段都走这里）。
//
// 规则（对应 r3 R4/R5 判据）：
//   - readable：清空 last_error_kind/last_error_at，retry_count=0，next_retry_at=”，enabled=1；
//   - join_required：access_status=join_required、enabled=0；不动 retry_count（加入是人工动作，不该被退避计数）；
//   - invalid / unresolvable：retry_count=上一轮+1，next_retry_at 按 C3 的 RetryBackoff（1h/6h/24h/72h，
//     第 4 次之后为空 = 停止自动重探）；
//   - flood / network / offline：只记 last_error_kind/at，不动 access_status、不动 enabled、
//     不动 retry_count。offline 是「客户端自己不可达」，按 P2 口径连退避阶梯也不推进
//     （采集内核同一口径，见 searchindex.CountsTowardBackoff）。
//
// chatID>0 时顺便把 chat_id 写成标记 ID（-100xxxx），保证与 GUI 侧口径一致。
func persistAccess(ctx context.Context, st *searchindex.Store, sourceID string, v accessVerdict, chatID int64) (sourceOut, error) {
	cur, err := readSource(ctx, st, sourceID)
	if err != nil {
		return cur, fmt.Errorf("读源当前状态失败: %w", err)
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)

	status := string(v.Status)
	retry := cur.RetryCount
	enabled := 0
	if cur.Enabled {
		enabled = 1
	}
	lastKind := v.ErrorKind
	lastAt := nowStr
	nextRetry := cur.NextRetryAt

	switch {
	case v.Status == searchindex.AccessReadable:
		retry, enabled = 0, 1
		lastKind, lastAt, nextRetry = "", "", ""
	case status == "":
		// 瞬时错误（flood / network）：不改状态、不改 enabled、不改退避，只记 last_error_kind/at。
	case v.Recoverable:
		enabled = 0
		nextRetry = ""
	default:
		retry = cur.RetryCount + 1
		nextRetry = searchindex.NextRetryAt(now, retry)
	}

	if _, err := st.DB().ExecContext(ctx, `
UPDATE source_channels SET
    access_status   = CASE WHEN ? <> '' THEN ? ELSE access_status END,
    enabled         = ?,
    retry_count     = ?,
    next_retry_at   = ?,
    last_error_kind = ?,
    last_error_at   = ?,
    chat_id         = CASE WHEN ? <> 0 THEN ? ELSE chat_id END,
    updated_at      = ?
 WHERE id = ?`,
		status, status, enabled, retry, nextRetry, lastKind, lastAt,
		chatID, chatID, nowStr, sourceID); err != nil {
		return cur, fmt.Errorf("写访问结论失败: %w", err)
	}
	return readSource(ctx, st, sourceID)
}

// persistAndReadBack 落库，然后把**库里的最终值**填回输出；落库失败返回错误（R6-2）。
//
// 为什么要读回：输出用内存值的话，写库失败（或压根没写）也看不出来，
// R5 的硬伤就是这样「JSON 里对、库里全是 unknown」。
// 为什么失败要返回而不只是打印：CHECK 把新枚举值挡掉时，打印一行 stderr
// 等于把「没写进去」伪装成「写了」，调用方必须拿错误去 exit 1。
func persistAndReadBack(ctx context.Context, st *searchindex.Store, id string, v accessVerdict,
	chatID int64, status *string, kind *string) error {

	row, err := persistAccess(ctx, st, id, v, chatID)
	if err != nil {
		return err
	}
	*status = row.AccessStatus
	*kind = row.LastErrorKind
	return nil
}

// notPersistedOut 是「访问结论没能写进库」的统一出口（R6-2）。
//
// 输出固定为 status=SOURCE_STATUS_NOT_PERSISTED + sourceId + error，退出码 1。
// 绝不在落库失败时继续用内存值打印 accessStatus —— 那才是本轮要根治的假象。
func notPersistedOut(f resFlags, id string, err error) int {
	fmt.Fprintln(os.Stderr, "[tgsearch] 访问结论落库失败:", err)
	payload := map[string]any{
		"status":   "SOURCE_STATUS_NOT_PERSISTED",
		"sourceId": id,
		"error":    err.Error(),
	}
	if e := emitJSON(payload, f.out); e != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch] 写结果失败:", e)
	}
	return exitFail
}

// exitCodeForErr 把采集错误映射成退出码。
//
// 与 verdictOf 一一对应：unresolvable → 5（可重试），invalid → 4（重试无意义）。
func exitCodeForErr(err error) int {
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, searchindex.ErrChannelPrivate):
		return exitPeerPrivate
	case errors.Is(err, searchindex.ErrChannelInvalid):
		return exitPeerInvalid
	case telegram.IsPeerJoinRequired(err):
		return exitPeerInvalid // 邀请链接 = 链接形态不支持（invalid），不是「去加入一下」（R5-2）
	case telegram.IsPeerUnresolvable(err):
		return exitPeerUnresolvable
	case telegram.IsPeerInvalid(err):
		return exitPeerInvalid
	default:
		return exitFail
	}
}

// applyPeerFailure 把失败写进 crawlOut（accessStatus / lastErrorKind / error）。
//
// 分类**只有 verdictOf 一份**：以前这里和 applyProbeFailure 各抄一套，结果两边都缺
// peer_invalid 分支、unresolvable 还被写成 invalid。现在统一走 verdictOf。
func applyPeerFailure(out *crawlOut, err error) {
	v := verdictOf(err)
	out.Error = err.Error()
	out.AccessStatus = string(v.Status)
	out.LastErrorKind = v.ErrorKind
}

// applyProbeFailure 同 applyPeerFailure，只是写 probeOut。
func applyProbeFailure(out *probeOut, err error) {
	v := verdictOf(err)
	out.Error = err.Error()
	out.AccessStatus = string(v.Status)
	out.LastErrorKind = v.ErrorKind
}

// rejectInviteRef 是 add / confirm 遇到邀请链接的统一出口：打提示、写 JSON、exit 1，
// 且**不写 candidate_channels、不写 source_channels**（这一步根本没碰库）。
func rejectInviteRef(ref string, f resFlags, action string) int {
	fmt.Fprintln(os.Stderr, "[tgsearch]", searchindex.InviteRefHint)
	_ = emitJSON(map[string]any{
		"status":   "INVITE_UNSUPPORTED",
		"ref":      ref,
		"refKind":  searchindex.CandRefKindInvite,
		"action":   action,
		"error":    searchindex.InviteRefHint,
		"actor":    "human",
		"actorRef": osUser(),
	}, f.out)
	return exitFail
}

// actionList 返回可用动作（帮助文案与报错共用一份，避免两处漂移）。
func actionList() string {
	return strings.Join([]string{actCrawl, actSources, actCandidates, actProbe,
		actConfirm, actStats, actPrune}, "|")
}

// candidateRefKind 登记候选时判断 ref 种类（只看形态，不联网）：
// t.me/c/<数字> 或纯数字 → private_id；其余按用户名处理。
func candidateRefKind(ref string) string {
	s := strings.ToLower(strings.TrimSpace(ref))
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	if strings.HasPrefix(s, "t.me/c/") {
		return searchindex.CandRefKindPrivateID
	}
	body := strings.TrimPrefix(s, "@")
	allDigits := body != ""
	for _, r := range body {
		if r < '0' || r > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return searchindex.CandRefKindPrivateID
	}
	return searchindex.CandRefKindUsername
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
		"series":              `SELECT COUNT(*) FROM series`,
		"seriesResources":     `SELECT COUNT(*) FROM series_resources`,
	} {
		var n int
		if err := st.DB().QueryRowContext(ctx, q).Scan(&n); err != nil {
			return out, err
		}
		out.Tables[name] = n
	}

	// D1：剧集侧数字（guessed 计数 + episode_source 分布 + photo 是否混进 series）。
	series, err := st.SeriesStats(ctx)
	if err != nil {
		return out, err
	}
	out.Series = series
	out.Migration = migrationOut{Backup: st.MigrationBackup(), Backfill: st.MigrationBackfill()}
	if out.Migration.Backfill != "" {
		// 自动迁移必须自报家门：用户在 stderr 一行就能看到回填了多少行。
		fmt.Fprintf(os.Stderr, "[tgsearch] %s\n", out.Migration.Backfill)
	}

	total, recent, err := st.CountUnknownText(ctx, 7)
	if err != nil {
		return out, err
	}
	out.UnknownText = unknownTextOut{Total: total, Recent7d: recent}

	dir := sessionDirOf(f)
	kvPath := ""
	if dir != "" {
		kvPath = filepath.Join(dir, "kv.db")
	}
	out.SessionKV = sampleSessionKV(kvPath)
	return out, nil
}

// sessionDirOf 取会话库目录：-session-dir 优先，否则用 %APPDATA% 下的默认目录。
//
// 给了 -db 又没给 -session-dir 时返回空串：那种组合下一步就该报错，
// 绝不能悄悄去 appcfg.Load() 把 %APPDATA% 建出来（违反「-db 时不碰 %APPDATA%」）。
func sessionDirOf(f resFlags) string {
	if p := strings.TrimSpace(f.sessionDir); p != "" {
		return p
	}
	if strings.TrimSpace(f.dbPath) != "" {
		return ""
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
//
// 没采样和采样到空文件必须区分开（R4-3）：路径给空 → skipped + reason；
// 文件不存在 → skipped + reason="kv.db 不存在"；读不出字节 → locked。
func sampleSessionKV(path string) sessionKVOut {
	out := sessionKVOut{Path: path}
	if path == "" {
		// 没给 -session-dir 且用的是 -db：这是「没采样」，不是「采样到一个空文件」。
		out.Skipped = true
		out.Reason = "未指定 -session-dir，未采样"
		return out
	}
	info, err := os.Stat(path)
	if err != nil {
		out.Skipped = true
		out.Reason = "kv.db 不存在"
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
