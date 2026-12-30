// Command e2e 是下载器的端到端验收入口（无 GUI）。
//
//	go run ./cmd/e2e -mode gen        生成沙箱素材与假消息 JSON
//	go run ./cmd/e2e -mode sandbox    跑 8 条沙箱用例（本地 HTTP 分片源）
//	go run ./cmd/e2e -mode real -links https://t.me/xxx/1,https://t.me/xxx/2
//	go run ./cmd/e2e -mode scan -chat mtdjai8 -maxmb 50
//
// 证据落在 -out 目录（默认 C:\Users\Public\e2e-tel-r10）：report.json、
// report.md、sandbox-manifest.json、dl\ 落盘文件、data-real\ 数据目录副本。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
	"github.com/iyear/tdl/core/dcpool"
	"github.com/iyear/tdl/core/tmedia"

	"github.com/pczx/telegram-downloader/internal/appcfg"
	"github.com/pczx/telegram-downloader/internal/download"
	"github.com/pczx/telegram-downloader/internal/e2e"
	"github.com/pczx/telegram-downloader/internal/service"
	"github.com/pczx/telegram-downloader/internal/store"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// 沙箱素材与用例定义。
//
// 文件名故意覆盖三类：纯中文、中英混排带空格、超长（>100 字符）；
// 另外还有带全角符号的、图片、音频、4MB 多分片大文件，以及一条断网续传。
var sandboxSpecs = []struct {
	id        string
	note      string
	source    string // 素材文件名（ASCII，造起来省事）
	fileName  string // 解析出来的真实文件名（中文/空格/超长）
	ff        []string
	breakAt   int64
	outageMS  int
	msgIDBase int
}{
	{
		id: "S1", note: "纯中文文件名，3 秒 mp4",
		source: "s1.mp4", fileName: "金鳞岂是池中物-第01集.mp4",
		ff: []string{"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=25", "-t", "3",
			"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p"},
	},
	{
		id: "S2", note: "中英混排 + 空格",
		source: "s2.mp4", fileName: "my test clip 02 第02集.mp4",
		ff: []string{"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=25", "-t", "4",
			"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p"},
	},
	{
		id: "S3", note: "超长文件名（120+ 字符）",
		source: "s3.mp4",
		fileName: "这是一个非常非常长的中文文件名用来验证超长文件名在解析下载落盘改名全链路都不会被截断也不会超出" +
			"Windows 路径上限-第一部分-第二部分-第三部分-第四部分-第五部分-第03集.mp4",
		ff: []string{"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=25", "-t", "5",
			"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p"},
	},
	{
		id: "S4", note: "全角括号 + # & 等特殊字符",
		source: "s4.mp4", fileName: "【合集】第3集（高清）#标签&测试.mp4",
		ff: []string{"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=25", "-t", "6",
			"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p"},
	},
	{
		id: "S5", note: "图片用例（jpeg 可解码）",
		source: "s5.jpg", fileName: "相册-封面 01.jpg",
		ff: []string{"-f", "lavfi", "-i", "testsrc2=size=1280x720", "-frames:v", "1"},
	},
	{
		id: "S6", note: "4MB 多分片大文件",
		source: "s6.mp4", fileName: "bulk 4MB 第06集.mp4",
		ff: []string{"-f", "lavfi", "-i", "testsrc2=size=480x270:rate=25", "-t", "30",
			"-c:v", "libx264", "-preset", "veryfast", "-b:v", "1100k", "-pix_fmt", "yuv420p"},
	},
	{
		id: "S7", note: "音频用例（mp3，ffprobe 有时长）",
		source: "s7.mp3", fileName: "音频 第07集.mp3",
		ff: []string{"-f", "lavfi", "-i", "sine=frequency=440:duration=5",
			"-c:a", "libmp3lame", "-b:a", "128k"},
	},
	{
		id: "S8", note: "中途断网 1 次 + 断点续传",
		source: "s8.mp4", fileName: "断网续传 第08集.mp4",
		ff: []string{"-f", "lavfi", "-i", "testsrc2=size=480x270:rate=25", "-t", "22",
			"-c:v", "libx264", "-preset", "veryfast", "-b:v", "1100k", "-pix_fmt", "yuv420p"},
		breakAt:  1024 * 1024,
		outageMS: 4000,
	},
}

func main() {
	var (
		mode     = flag.String("mode", "sandbox", "gen | sandbox | real | scan | report | regress | parse | chats")
		out      = flag.String("out", `C:\Users\Public\e2e-tel-r10`, "证据目录")
		assets   = flag.String("assets", "", "素材目录（默认 <out>\\assets）")
		manifest = flag.String("manifest", "", "假消息 JSON（默认 <out>\\sandbox-manifest.json）")
		dlDir    = flag.String("dl", "", "下载目录（默认 <out>\\dl）")
		dataDir  = flag.String("data", "", "真实模式用的数据目录副本（默认 <out>\\data-real）")
		srcData  = flag.String("srcdata", "", "要复制的原始数据目录（默认 %APPDATA%\\TelegramDownloader）")
		links    = flag.String("links", "", "真实模式：逗号分隔的消息链接")
		chat     = flag.String("chat", "mtdjai8", "scan 模式：频道用户名")
		maxMB    = flag.Int64("maxmb", 50, "scan 模式：只列不超过该大小的文件")
		threads  = flag.Int("threads", 4, "单文件分片并发")
		limit    = flag.Int("limit", 2, "同时下载文件数")
		timeout  = flag.Duration("timeout", 6*time.Minute, "单条用例超时")
	)
	flag.Parse()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if *assets == "" {
		*assets = filepath.Join(*out, "assets")
	}
	if *manifest == "" {
		*manifest = filepath.Join(*out, "sandbox-manifest.json")
	}
	if *dlDir == "" {
		*dlDir = filepath.Join(*out, "dl")
	}
	if *dataDir == "" {
		*dataDir = filepath.Join(*out, "data-real")
	}

	switch *mode {
	case "gen":
		must(e2e.EnsureDir(*assets))
		must(e2e.EnsureDir(*out))
		cases := genAssets(ctx, *assets)
		must(writeManifest(*manifest, cases))
		fmt.Printf("素材目录：%s\n假消息 JSON：%s\n", *assets, *manifest)
		for _, c := range cases {
			fmt.Printf("%s  %-42s %10d B  %s\n", c.ID, c.FileName, c.Bytes, c.SHA256[:16])
		}
	case "sandbox":
		runSandbox(ctx, *out, *manifest, *dlDir, *threads, *limit, *timeout)
	case "real":
		runReal(ctx, *out, *dlDir, *dataDir, *srcData, *links, *threads, *limit, *timeout)
	case "scan":
		runScan(ctx, *srcData, *chat, *maxMB)
	case "regress":
		runRegress(ctx, *out, *assets, *dlDir, *threads, *limit, *timeout)
	case "parse":
		runParse(ctx, *out, *dataDir, *srcData, *links)
	case "chats":
		runChats(ctx, *out, *dataDir, *srcData)
	case "report":
		rep := collect(*out, *dlDir)
		must(writeReport(*out, rep))
	default:
		fmt.Fprintf(os.Stderr, "未知 mode：%s\n", *mode)
		os.Exit(2)
	}
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "失败：", err)
		os.Exit(1)
	}
}

// genAssets 用 ffmpeg 造 8 份真实可播放/可解码的素材，并量出真实字节数与 SHA-256。
func genAssets(ctx context.Context, dir string) []e2e.Case {
	ff := os.Getenv("FFMPEG")
	if ff == "" {
		ff = "ffmpeg"
	}
	out := make([]e2e.Case, 0, len(sandboxSpecs))
	for i, sp := range sandboxSpecs {
		dst := filepath.Join(dir, sp.source)
		args := []string{"-y", "-loglevel", "error"}
		args = append(args, sp.ff...)
		args = append(args, dst)
		cmd := exec.CommandContext(ctx, ff, args...)
		if b, err := cmd.CombinedOutput(); err != nil {
			must(fmt.Errorf("生成 %s 失败：%v\n%s", sp.source, err, b))
		}
		size, err := e2e.FileBytes(dst)
		must(err)
		sum, err := e2e.SHA256File(dst)
		must(err)

		c := e2e.Case{
			ID:         sp.id,
			Kind:       "sandbox",
			Link:       fmt.Sprintf("https://t.me/e2e_sandbox/%d", 9000+i),
			ChatID:     -100100 - int64(i),
			MessageID:  9000 + i,
			ChatName:   "沙箱频道（假消息）",
			FileName:   sp.fileName,
			MimeType:   mimeOf(sp.fileName),
			Bytes:      size,
			SHA256:     sum,
			BreakAfter: sp.breakAt,
			OutageMS:   sp.outageMS,
			Note:       sp.note,
		}
		out = append(out, c)
	}
	return out
}

func mimeOf(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4":
		return "video/mp4"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".mp3":
		return "audio/mpeg"
	case ".png":
		return "image/png"
	default:
		return "application/octet-stream"
	}
}

func writeManifest(path string, cases []e2e.Case) error {
	b, err := json.MarshalIndent(cases, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func readManifest(path string) ([]e2e.Case, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cases []e2e.Case
	if err := json.Unmarshal(b, &cases); err != nil {
		return nil, err
	}
	return cases, nil
}

// runSandbox 跑 8 条沙箱用例：链接 → 解析 → 分片 → 落盘 → 校验。
func runSandbox(ctx context.Context, out, manifest, dlDir string, threads, limit int, timeout time.Duration) {
	cases, err := readManifest(manifest)
	must(err)
	must(e2e.EnsureDir(dlDir))

	src := make(map[string]string, len(cases))
	for _, c := range cases {
		p := filepath.Join(filepath.Dir(manifest), "assets")
		src[c.ID] = filepath.Join(p, strings.ToLower(c.ID)+".mp4")
		// 素材扩展名与解析名不一定一致，按 ID 找真实文件。
		matches, _ := filepath.Glob(filepath.Join(p, c.ID+".*"))
		if len(matches) == 0 {
			matches, _ = filepath.Glob(filepath.Join(p, strings.ToLower(c.ID)+".*"))
		}
		if len(matches) == 0 {
			must(fmt.Errorf("找不到用例 %s 的素材", c.ID))
		}
		src[c.ID] = matches[0]
	}

	sbx, err := e2e.NewSandbox(cases, src)
	must(err)
	defer sbx.Close()
	fmt.Printf("沙箱源：%s\n", sbx.Base())

	partials := e2e.NewMemPartials()
	m := e2e.SandboxDownloader(sbx, cases, threads, limit, partials)
	recs := make([]e2e.Record, 0, len(cases))

	for _, c := range cases {
		rec := e2e.Record{
			ID: c.ID, Kind: "sandbox", Link: c.Link,
			ChatID: c.ChatID, MessageID: c.MessageID, ChatName: c.ChatName,
			ResolvedName: c.FileName, ResolvedBytes: c.Bytes,
			SourceSHA256: c.SHA256,
		}
		started := time.Now()
		taskID, serr := m.Start(ctx, dlDir, []download.ItemSpec{e2e.MakeItem(c)})
		if serr != nil {
			rec.Status = "start_failed"
			rec.Fail = serr.Error()
			rec.Seconds = time.Since(started).Seconds()
			recs = append(recs, rec)
			continue
		}
		task, done := e2e.WaitTask(ctx, m, taskID, timeout)
		rec.Status = string(task.Status)
		rec.ErrorCode = string(task.ErrorCode)
		rec.Error = task.Error

		// 断网用例：先记下断点位置，等静默期过去再续传。
		if c.BreakAfter > 0 && task.Status == download.StatusFailed {
			// 以磁盘上的 .tmp 为准：快照里的 Downloaded 是节流后的进度，可能滞后。
			// 断点位置以「断点记录里的连续字节数」为准：
			// 临时文件长度可能因为后面的分片先落盘而变大，那个数会把断点说大。
			rec.BreakBytes = partials.Bytes(c.ChatID, c.MessageID)
			if rec.BreakBytes == 0 {
				if fp, ok := e2e.FirstFile(task); ok {
					rec.BreakBytes = fp.Downloaded
				}
			}
			fmt.Printf("%s 断网失败：%s（错误码 %s，已落盘 %d B），等待静默期后续传…\n",
				c.ID, task.Error, task.ErrorCode, rec.BreakBytes)
			time.Sleep(time.Duration(c.OutageMS+500) * time.Millisecond)
			if rerr := m.ResumeUnfinished(ctx, taskID); rerr != nil {
				fmt.Printf("%s 续传发起失败：%v\n", c.ID, rerr)
			}
			task, done = e2e.WaitTask(ctx, m, taskID, timeout)
			rec.Resumed = true
			rec.ResumeBytes = task.ResumeBytes
			rec.Status = string(task.Status)
			rec.ErrorCode = string(task.ErrorCode)
			rec.Error = task.Error
		}
		rec.Seconds = time.Since(started).Seconds()
		if !done {
			rec.Fail = e2e.ErrTimeout.Error()
			recs = append(recs, rec)
			continue
		}
		if fp, ok := e2e.FirstFile(task); ok {
			rec.SavedPath = fp.Path
			rec.Note = fp.Note
			if rec.SavedPath == "" {
				rec.SavedPath = e2e.SavedPathOf(task, dlDir)
			}
		}
		e2e.Verify(ctx, &rec, src[c.ID])
		recs = append(recs, rec)
		fmt.Printf("%s %s  %-46s %9d B  %5.2fs  %s\n",
			c.ID, okMark(rec.OK), c.FileName, rec.SavedBytes, rec.Seconds, rec.Probe)
		if !rec.OK {
			fmt.Printf("   ↳ %s\n", rec.Fail)
			fmt.Printf("   ↳ status=%s code=%s err=%s\n", rec.Status, rec.ErrorCode, rec.Error)
			if fp, ok := e2e.FirstFile(task); ok {
				fmt.Printf("   ↳ file: status=%s err=%s code=%s path=%s\n", fp.Status, fp.Error, fp.Code, fp.Path)
			}
		}
	}

	rep := e2e.Report{
		GeneratedAt: time.Now().Format("2006-01-02 15:04:05"),
		Dir:         dlDir,
		Records:     recs,
		Leftovers:   e2e.Leftovers(dlDir),
	}
	rep.Total = len(recs)
	for _, r := range recs {
		if r.OK && r.Kind == "sandbox" {
			rep.Sandbox++
		}
		if r.OK && r.Kind == "real" {
			rep.Real++
		}
	}
	rep.TotalOK = rep.Sandbox + rep.Real
	must(writeReport(out, rep))
	printSummary(rep)
	if rep.TotalOK != rep.Total {
		os.Exit(1)
	}
}

// runReal 跑真实用例：复制数据目录 → 登录（复用会话）→ 链接解析 → 真实下载。
func runReal(ctx context.Context, out, dlDir, dataDir, srcData, links string, threads, limit int, timeout time.Duration) {
	if srcData == "" {
		srcData = filepath.Join(os.Getenv("APPDATA"), "TelegramDownloader")
	}
	if strings.TrimSpace(links) == "" {
		fmt.Fprintln(os.Stderr, "real 模式需要 -links")
		os.Exit(2)
	}
	must(e2e.EnsureDir(dlDir))
	must(copyDataDir(srcData, dataDir))
	must(os.Setenv(appcfg.EnvDataDir, dataDir))

	cfg, err := appcfg.Load()
	must(err)

	kvBefore, err := kvCount(cfg.SessionDir() + string(os.PathSeparator) + "kv.db")
	must(err)
	origBefore, err := kvCount(filepath.Join(srcData, "session", "kv.db"))
	must(err)

	kv, err := store.OpenKVWithTimeout(cfg.SessionDir()+string(os.PathSeparator)+"kv.db", 10*time.Second)
	must(err)
	defer func() { _ = kv.Close() }()

	history, err := store.OpenHistory(cfg.DatabasePath())
	must(err)
	defer func() { _ = history.Close() }()

	client := telegram.New(cfg, kv)
	if err := client.Connect(ctx); err != nil {
		must(fmt.Errorf("连接 Telegram 失败：%w", err))
	}

	m := download.NewManager(download.Options{
		Resolver: &download.MediaResolver{
			Resolve:    client.ResolveMedia,
			ResolveDoc: client.ResolveDocID,
		},
		History: service.NewHistoryWriter(history),
		Partial: service.NewPartialStore(history),
		PoolProvider: func() dcpool.Pool {
			return client.Pool(context.Background())
		},
		Threads: threads,
		Limit:   limit,
	})

	recs := make([]e2e.Record, 0, 2)
	for i, raw := range strings.Split(links, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		rec := e2e.Record{ID: fmt.Sprintf("R%d", i+1), Kind: "real", Link: raw}
		started := time.Now()
		target, terr := client.ResolveMessageLink(ctx, raw)
		if terr != nil {
			rec.Status = "resolve_failed"
			rec.Fail = terr.Error()
			rec.Seconds = time.Since(started).Seconds()
			recs = append(recs, rec)
			continue
		}
		rec.ChatID, rec.ChatName, rec.MessageID = target.ChatID, target.ChatName, target.MessageID

		preview, perr := client.PreviewLink(ctx, raw)
		if perr == nil {
			rec.ResolvedName = preview.FileName
			rec.ResolvedBytes = preview.Size
		}

		taskID, serr := m.Start(ctx, dlDir, []download.ItemSpec{{
			ChatID:       target.ChatID,
			ChatName:     target.ChatName,
			MessageID:    target.MessageID,
			OriginalName: preview.FileName,
			Caption:      preview.Caption,
		}})
		if serr != nil {
			rec.Status = "start_failed"
			rec.Fail = serr.Error()
			rec.Seconds = time.Since(started).Seconds()
			recs = append(recs, rec)
			continue
		}
		task, done := e2e.WaitTask(ctx, m, taskID, timeout)
		rec.Seconds = time.Since(started).Seconds()
		rec.Status = string(task.Status)
		rec.ErrorCode = string(task.ErrorCode)
		rec.Error = task.Error
		if !done {
			rec.Fail = e2e.ErrTimeout.Error()
			recs = append(recs, rec)
			continue
		}
		if fp, ok := e2e.FirstFile(task); ok {
			rec.SavedPath = fp.Path
			rec.Note = fp.Note
			if rec.ResolvedName == "" {
				rec.ResolvedName = fp.Name
			}
			if rec.ResolvedBytes == 0 {
				rec.ResolvedBytes = fp.Total
			}
		}
		e2e.Verify(ctx, &rec, "")
		recs = append(recs, rec)
		fmt.Printf("%s %s  %-40s %9d B  %5.2fs  %s\n",
			rec.ID, okMark(rec.OK), rec.ResolvedName, rec.SavedBytes, rec.Seconds, rec.Probe)
		if !rec.OK {
			fmt.Printf("   ↳ %s\n", rec.Fail)
		}
	}

	_ = kv.Close()
	kvAfter, err := kvCount(cfg.SessionDir() + string(os.PathSeparator) + "kv.db")
	must(err)
	origAfter, err := kvCount(filepath.Join(srcData, "session", "kv.db"))
	must(err)

	rep := loadForReal(out, dlDir)
	rep.Records = append(rep.Records, recs...)
	rep.KVPath = cfg.SessionDir() + string(os.PathSeparator) + "kv.db"
	rep.KVBefore, rep.KVAfter = kvBefore, kvAfter
	rep.RealDataBefore, rep.RealDataAfter = origBefore, origAfter
	rep.GeneratedAt = time.Now().Format("2006-01-02 15:04:05")
	rep.Leftovers = append(rep.Leftovers, e2e.Leftovers(dlDir)...)
	rep.Total = len(rep.Records)
	rep.Sandbox, rep.Real, rep.TotalOK = 0, 0, 0
	for _, r := range rep.Records {
		if !r.OK {
			continue
		}
		rep.TotalOK++
		if r.Kind == "real" {
			rep.Real++
		} else {
			rep.Sandbox++
		}
	}
	must(writeReport(out, rep))
	printSummary(rep)
}

// runScan 列出频道里 ≤maxMB 的媒体，用来挑真实用例。
func runScan(ctx context.Context, srcData, chat string, maxMB int64) {
	if srcData == "" {
		srcData = filepath.Join(os.Getenv("APPDATA"), "TelegramDownloader")
	}
	cfg := appcfg.Config{DataDir: srcData}
	cfg, err := appcfg.Load()
	must(err)
	kv, err := store.OpenKVWithTimeout(cfg.SessionDir()+string(os.PathSeparator)+"kv.db", 10*time.Second)
	must(err)
	defer func() { _ = kv.Close() }()
	client := telegram.New(cfg, kv)
	must(client.Connect(ctx))

	manager := client.Peers(ctx)
	if manager == nil {
		must(fmt.Errorf("peers 管理器没就绪"))
	}
	peer, err := manager.Resolve(ctx, chat)
	must(err)
	res, err := client.API().MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
		Peer:  peer.InputPeer(),
		Limit: 100,
	})
	must(err)
	limit := maxMB * 1024 * 1024
	var n int
	fmt.Printf("频道：%s（%d）\n", peer.VisibleName(), peer.ID())
	switch v := res.(type) {
	case *tg.MessagesChannelMessages:
		for _, raw := range v.Messages {
			msg, ok := raw.(*tg.Message)
			if !ok {
				continue
			}
			media, ok := tmedia.GetMedia(msg)
			if !ok || media.Size > limit {
				continue
			}
			n++
			fmt.Printf("  id=%-8d %10d B  %s\n", msg.ID, media.Size, media.Name)
		}
	default:
		fmt.Printf("返回类型 %T，没解析\n", res)
	}
	fmt.Printf("合计 %d 条 ≤ %d MB\n", n, maxMB)
}

func kvCount(path string) (int, error) {
	kv, err := store.OpenKVWithTimeout(path, 10*time.Second)
	if err != nil {
		return 0, fmt.Errorf("打开 %s 失败：%w", path, err)
	}
	defer func() { _ = kv.Close() }()
	return kv.Verify()
}

// copyDataDir 把原始数据目录复制一份，真实用例只在副本上跑。
func copyDataDir(src, dst string) error {
	must(e2e.EnsureDir(dst))
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		rel, rerr := filepath.Rel(src, path)
		if rerr != nil {
			return rerr
		}
		// 只复制会话库与历史库：日志、索引缓存这些不需要，也避免半写状态。
		if info.IsDir() {
			name := info.Name()
			if rel != "." && name != "session" && name != "." {
				// 顶层目录里只有 session 需要递归；其它目录跳过。
				if !strings.HasPrefix(rel, "session") {
					return filepath.SkipDir
				}
			}
			return e2e.EnsureDir(filepath.Join(dst, rel))
		}
		if !strings.HasPrefix(rel, "session") && filepath.Base(path) != "history.db" {
			return nil
		}
		must(e2e.EnsureDir(filepath.Dir(filepath.Join(dst, rel))))
		return copyFile(path, filepath.Join(dst, rel))
	})
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}

// loadReport 读上一轮报告（没有就新建）。报告本身不裁剪任何记录。
func loadReport(out, dlDir string) e2e.Report {
	b, err := os.ReadFile(filepath.Join(out, "report.json"))
	if err != nil {
		return e2e.Report{Dir: dlDir}
	}
	var rep e2e.Report
	if json.Unmarshal(b, &rep) != nil {
		return e2e.Report{Dir: dlDir}
	}
	return rep
}

// loadForReal 读上一轮报告并去掉旧的「真网络」记录：重跑真实用例时不该叠两份。
func loadForReal(out, dlDir string) e2e.Report {
	rep := loadReport(out, dlDir)
	kept := rep.Records[:0]
	for _, r := range rep.Records {
		if r.Kind != "real" {
			kept = append(kept, r)
		}
	}
	rep.Records = kept
	return rep
}

func collect(out, dlDir string) e2e.Report {
	rep := loadReport(out, dlDir)
	rep.GeneratedAt = time.Now().Format("2006-01-02 15:04:05")
	return rep
}

func okMark(ok bool) string {
	if ok {
		return "OK  "
	}
	return "FAIL"
}

func printSummary(rep e2e.Report) {
	fmt.Println()
	fmt.Printf("合计：%d/%d 可用（沙箱 %d、真网络 %d）\n", rep.TotalOK, rep.Total, rep.Sandbox, rep.Real)
	if len(rep.Leftovers) > 0 {
		fmt.Printf("残留 .tmp/.part：%d 个\n", len(rep.Leftovers))
		for _, p := range rep.Leftovers {
			fmt.Println("  ", p)
		}
	} else {
		fmt.Println("残留 .tmp/.part：0")
	}
	if rep.KVPath != "" {
		fmt.Printf("kv.db 键数：%d → %d（%s）\n", rep.KVBefore, rep.KVAfter, rep.KVPath)
	}
	if rep.RealDataBefore > 0 {
		fmt.Printf("原始数据目录 kv.db 键数：%d → %d\n", rep.RealDataBefore, rep.RealDataAfter)
	}
}

// writeReport 落 report.json + report.md。
func writeReport(out string, rep e2e.Report) error {
	must(e2e.EnsureDir(out))
	if rep.Leftovers == nil {
		rep.Leftovers = []string{}
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "report.json"), b, 0o644); err != nil {
		return err
	}

	var sb strings.Builder
	sb.WriteString("# Telegram 下载器 端到端验收报告（Phase66 / 第十轮）\n\n")
	fmt.Fprintf(&sb, "生成时间：%s\n\n", rep.GeneratedAt)
	fmt.Fprintf(&sb, "- 合计可用：**%d/%d**（沙箱 %d、真网络 %d）\n", rep.TotalOK, rep.Total, rep.Sandbox, rep.Real)
	fmt.Fprintf(&sb, "- 残留 `.tmp`/`.part`：%d\n", len(rep.Leftovers))
	for _, p := range rep.Leftovers {
		fmt.Fprintf(&sb, "  - `%s`\n", p)
	}
	if rep.KVPath != "" {
		fmt.Fprintf(&sb, "- kv.db 键数：%d → %d（`%s`）\n", rep.KVBefore, rep.KVAfter, rep.KVPath)
	}
	if rep.RealDataBefore > 0 {
		fmt.Fprintf(&sb, "- 原始数据目录 kv.db 键数：%d → %d\n", rep.RealDataBefore, rep.RealDataAfter)
	}
	sb.WriteString("\n| 编号 | 来源 | 链接/消息 | 文件名 | 字节 | 落盘路径 | SHA-256（前16） | 判定 | 耗时 |\n")
	sb.WriteString("|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range rep.Records {
		mark := "✅"
		if !r.OK {
			mark = "❌ " + r.Fail
		}
		sb.WriteString(fmt.Sprintf("| %s | %s | %s | %s | %d | `%s` | `%s` | %s | %.2fs |\n",
			r.ID, r.Kind, r.Link, r.ResolvedName, r.SavedBytes, r.SavedPath,
			short(r.SavedSHA256), mark, r.Seconds))
	}
	sb.WriteString("\n## 逐条证据\n")
	for _, r := range rep.Records {
		sb.WriteString(fmt.Sprintf("\n### %s（%s）\n", r.ID, r.Kind))
		fmt.Fprintf(&sb, "- 链接/消息：%s（chatId=%d，messageId=%d，%s）\n", r.Link, r.ChatID, r.MessageID, r.ChatName)
		fmt.Fprintf(&sb, "- 解析出的文件名与大小：%s，%d B\n", r.ResolvedName, r.ResolvedBytes)
		fmt.Fprintf(&sb, "- 落盘路径：`%s`\n", r.SavedPath)
		fmt.Fprintf(&sb, "- 字节数：%d（源 %d）\n", r.SavedBytes, r.ResolvedBytes)
		fmt.Fprintf(&sb, "- SHA-256：落盘 `%s`\n", r.SavedSHA256)
		if r.SourceSHA256 != "" {
			fmt.Fprintf(&sb, "- SHA-256：源   `%s`\n", r.SourceSHA256)
		}
		fmt.Fprintf(&sb, "- 校验：%s\n", r.Probe)
		if r.BreakBytes > 0 || r.Resumed {
			fmt.Fprintf(&sb, "- 断网续传：断网时已连续落盘 %d B，续传后 %s\n", r.BreakBytes, map[bool]string{true: "完成", false: "仍失败"}[r.OK])
		}
		fmt.Fprintf(&sb, "- 任务状态：%s（耗时 %.2fs）\n", r.Status, r.Seconds)
		if !r.OK {
			fmt.Fprintf(&sb, "- 判定：❌ %s\n", r.Fail)
		} else {
			sb.WriteString("- 判定：✅ 可用\n")
		}
	}
	sb.WriteString("\n## 断言口径\n\n")
	sb.WriteString("1. 字节数与源一致、SHA-256 与源一致（沙箱源文件由 ffmpeg 现造，大小/摘要现场测得）；\n")
	sb.WriteString("2. 可播放/可解码：ffprobe 时长 > 0，或图片能被 Go 标准库解码出 >0 的宽高；\n")
	sb.WriteString("3. 任务状态必须是 completed；\n")
	sb.WriteString("4. 下载目录里 .tmp/.part 残留必须为 0；\n")
	sb.WriteString("5. kv.db 前后都能打开（可解析）且键数不变。\n")
	return os.WriteFile(filepath.Join(out, "report.md"), []byte(sb.String()), 0o644)
}

func short(s string) string {
	if len(s) > 16 {
		return s[:16]
	}
	return s
}

var _ = peers.Peer(nil)
