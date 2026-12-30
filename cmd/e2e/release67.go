package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pczx/telegram-downloader/internal/appcfg"
	"github.com/pczx/telegram-downloader/internal/download"
	"github.com/pczx/telegram-downloader/internal/e2e"
	"github.com/pczx/telegram-downloader/internal/store"
	"github.com/pczx/telegram-downloader/internal/telegram"
	"github.com/pczx/telegram-downloader/internal/version"
)

// 发布回归（Phase67）专用的三个固定命名用例：纯中文、带空格、200+ 字符超长名。
//
// 素材复用第十轮那套（ffmpeg 造的真文件），只是把「解析出来的文件名」换成发布回归
// 要盯的三种，这样下载引擎、断点、校验全是仓库真代码，不是为回归另写一条路径。
var regressSpecs = []struct {
	ID   string
	Name string
	Src  string // 复用素材的用例号：S1 中文 / S2 空格 / S6 多分片
}{
	{ID: "G1", Name: "回归-第01集.mp4", Src: "S1"},
	{ID: "G2", Name: "回归 第02集 带空格.mp4", Src: "S2"},
	// 22 组 ×7 字 = 154 … 取 28 组让文件名超过 200 字符（Windows 全路径仍 <260）。
	{ID: "G3", Name: strings.Repeat("超长文件名回归", 28) + "-第03集.mp4", Src: "S6"},
}

// regRecord 是一条发布回归文件证据。
type regRecord struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	NameChars  int     `json:"nameChars"`
	Kind       string  `json:"kind"`
	Status     string  `json:"status"`
	ErrorCode  string  `json:"errorCode,omitempty"`
	Error      string  `json:"error,omitempty"`
	SrcBytes   int64   `json:"srcBytes"`
	SrcSHA256  string  `json:"srcSha256"`
	SavedPath  string  `json:"savedPath"`
	SavedBytes int64   `json:"savedBytes"`
	SavedSHA   string  `json:"savedSha256"`
	Percent    float64 `json:"percent"`
	Seconds    float64 `json:"seconds"`
	Probe      string  `json:"probe,omitempty"`
	OK         bool    `json:"ok"`
	Fail       string  `json:"fail,omitempty"`
}

// runRegress 跑发布回归的三个文件：全部完成、字节数与源一致。
func runRegress(ctx context.Context, out, assets, dlDir string, threads, limit int, timeout time.Duration) {
	must(e2e.EnsureDir(assets))
	must(e2e.EnsureDir(dlDir))

	// 素材缺失就现造（与第十轮同一套 ffmpeg 定义）。
	if len(mustGlob(assets, "S1")) == 0 {
		fmt.Println("素材缺失，先造素材…")
		genAssets(ctx, assets)
	}

	cases := make([]e2e.Case, 0, len(regressSpecs))
	src := make(map[string]string, len(regressSpecs))
	for i, sp := range regressSpecs {
		matches := mustGlob(assets, sp.Src)
		if len(matches) == 0 {
			must(fmt.Errorf("找不到素材用例 %s", sp.Src))
		}
		n, err := e2e.FileBytes(matches[0])
		must(err)
		sum, err := e2e.SHA256File(matches[0])
		must(err)
		cases = append(cases, e2e.Case{
			ID:        sp.ID,
			Kind:      "sandbox",
			ChatID:    int64(9000000000 + i),
			MessageID: i + 1,
			ChatName:  "发布回归沙箱",
			FileName:  sp.Name,
			MimeType:  mimeOf(sp.Name),
			Bytes:     n,
			SHA256:    sum,
			Link:      fmt.Sprintf("https://t.me/regress/%d", i+1),
			Note:      "release-r11 沙箱",
		})
		src[sp.ID] = matches[0]
	}

	sbx, err := e2e.NewSandbox(cases, src)
	must(err)
	defer sbx.Close()
	fmt.Printf("沙箱源：%s\n", sbx.Base())

	partials := e2e.NewMemPartials()
	m := e2e.SandboxDownloader(sbx, cases, threads, limit, partials)

	recs := make([]regRecord, 0, len(cases))
	for _, c := range cases {
		rec := regRecord{
			ID: c.ID, Name: c.FileName, NameChars: len([]rune(c.FileName)),
			Kind: "sandbox", SrcBytes: c.Bytes, SrcSHA256: c.SHA256,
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
		rec.Seconds = time.Since(started).Seconds()
		if !done {
			rec.Fail = e2e.ErrTimeout.Error()
			recs = append(recs, rec)
			continue
		}
		if fp, ok := e2e.FirstFile(task); ok {
			rec.SavedPath = fp.Path
			if fp.Total > 0 {
				rec.Percent = float64(fp.Downloaded) * 100 / float64(fp.Total)
			}
			if rec.SavedPath == "" {
				rec.SavedPath = e2e.SavedPathOf(task, dlDir)
			}
		}
		if rec.SavedPath == "" {
			rec.Fail = "落盘路径为空"
		} else {
			rec.SavedBytes, _ = e2e.FileBytes(rec.SavedPath)
			rec.SavedSHA, _ = e2e.SHA256File(rec.SavedPath)
			probe, _ := e2e.Probe(ctx, rec.SavedPath)
			rec.Probe = probe
			switch {
			case rec.SavedBytes != c.Bytes:
				rec.Fail = fmt.Sprintf("字节数不一致：源 %d / 落盘 %d", c.Bytes, rec.SavedBytes)
			case !strings.EqualFold(rec.SavedSHA, c.SHA256):
				rec.Fail = "SHA-256 不一致"
			case task.Status != download.StatusCompleted:
				rec.Fail = "任务状态不是完成：" + string(task.Status)
			case rec.Percent < 99.999:
				rec.Fail = fmt.Sprintf("进度不是 100%%：%.2f", rec.Percent)
			}
		}
		rec.OK = rec.Fail == ""
		recs = append(recs, rec)

		mark := "FAIL"
		if rec.OK {
			mark = "OK"
		}
		fmt.Printf("%s %s  %-46s %9d B  %5.2fs  进度=%.0f%%  名长=%d\n",
			c.ID, mark, shortName(c.FileName, 44), rec.SavedBytes, rec.Seconds, rec.Percent, rec.NameChars)
		if !rec.OK {
			fmt.Printf("   ↳ %s（status=%s code=%s）\n", rec.Fail, rec.Status, rec.ErrorCode)
		}
	}

	sum := struct {
		GeneratedAt string      `json:"generatedAt"`
		Version     string      `json:"version"`
		Dir         string      `json:"dir"`
		Records     []regRecord `json:"records"`
		Leftovers   []string    `json:"leftovers"`
		OK          int         `json:"ok"`
		Total       int         `json:"total"`
	}{
		GeneratedAt: time.Now().Format("2006-01-02 15:04:05"),
		Version:     version.Version,
		Dir:         dlDir,
		Records:     recs,
		Leftovers:   e2e.Leftovers(dlDir),
		Total:       len(recs),
	}
	for _, r := range recs {
		if r.OK {
			sum.OK++
		}
	}
	blob, _ := json.MarshalIndent(sum, "", "  ")
	must(os.WriteFile(filepath.Join(out, "regress.json"), append(blob, '\n'), 0o644))
	fmt.Printf("\n回归：%d/%d 通过，残留 %d 个文件\n", sum.OK, sum.Total, len(sum.Leftovers))
	if sum.OK != sum.Total {
		os.Exit(1)
	}
}

// parseItem 是「只解析不下载」的一条证据。
type parseItem struct {
	Link      string  `json:"link"`
	ChatID    int64   `json:"chatId"`
	ChatName  string  `json:"chatName"`
	MessageID int     `json:"messageId"`
	FileName  string  `json:"fileName"`
	Size      int64   `json:"size"`
	MediaKind string  `json:"mediaKind"`
	Seconds   float64 `json:"seconds"`
	OK        bool    `json:"ok"`
	Fail      string  `json:"fail,omitempty"`
}

// runParse 只做链接解析（不下载）：证明真会话能解析出文件名与大小。
func runParse(ctx context.Context, out, dataDir, srcData, links string) {
	if srcData == "" {
		srcData = filepath.Join(os.Getenv("APPDATA"), "TelegramDownloader")
	}
	must(copyDataDir(srcData, dataDir))
	must(os.Setenv(appcfg.EnvDataDir, dataDir))

	cfg, err := appcfg.Load()
	must(err)
	kv, err := store.OpenKVWithTimeout(cfg.SessionDir()+string(os.PathSeparator)+"kv.db", 10*time.Second)
	must(err)
	defer func() { _ = kv.Close() }()

	client := telegram.New(cfg, kv)
	if err := client.Connect(ctx); err != nil {
		must(fmt.Errorf("连接 Telegram 失败：%w", err))
	}

	items := make([]parseItem, 0, 4)
	for _, raw := range strings.Split(links, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		it := parseItem{Link: raw}
		started := time.Now()
		preview, perr := client.PreviewLink(ctx, raw)
		it.Seconds = time.Since(started).Seconds()
		if perr != nil {
			it.Fail = perr.Error()
		} else {
			it.ChatID, it.ChatName, it.MessageID = preview.ChatID, preview.ChatName, preview.MessageID
			it.FileName, it.Size, it.MediaKind = preview.FileName, preview.Size, string(preview.MediaKind)
			it.OK = preview.Size > 0 && preview.FileName != ""
			if !it.OK {
				it.Fail = "解析结果缺文件名或大小"
			}
		}
		items = append(items, it)
		fmt.Printf("%s  chat=%s  msg=%d  name=%s  size=%d  %.2fs\n",
			it.Link, it.ChatName, it.MessageID, it.FileName, it.Size, it.Seconds)
	}

	blob, _ := json.MarshalIndent(items, "", "  ")
	must(os.WriteFile(filepath.Join(out, "parse.json"), append(blob, '\n'), 0o644))
	for _, it := range items {
		if !it.OK {
			os.Exit(1)
		}
	}
}

// chatsStat 是「数据兼容」用的会话数与未读总数。
//
// ChatsFirst50 / UnreadFirst50 是「首屏那一页」的数字：前端首屏就是 list(0, 50, "")，
// 拿 200 条去跟启动日志里的 50 条对，永远对不上——那不是数据不兼容，是口径不同。
type chatsStat struct {
	Version       string   `json:"version"`
	DataDir       string   `json:"dataDir"`
	ChatsFirst50  int      `json:"chatsFirst50"`
	UnreadFirst50 int      `json:"unreadFirst50"`
	Chats         int      `json:"chats"`
	Unread        int      `json:"unread"`
	KVKeys        int      `json:"kvKeys"`
	IDsDigest     string   `json:"idsDigest"`
	Titles        []string `json:"titles"`
	Seconds       float64  `json:"seconds"`
}

// runChats 在数据目录副本上量「会话数 / 未读总数」，给数据兼容做基线。
//
// 直接调用 App 里同一个 ChatService.ListChats 用的那个 client.ListChats：
// 旧版 exe 没有启动日志，这条 CLI 读的是同一份旧 kv.db、同一条读取路径，
// 拿它当基线，再用新 exe 的 chats-ready 去对，才不会自己跟自己对。
func runChats(ctx context.Context, out, dataDir, srcData string) {
	if srcData == "" {
		srcData = filepath.Join(os.Getenv("APPDATA"), "TelegramDownloader")
	}
	// 复制已在外面做过时，允许直接指一个现成副本（-data 存在就不覆盖）。
	if _, err := os.Stat(filepath.Join(dataDir, "session", "kv.db")); err != nil {
		must(copyDataDir(srcData, dataDir))
	}
	must(os.Setenv(appcfg.EnvDataDir, dataDir))

	cfg, err := appcfg.Load()
	must(err)
	kvPath := cfg.SessionDir() + string(os.PathSeparator) + "kv.db"
	keys, err := kvCount(kvPath)
	must(err)
	kv, err := store.OpenKVWithTimeout(kvPath, 10*time.Second)
	must(err)
	defer func() { _ = kv.Close() }()

	client := telegram.New(cfg, kv)
	if err := client.Connect(ctx); err != nil {
		must(fmt.Errorf("连接 Telegram 失败：%w", err))
	}

	started := time.Now()
	firstPage, err := client.ListChats(ctx, telegram.ChatQuery{Limit: 50})
	must(err)
	list, err := client.ListChats(ctx, telegram.ChatQuery{Limit: 200})
	must(err)
	st := chatsStat{
		Version:   version.Version,
		DataDir:   cfg.DataDir,
		Chats:     len(list),
		KVKeys:    keys,
		IDsDigest: telegram.ChatIDsDigest(firstPage),
		Seconds:   time.Since(started).Seconds(),
	}
	for _, c := range firstPage {
		st.UnreadFirst50 += c.UnreadCount
	}
	st.ChatsFirst50 = len(firstPage)
	for _, c := range list {
		st.Unread += c.UnreadCount
		if len(st.Titles) < 200 {
			st.Titles = append(st.Titles, c.Title)
		}
	}
	blob, _ := json.MarshalIndent(st, "", "  ")
	must(os.WriteFile(filepath.Join(out, "chats.json"), append(blob, '\n'), 0o644))
	fmt.Printf("首屏(50) 会话数=%d 未读=%d | 全量(200) 会话数=%d 未读=%d | kv键=%d | ids=%s | 版本=%s 用时=%.2fs\n",
		st.ChatsFirst50, st.UnreadFirst50, st.Chats, st.Unread, st.KVKeys, st.IDsDigest, st.Version, st.Seconds)
}

// mustGlob 按用例号找素材文件：第十轮造的是 s1.mp4 这种小写名，两种都试。
func mustGlob(dir, id string) []string {
	for _, pat := range []string{id + ".*", strings.ToLower(id) + ".*", strings.ToUpper(id) + ".*"} {
		if m, _ := filepath.Glob(filepath.Join(dir, pat)); len(m) > 0 {
			return m
		}
	}
	return nil
}

func shortName(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
