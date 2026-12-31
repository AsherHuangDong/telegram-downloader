// tgsearch 在指定 Telegram 会话里按关键词搜索，把命中和整组相册（含视频）以 JSON 输出。
//
// 给外部脚本（如「视频追更管家」）用：直接走 messages.search，由服务端筛，
// 不必把频道几千条历史整段导出再本地过滤。
//
// 用法：
//
//	tgsearch -chat t.me/yuan89014z6lx1swcyf -q "剧名" -limit 100 -out result.json
//	tgsearch -chat t.me/xxx -kind media -limit 200          // 不限文本，只要媒体
//	tgsearch -chat 3925969589 -q "剧名"                     // 也可以直接给数字 ID
//
// 批量（追更清单一次问好几部时用，只打开一次会话库）：
//
//	tgsearch -batch reqs.json -jobs 2 -out result.json
//
// reqs.json 是 [{"chat":"t.me/xxx","q":"剧名","limit":100}, ...]，
// 结果是对应的数组：[{"chat":..,"q":..,"ok":true,"page":{...}} | {"ok":false,"error":".."}]。
// 会话库是 bbolt（独占文件锁），同时开两个进程会互相超时，所以并发只能放在进程内做。
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pczx/telegram-downloader/internal/appcfg"
	"github.com/pczx/telegram-downloader/internal/evidence"
	"github.com/pczx/telegram-downloader/internal/store"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// outMedia 是相册里的一条媒体。
type outMedia struct {
	ID       int    `json:"id"`
	Kind     string `json:"kind"`
	File     string `json:"file"`
	Ext      string `json:"ext"`
	Size     int64  `json:"size"`
	Duration int    `json:"duration"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	Text     string `json:"text"`
}

// outHit 是一条搜索命中：它自己 + 同相册的全部消息。
type outHit struct {
	ID      int        `json:"id"`
	Text    string     `json:"text"`
	Date    int        `json:"date"`
	Grouped int        `json:"groupedId"`
	Album   []outMedia `json:"album"`
	// 命中所属会话。`-global`（跨会话）搜索时调用方要靠它决定从哪个会话下载；
	// 单会话搜索也照填，形状保持一致。
	ChatID       int64  `json:"chatId,omitempty"`
	ChatTitle    string `json:"chatTitle,omitempty"`
	ChatUsername string `json:"chatUsername,omitempty"`
	ChatKind     string `json:"chatKind,omitempty"`
}

// isGlobalChat 判断这次是不是「不指定会话，跨全部会话搜」。
// 空串与 "0" 都算；追更清单里没填频道的条目就是这么问的。
func isGlobalChat(ref string) bool {
	s := strings.TrimSpace(ref)
	return s == "" || s == "0"
}

// batchReq 是批量模式下的一条请求。
type batchReq struct {
	Chat  string `json:"chat"`
	Query string `json:"q"`
	Kind  string `json:"kind"`
	Limit int    `json:"limit"`
}

// batchResult 是批量模式下的一条结果。
type batchResult struct {
	Chat  string         `json:"chat"`
	Query string         `json:"query"`
	OK    bool           `json:"ok"`
	Error string         `json:"error,omitempty"`
	Page  map[string]any `json:"page,omitempty"`
}

func mediaOf(m telegram.Message) outMedia {
	item := outMedia{ID: m.ID, Text: m.Text}
	if m.Media != nil {
		item.Kind = string(m.Media.Kind)
		item.File = m.Media.Name
		item.Ext = m.Media.Ext
		item.Size = m.Media.Size
		item.Duration = m.Media.Duration
		item.Width = m.Media.Width
		item.Height = m.Media.Height
	}
	return item
}

// isLockTimeout 判断是不是"会话库被别的进程独占"。
// bbolt 打开失败时只会给出 "open bolt: timeout"，这里按文案识别，
// 避免把真正的「文件损坏/无权限」也当成占用去做快照。
func isLockTimeout(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	if !strings.Contains(s, "open bolt") {
		return false
	}
	return strings.Contains(s, "timeout")
}

// 读取状态码：字面量只在 internal/evidence/status.go 定义一处，这里只做别名，
// 避免再抄一遍字符串导致两处漂移（OMIYRA 只看这几个值决定重试与否，
// 不需要知道内部用的是 bbolt 还是别的实现）。
const (
	statusSuccess         = evidence.StatusSuccess
	statusPartial         = evidence.StatusPartialSuccess
	statusDataStale       = evidence.StatusDataStale
	statusResourceLocked  = evidence.StatusResourceLocked
	statusResourceMissing = evidence.StatusResourceMissing
	statusValidation      = evidence.StatusValidationFailed
	statusUnknown         = evidence.StatusUnknownError
)

// readMeta 是「这次结果可不可信」的元信息，随搜索 JSON 一起给出。
//
// 单独记三个时间点，而不是只给一个 snapshotCreatedAt：
//   - snapshotCreatedAt：快照是什么时候生成的（只对 snapshot 模式有意义）；
//   - sourceDbMtime：源库最后一次被写的时间，才是数据本身的新旧；
//   - readAt：这次读取发生的时刻。
//
// 三者混成一个字段就会把「快照新」误判成「数据新」。
type readMeta struct {
	ReadMode          string   `json:"readMode"` // direct / local / snapshot
	DatabaseLocked    bool     `json:"databaseLocked"`
	SnapshotCreatedAt string   `json:"snapshotCreatedAt,omitempty"`
	SourceDBMtime     string   `json:"sourceDbMtime,omitempty"`
	DataAgeSeconds    *int64   `json:"dataAgeSeconds,omitempty"`
	ReadAt            string   `json:"readAt"`
	Status            string   `json:"status"`
	ErrorCode         *string  `json:"errorCode"`
	Warnings          []string `json:"warnings,omitempty"`
}

func newMeta(mode string) readMeta {
	return readMeta{
		ReadMode: mode,
		ReadAt:   time.Now().UTC().Format(time.RFC3339),
		Status:   statusSuccess,
	}
}

// fail 把状态码钉在 meta 上，同时保留原始错误。
func (m *readMeta) fail(code string, err error) error {
	m.Status = code
	m.ErrorCode = &code
	return &statusError{code: code, err: err}
}

func (m *readMeta) warn(msg string) {
	m.Warnings = append(m.Warnings, msg)
}

// statusError 让 main 能在 stderr 打出可机读的 error_code。
type statusError struct {
	code string
	err  error
}

func (e *statusError) Error() string { return e.err.Error() }
func (e *statusError) Unwrap() error { return e.err }

func errorCodeOf(err error) string {
	var se *statusError
	if errors.As(err, &se) {
		return se.code
	}
	return ""
}

// staleAfterSeconds 是 -stale-after 的取值；0 表示不判定数据是否过期。
var staleAfterSeconds int

// errText 给 stderr 一行可机读的失败信息：有状态码就带 error_code。
func errText(err error) string {
	if code := errorCodeOf(err); code != "" {
		return "error_code=" + code + " " + err.Error()
	}
	return err.Error()
}

// classifyOpenError 把「打不开会话库」翻译成状态码。
//
// 只有「锁」才值得回落快照；文件损坏、无权限、版本不对都必须照实报，
// 否则会出现「拿一份空/坏副本假装搜到了 0 条」这种更坏的结果。
func classifyOpenError(err error) string {
	if err == nil {
		return statusSuccess
	}
	s := strings.ToLower(err.Error())
	if isLockTimeout(err) {
		return statusResourceLocked
	}
	locked := []string{
		"另一个程序正在使用此文件", "being used by another process",
		"sharing violation", "cannot access the file",
		"the process cannot access", "lock",
	}
	for _, k := range locked {
		if strings.Contains(s, strings.ToLower(k)) {
			return statusResourceLocked
		}
	}
	invalid := []string{"invalid database", "corrupt", "checksum", "page not found", "no such file"}
	for _, k := range invalid {
		if strings.Contains(s, k) {
			return statusValidation
		}
	}
	return statusUnknown
}

// copyFile 复制一份文件（会话库被占用时用它的快照）。
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// fileHash 算文件 SHA-256，用来判断「两次复制拿到的是不是同一个字节快照」。
func fileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// verifySnapshot 打开副本并真的遍历一遍全部 key。
//
// bbolt 抓半截文件有时仍能打开，但读某个 key 会报错甚至 panic，
// 所以必须真读一遍才算可用。panic 也在这里接住，当成「这份快照不能用」。
func verifySnapshot(dst string) (*store.KV, int, error) {
	kv, err := store.OpenKV(dst)
	if err != nil {
		return nil, 0, err
	}
	count := 0
	verifyPanic := ""
	func() {
		defer func() {
			if r := recover(); r != nil {
				verifyPanic = fmt.Sprint(r)
			}
		}()
		count, err = kv.Verify()
	}()
	if verifyPanic != "" {
		_ = kv.Close()
		return nil, 0, fmt.Errorf("快照读取 panic: %s", verifyPanic)
	}
	if err != nil {
		_ = kv.Close()
		return nil, count, err
	}
	return kv, count, nil
}

// snapshotKV 复制一份会话库再打开。
//
// 背景：session/kv.db 是 bbolt，独占文件锁。下载器（GUI）开着的时候，
// tgsearch 这个进程无论只读还是读写都会卡在 bolt.Open 上直到超时，
// 于是追更整批报「打开会话存储失败: open bolt: timeout」。
// 文件本身是可以读的，所以这里复制一份到临时目录单独打开：
// 原库一个字节都不动，下载器不受影响，追更也能继续跑。
//
// 一致性：直接拷 bbolt 文件不是事务级快照，理论上有两种残缺：
//  1. 拷到一半原库正在提交，meta 页指向还没落盘的页 → 打开就报错；
//  2. 文件结构完整但读某些 key 时才炸 → 打开能过，用的时候才崩。
//
// 所以这里做两道校验，任何一道不过就重拷：
//
//	· 间隔 120ms 连拷两次，两次 SHA-256 必须完全一致（说明这一瞬间库没在写）；
//	· 打开副本后遍历全部 key（`KV.Verify`），真要读不出来就判不合格。
//
// 最多试 4 轮，仍拿不到就照实报错，绝不把坏副本当成功。
func snapshotKV(path string) (*store.KV, func(), string, error) {
	var lastErr error
	for attempt := 1; attempt <= 4; attempt++ {
		dir, err := os.MkdirTemp("", "tgsearch-kv-")
		if err != nil {
			return nil, nil, "", fmt.Errorf("建临时目录失败: %w", err)
		}
		dst := filepath.Join(dir, "kv.db")

		// 第一道：连拷两次，字节一致才算抓稳
		stable := false
		for hop := 0; hop < 3 && !stable; hop++ {
			if err = copyFile(path, dst); err != nil {
				break
			}
			first, herr := fileHash(dst)
			if herr != nil {
				err = herr
				break
			}
			time.Sleep(120 * time.Millisecond)
			if err = copyFile(path, dst); err != nil {
				break
			}
			second, herr := fileHash(dst)
			if herr != nil {
				err = herr
				break
			}
			stable = first == second
		}
		if err != nil {
			os.RemoveAll(dir)
			return nil, nil, "", fmt.Errorf("复制会话库失败: %w", err)
		}
		if !stable {
			os.RemoveAll(dir)
			lastErr = fmt.Errorf("会话库一直在写，两次复制对不上")
			time.Sleep(time.Duration(attempt) * 150 * time.Millisecond)
			continue
		}

		// 第二道：真的打开并遍历一遍
		kv, keys, verr := verifySnapshot(dst)
		if verr != nil {
			os.RemoveAll(dir)
			lastErr = verr
			time.Sleep(time.Duration(attempt) * 150 * time.Millisecond)
			continue
		}
		// 快照生成时刻以「两次复制比对通过」为界，不代表源库最后一次写入时间。
		createdAt := time.Now().UTC().Format(time.RFC3339)
		fmt.Fprintf(os.Stderr, "[tgsearch] 会话库被其它进程占用，改用只读快照继续（%d 个键，无需关闭下载器）\n", keys)
		return kv, func() { os.RemoveAll(dir) }, createdAt, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("原因未知")
	}
	return nil, nil, "", fmt.Errorf("拿不到可用的会话库快照（最后一次: %v）", lastErr)
}

// openKV 打开会话库；被别的进程占着就退化成快照，并把「怎么读到的」写进 meta。
func openKV(path string) (*store.KV, func(), readMeta, error) {
	meta := newMeta("local")

	st, statErr := os.Stat(path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return nil, nil, meta, meta.fail(statusResourceMissing,
				fmt.Errorf("会话库不存在（%s），请先在下载器里登录或导入会话", path))
		}
		return nil, nil, meta, meta.fail(statusUnknown, fmt.Errorf("读会话库信息失败: %w", statErr))
	}
	if mt := st.ModTime().UTC(); !mt.IsZero() {
		meta.SourceDBMtime = mt.Format(time.RFC3339)
		age := int64(time.Since(mt).Seconds())
		meta.DataAgeSeconds = &age
	}

	// 先用短超时试锁：被占用时立刻知道，不用先干等 5 秒
	kv, err := store.OpenKVWithTimeout(path, 250*time.Millisecond)
	if err == nil {
		return kv, nil, meta, nil
	}
	code := classifyOpenError(err)
	if code != statusResourceLocked {
		return nil, nil, meta, meta.fail(code, fmt.Errorf("打开会话库失败: %w", err))
	}

	meta.DatabaseLocked = true
	meta.ReadMode = "snapshot"
	kv, clean, createdAt, serr := snapshotKV(path)
	if serr != nil {
		// 锁在、连读都读不到（例如对方以独占共享模式打开）：不猜、不空转，直接报占用。
		return nil, nil, meta, meta.fail(statusResourceLocked,
			fmt.Errorf("会话库被占用且拿不到快照: %w", serr))
	}
	meta.SnapshotCreatedAt = createdAt
	meta.Status = statusPartial
	meta.warn("会话库被其它进程占用，本次结果来自只读快照")
	return kv, clean, meta, nil
}

// openClient 拉开会话库并连上 Telegram。
func openClient(seconds int) (*telegram.Client, context.Context, context.CancelFunc, func(), readMeta, error) {
	meta := newMeta("local")
	cfg, err := appcfg.Load()
	if err != nil {
		return nil, nil, nil, nil, meta, meta.fail(statusUnknown, fmt.Errorf("配置加载失败: %w", err))
	}
	if err := os.MkdirAll(cfg.SessionDir(), 0o755); err != nil {
		return nil, nil, nil, nil, meta, meta.fail(statusUnknown, fmt.Errorf("建 session 目录失败: %w", err))
	}
	kv, cleanSnapshot, kvMeta, err := openKV(cfg.SessionDir() + "/kv.db")
	if err != nil {
		return nil, nil, nil, nil, kvMeta, err
	}
	meta = kvMeta
	client := telegram.New(cfg, kv)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	if err := client.Connect(ctx); err != nil {
		cancel()
		_ = kv.Close()
		if cleanSnapshot != nil {
			cleanSnapshot()
		}
		code := statusUnknown
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "auth") || strings.Contains(lower, "未登录") {
			code = statusValidation
		}
		return nil, nil, nil, nil, meta, meta.fail(code, fmt.Errorf("连接 Telegram 失败: %w", err))
	}
	closeAll := func() {
		cancel()
		_ = kv.Close()
		if cleanSnapshot != nil {
			cleanSnapshot()
		}
	}
	return client, ctx, cancel, closeAll, meta, nil
}

// attachMeta 把读取元信息挂到结果 JSON 上（直连路径用：服务端返回的 JSON 里没有 meta）。
func attachMeta(body []byte, m readMeta) []byte {
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return body // 形状不认识就原样返回，不因为加元信息把结果弄坏
	}
	obj["meta"] = m
	out, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return body
	}
	return out
}

// attachBatchMeta 给批量结果的每一条挂上同一份读取元信息（批量只开一次库，meta 一样）。
func attachBatchMeta(raw []byte, m readMeta) []byte {
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return raw
	}
	for i := range items {
		items[i]["meta"] = m
	}
	out, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return raw
	}
	return out
}

// judgeStale 按 -stale-after 判「数据是不是放太久了」。
// 0 表示不判定（默认），避免给现有调用方强加一个阈值。
func judgeStale(m *readMeta, threshold int) {
	if threshold <= 0 || m == nil || m.DataAgeSeconds == nil {
		return
	}
	if *m.DataAgeSeconds > int64(threshold) {
		m.Status = statusDataStale
		code := statusDataStale
		m.ErrorCode = &code
		m.warn(fmt.Sprintf("会话库最后写入距今 %d 秒，超过阈值 %d 秒，结果可能已过期", *m.DataAgeSeconds, threshold))
	}
}

// runDirect 优先直连下载器进程内的只读接口：不碰会话库，也没有快照窗口期。
//
// handled=false 表示「这次别直连、走本地会话库」（接口连不上，或 -direct off）。
// 翻页（-pages>1）与带游标的续翻不走这条：只读接口没有游标。
func runDirect(chatRef, query, kind string, limit int, outPath string) (bool, error) {
	dc, derr := newDirect(directMode)
	if derr == nil {
		start := time.Now()
		body, err := dc.search(context.Background(), searchReq{Chat: chatRef, Query: query, Kind: kind, Limit: limit})
		if err == nil {
			var brief struct {
				ChatTitle string            `json:"chatTitle"`
				Hits      []json.RawMessage `json:"hits"`
			}
			_ = json.Unmarshal(body, &brief)
			meta := newMeta("direct")
			meta.Status = statusSuccess
			if werr := writeResult(attachMeta(body, meta), outPath, meta); werr != nil {
				return true, meta.fail(statusUnknown, werr)
			}
			where := outPath
			if where == "" {
				where = "标准输出"
			}
			fmt.Printf("[tgsearch] 直连 %s | 命中 %d 条 | -> %s（%s）\n",
				brief.ChatTitle, len(brief.Hits), where, time.Since(start).Round(time.Millisecond))
			return true, nil
		}
		if strings.EqualFold(directMode, "on") {
			return true, &statusError{code: statusResourceMissing, err: fmt.Errorf("直连失败: %w", err)}
		}
		fmt.Fprintln(os.Stderr, "[tgsearch] 直连失败，回落本地会话库:", err)
		return false, nil
	}
	if strings.EqualFold(directMode, "on") {
		return true, &statusError{code: statusResourceMissing, err: derr}
	}
	if strings.EqualFold(directMode, "auto") && !silentDirectMiss(derr) {
		fmt.Fprintln(os.Stderr, "[tgsearch] 未直连，走本地会话库:", derr)
	}
	return false, nil
}

func run(chatRef, query, kind, cursor string, pages, limit, seconds int, outPath string) error {
	// 直连只支持「一页、不带游标」：下载器进程内的只读接口没有翻页游标。
	if pages <= 1 && strings.TrimSpace(cursor) == "" {
		if handled, err := runDirect(chatRef, query, kind, limit, outPath); handled {
			return err
		}
	}

	client, ctx, cancel, closeAll, meta, err := openClient(seconds)
	if err != nil {
		return err
	}
	defer closeAll()
	defer cancel()

	global := isGlobalChat(chatRef)
	chatID, chatTitle := int64(0), "全部会话"
	if !global {
		ref, err := client.ResolveChatRef(ctx, chatRef)
		if err != nil {
			return meta.fail(statusValidation, fmt.Errorf("解析频道失败: %w", err))
		}
		chatID, chatTitle = ref.ID, ref.Title
	}

	// 翻页：一次 SearchMessages 只负责凑够 -limit 条命中，想要更多就带着游标接着往下翻。
	// 追更那种「先看第一页，认不出再往下」的用法靠它，不必每次都把全量翻完。
	maxPages := pages
	if maxPages <= 0 {
		maxPages = 1
	}
	if maxPages > 10 {
		maxPages = 10
	}
	q := telegram.SearchQuery{ChatID: chatID, Query: query, Kind: kind, Limit: limit}
	cur := telegram.ParseSearchCursor(cursor)
	if global {
		q.OffsetRate, q.OffsetPeerID, q.OffsetPeerKind, q.OffsetID = cur.Rate, cur.PeerID, cur.PeerKind, cur.OffsetID
	} else {
		q.OffsetID = cur.OffsetID
	}

	hits := make([]outHit, 0, limit)
	seen := make(map[string]bool, limit)
	scanned, total, more, done := 0, 0, false, 0
	nextCursor := ""
	for p := 0; p < maxPages; p++ {
		page, serr := client.SearchMessages(ctx, q)
		if serr != nil {
			if p == 0 {
				return meta.fail(statusUnknown, fmt.Errorf("搜索失败: %w", serr))
			}
			// 后面几页失败不该让整次搜索失败：已经拿到的命中照常返回。
			fmt.Fprintf(os.Stderr, "[tgsearch] 第 %d 页失败（已拿到 %d 条，先返回）：%v\n", p+1, len(hits), serr)
			break
		}
		done++
		scanned += page.Scanned
		if page.Total > total {
			total = page.Total
		}
		more = page.HasMore
		for _, h := range page.Hits {
			// 跨页边界上服务端可能重复返回同一条，按「会话 + 消息 ID」去重。
			key := fmt.Sprintf("%d|%d", h.ChatID, h.Message.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			album := make([]outMedia, 0, len(h.Album))
			for _, m := range h.Album {
				album = append(album, mediaOf(m))
			}
			if len(album) == 0 {
				album = append(album, mediaOf(h.Message))
			}
			hits = append(hits, outHit{
				ID:           h.Message.ID,
				Text:         h.Message.Text,
				Date:         h.Message.Date,
				Grouped:      h.Message.GroupedID,
				Album:        album,
				ChatID:       h.ChatID,
				ChatTitle:    h.ChatName,
				ChatUsername: h.ChatUsername,
				ChatKind:     h.ChatKind,
			})
		}

		if global {
			nextCursor = telegram.FormatSearchCursor(telegram.SearchCursor{
				Rate: page.NextRate, PeerID: page.NextPeerID, PeerKind: page.NextPeerKind, OffsetID: page.NextOffsetID,
			})
			q.OffsetRate, q.OffsetPeerID, q.OffsetPeerKind, q.OffsetID =
				page.NextRate, page.NextPeerID, page.NextPeerKind, page.NextOffsetID
			if !page.HasMore || (page.NextPeerID == 0 && page.NextOffsetID == 0) {
				break
			}
		} else {
			nextCursor = fmt.Sprintf("0|%d|chat|%d", chatID, page.OldestID)
			if !page.HasMore || page.OldestID == 0 {
				break
			}
			q.OffsetID = page.OldestID
		}
	}
	judgeStale(&meta, staleAfterSeconds)

	payload := map[string]any{
		"chatId":    chatID,
		"chatTitle": chatTitle,
		"query":     query,
		"kind":      kind,
		"total":     total,
		"scanned":   scanned,
		"hasMore":   more,
		"pages":     done,
		// nextCursor 原样传给下一次 -cursor 就能接着往下翻（全局是 rate|peer|kind|id）。
		"nextCursor": nextCursor,
		"hits":       hits,
		"meta":       meta,
	}
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return meta.fail(statusValidation, fmt.Errorf("序列化结果失败: %w", err))
	}
	if outPath == "" {
		fmt.Println(string(body))
		return nil
	}
	if err := writeResult(body, outPath, meta); err != nil {
		return meta.fail(statusUnknown, fmt.Errorf("写结果失败: %w", err))
	}
	fmt.Printf("[tgsearch] %s | 命中 %d 条（%d 页）| %s | -> %s\n", chatTitle, len(hits), done, meta.Status, outPath)
	return nil
}

// runBatch 一次打开会话库，进程内并发跑多条搜索（jobs 路）。
func runBatch(reqPath string, jobs, defaultLimit, seconds int, outPath string) error {
	raw, err := os.ReadFile(reqPath)
	if err != nil {
		return fmt.Errorf("读请求文件失败: %w", err)
	}
	var reqs []batchReq
	if err := json.Unmarshal(raw, &reqs); err != nil {
		return fmt.Errorf("请求文件格式不对: %w", err)
	}
	if len(reqs) == 0 {
		return fmt.Errorf("请求文件里没有要搜的东西")
	}
	if jobs < 1 {
		jobs = 1
	}
	if jobs > 5 {
		jobs = 5
	}

	// 优先直连：一次批量就是一次 HTTP 往返，不用复制会话库。
	if dc, derr := newDirect(directMode); derr == nil {
		start := time.Now()
		raw, err := dc.batch(context.Background(), reqs)
		if err == nil {
			meta := newMeta("direct")
			if err := writeResult(attachBatchMeta(raw, meta), outPath, meta); err != nil {
				return meta.fail(statusUnknown, err)
			}
			var items []struct {
				OK bool `json:"ok"`
			}
			_ = json.Unmarshal(raw, &items)
			okCount := 0
			for _, item := range items {
				if item.OK {
					okCount++
				}
			}
			where := outPath
			if where == "" {
				where = "标准输出"
			}
			fmt.Printf("[tgsearch] 直连 批量 %d 条，成功 %d 条 -> %s（%s）\n",
				len(reqs), okCount, where, time.Since(start).Round(time.Millisecond))
			return nil
		}
		if strings.EqualFold(directMode, "on") {
			return &statusError{code: statusResourceMissing, err: fmt.Errorf("直连失败: %w", err)}
		}
		fmt.Fprintln(os.Stderr, "[tgsearch] 直连失败，回落本地会话库:", err)
	} else if strings.EqualFold(directMode, "on") {
		return &statusError{code: statusResourceMissing, err: derr}
	} else if strings.EqualFold(directMode, "auto") && !silentDirectMiss(derr) {
		fmt.Fprintln(os.Stderr, "[tgsearch] 未直连，走本地会话库:", derr)
	}

	client, ctx, cancel, closeAll, meta, err := openClient(seconds*len(reqs)/jobs + 30)
	if err != nil {
		return err
	}
	defer closeAll()
	defer cancel()
	judgeStale(&meta, staleAfterSeconds)

	out := make([]batchResult, len(reqs))
	sem := make(chan struct{}, jobs)
	var wg sync.WaitGroup
	var mu sync.Mutex
	refs := map[string]struct {
		id    int64
		title string
	}{}

	for i, req := range reqs {
		wg.Add(1)
		go func(idx int, req batchReq) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			res := batchResult{Chat: req.Chat, Query: req.Query}
			kind := req.Kind
			if kind == "" {
				kind = "all"
			}
			limit := req.Limit
			if limit <= 0 {
				limit = defaultLimit
			}

			// 同一个频道只解析一次（解析要发请求，重复解析纯属浪费）；
			// chat 留空 = 跨全部会话搜，不需要解析。
			mu.Lock()
			ref, ok := refs[req.Chat]
			mu.Unlock()
			if !ok {
				if isGlobalChat(req.Chat) {
					ref = struct {
						id    int64
						title string
					}{id: 0, title: "全部会话"}
				} else {
					got, err := client.ResolveChatRef(ctx, req.Chat)
					if err != nil {
						res.Error = fmt.Sprintf("解析频道失败: %v", err)
						out[idx] = res
						return
					}
					ref = struct {
						id    int64
						title string
					}{id: got.ID, title: got.Title}
				}
				mu.Lock()
				refs[req.Chat] = ref
				mu.Unlock()
			}

			page, err := client.SearchMessages(ctx, telegram.SearchQuery{
				ChatID: ref.id,
				Query:  req.Query,
				Kind:   kind,
				Limit:  limit,
			})
			if err != nil {
				res.Error = fmt.Sprintf("搜索失败: %v", err)
				out[idx] = res
				return
			}

			hits := make([]outHit, 0, len(page.Hits))
			for _, h := range page.Hits {
				album := make([]outMedia, 0, len(h.Album))
				for _, m := range h.Album {
					album = append(album, mediaOf(m))
				}
				if len(album) == 0 {
					album = append(album, mediaOf(h.Message))
				}
				hits = append(hits, outHit{
					ID:           h.Message.ID,
					Text:         h.Message.Text,
					Date:         h.Message.Date,
					Grouped:      h.Message.GroupedID,
					Album:        album,
					ChatID:       h.ChatID,
					ChatTitle:    h.ChatName,
					ChatUsername: h.ChatUsername,
					ChatKind:     h.ChatKind,
				})
			}

			res.OK = true
			res.Page = map[string]any{
				"chatId":    ref.id,
				"chatTitle": ref.title,
				"query":     req.Query,
				"kind":      kind,
				"total":     page.Total,
				"scanned":   page.Scanned,
				"hasMore":   page.HasMore,
				"hits":      hits,
				"meta":      meta,
			}
			out[idx] = res
		}(i, req)
	}
	wg.Wait()

	body, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return &statusError{code: statusValidation, err: fmt.Errorf("序列化结果失败: %w", err)}
	}
	if outPath == "" {
		fmt.Println(string(body))
		return nil
	}
	if err := writeResult(body, outPath, meta); err != nil {
		return &statusError{code: statusUnknown, err: fmt.Errorf("写结果失败: %w", err)}
	}
	okCount := 0
	for _, r := range out {
		if r.OK {
			okCount++
		}
	}
	fmt.Printf("[tgsearch] 批量 %d 条，成功 %d 条，%d 路并发 | %s -> %s\n", len(reqs), okCount, jobs, meta.Status, outPath)
	return nil
}

func main() {
	chat := flag.String("chat", "", "会话：t.me/xxx、@name 或数字 ID")
	query := flag.String("q", "", "关键词（空表示不按文本过滤，配合 -kind media 用）")
	kind := flag.String("kind", "all", "范围：all / media / photo / document")
	limit := flag.Int("limit", 100, "最多命中条数（最大 100）")
	seconds := flag.Int("timeout", 150, "超时秒数")
	out := flag.String("out", "", "输出 JSON 路径；留空打到标准输出")
	batch := flag.String("batch", "", "批量请求 JSON 路径（[{\"chat\":..,\"q\":..}]），给了就走批量模式")
	jobs := flag.Int("jobs", 2, "批量模式下同时搜几条（1-5）")
	direct := flag.String("direct", "auto", "直连下载器的只读接口：auto（能连就连，失败回落本地）/ on（必须直连）/ off（始终本地）")
	global := flag.Bool("global", false, "不指定会话：在账号能访问的全部会话里搜（messages.searchGlobal），每条命中自带 chatId/chatTitle")
	stale := flag.Int("stale-after", 0, "会话库最后写入距今超过 N 秒就标记 DATA_STALE；0 = 不判定")

	// v0.3.0 资源子命令（Phase C4）。-mode 留空 = 原有搜索模式，行为与 JSON 一个字不变。
	mode := flag.String("mode", "", "模式：留空=原搜索模式；resources=资源发现子命令（配合 -action）")
	action := flag.String("action", "stats", "资源模式的动作："+actionList())
	source := flag.String("source", "", "资源模式：来源 id（-action crawl/probe 用）")
	ref := flag.String("ref", "", "资源模式：候选 ref（-action confirm 用）")
	note := flag.String("note", "", "资源模式：备注（登记候选时用）")
	dbPath := flag.String("db", "", "资源模式：索引库路径；留空用 %APPDATA%\\TelegramDownloader\\search_index.db")
	sessionDir := flag.String("session-dir", "", "资源模式：会话库目录；留空用 %APPDATA% 下的默认目录")
	all := flag.Bool("all", false, "资源模式：对全部启用的源逐个执行（-action crawl 用）")
	pruneConfirm := flag.Bool("confirm", false, "资源模式：-action prune 必须带它才真删（否则只 dry-run）")
	// Phase E 真搜索（-action search）。名字都带 search- 前缀或在 help 里点明用途，
	// 避免与上面原有的 -limit / -global 语义混淆。
	searchQuery := flag.String("query", "", "资源模式 -action search：搜索关键词")
	scope := flag.String("scope", "all", "资源模式 -action search：channels=只搜频道（可翻页）/ joined=频道+群组全域（快）/ all=同 joined")
	pages := flag.Int("pages", 0, "翻几页：旧模式默认 1；资源模式 -action search 默认 2（每页凑够 -limit 条命中）")
	maxChats := flag.Int("max-chats", 200, "资源模式 -action search：-per-channel 深度模式最多扫多少个已加入频道")
	searchCursor := flag.String("cursor", "", "续翻游标：旧模式传上次输出的 nextCursor；-action search 传 nextCursor")
	perChannel := flag.Bool("per-channel", false, "资源模式 -action search：逐个已加入频道 messages.search（慢，深挖用）")
	flag.Parse()
	directMode = *direct
	staleAfterSeconds = *stale

	if strings.EqualFold(strings.TrimSpace(*mode), "resources") {
		os.Exit(runResources(resFlags{
			action:     *action,
			source:     *source,
			ref:        *ref,
			note:       *note,
			dbPath:     *dbPath,
			sessionDir: *sessionDir,
			all:        *all,
			confirm:    *pruneConfirm,
			timeout:    *seconds,
			out:        *out,
			limit:      *limit,
			query:      *searchQuery,
			scope:      *scope,
			pages:      *pages,
			maxChats:   *maxChats,
			cursor:     *searchCursor,
			perChannel: *perChannel,
		}))
	}

	if *batch != "" {
		if err := runBatch(*batch, *jobs, *limit, *seconds, *out); err != nil {
			fmt.Fprintln(os.Stderr, "[tgsearch] 失败:", errText(err))
			os.Exit(1)
		}
		return
	}
	if *chat == "" && !*global {
		// 没给 -chat 也没给 -global：以前直接报错退出。现在改成跨会话搜，
		// 因为追更清单允许「不填频道」，但必须提示一句，免得用户以为是单频道结果。
		fmt.Fprintln(os.Stderr, "[tgsearch] 没给 -chat，按 -global 处理：在全部会话里搜")
	}
	if err := run(*chat, *query, *kind, *searchCursor, *pages, *limit, *seconds, *out); err != nil {
		fmt.Fprintln(os.Stderr, "[tgsearch] 失败:", errText(err))
		os.Exit(1)
	}
}
