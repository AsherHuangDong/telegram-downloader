> 说明：文中出现的 `D:\tools\...`、`C:\Users\...` 是开发机的默认路径，换机器时按 [../SKILL.md](../SKILL.md) 的「环境与默认路径」表覆盖即可，流程不变。

# 构建、验证与排障

## 构建与测试

**第 0 步（新 clone 必做）**：`frontend/dist` 不在仓库里（`.gitignore` 挡掉），`main.go` 用 `//go:embed all:frontend/dist`。所以先 `npm --prefix frontend ci; npm --prefix frontend run build`（或直接 `scripts\build.ps1`）生成前端，再走下面的 `go build`。没做这步会报 `pattern all:frontend/dist: no matching files found`。

```powershell
$REPO = 'D:\tools\telegram-downloader'      # 换成你的 clone 路径
$GO   = 'D:\tools\_toolchain\go-1.26.12'    # 换成你的 Go 根目录；PATH 里有 go 也可省略
$env:GOROOT = $GO
$env:PATH = "$GO\bin;C:\Program Files\nodejs;$env:USERPROFILE\go\bin;" + $env:PATH
$env:GOTOOLCHAIN = 'local'
cd $REPO

go build ./...
wails3 generate bindings -clean -ts -i   # Go 服务签名/模型变了才需要
wails3 task build                        # 产出 bin\telegram-downloader.exe
cd frontend; npx tsc --noEmit; cd ..
go test ./internal/download/ ./internal/store/ ./internal/telegram/ ./internal/localapi/ ./internal/service/
```

判断是否成功：`(Get-Item bin\telegram-downloader.exe).LastWriteTime` 是刚才。`wails3 task build` 结尾 `Remove-item *.syso` 可能让退出码变 1，不代表失败。

重建 exe 前必须先停掉正在跑的客户端（文件被占用）：

```powershell
Stop-Process -Name telegram-downloader -Force -ErrorAction SilentlyContinue
Start-Sleep -Milliseconds 800
# ... 构建 ...
Start-Process D:\tools\telegram-downloader\bin\telegram-downloader.exe
```

前端改了样式：`frontend/index.html` 的 `style.css?v=N` 递增。

## 真机沙箱验证（不污染真实数据）

思路：用 env 把数据目录/下载目录指到临时目录，复制一份真实 `session\kv.db`（登录态）进去，跑一个临时 harness 起任务，中途 `os.Exit(0)` 模拟强杀，再跑一次看还原。

```powershell
$root='D:\tools\telegram-downloader\_verify\pXX'
New-Item -ItemType Directory -Force -Path "$root\data\session","$root\dl" | Out-Null
Copy-Item "$env:APPDATA\TelegramDownloader\session\kv.db" "$root\data\session\kv.db" -Force
$env:TD_GUI_DATA_DIR="$root\data"; $env:TD_GUI_DOWNLOAD_DIR="$root\dl"
go build -o "$root\vXX.exe" ./internal/verifyXX
$env:MODE='start'; & "$root\vXX.exe"    # 起任务 → 睡一会儿 → os.Exit(0)
$env:MODE='';     & "$root\vXX.exe"    # 再启动 → 打印还原的任务与断点
```

harness 骨架（`internal/verifyXX/main.go`，按当时的构造函数签名核对再写）：

```go
cfg := appcfg.Load()                                  // 读 env：数据目录/下载目录
kv, _ := store.OpenKV(filepath.Join(cfg.SessionDir(), "kv.db"))
h, _ := store.OpenHistory(filepath.Join(cfg.DataDir(), "history.db"))
tg := telegram.New(kv, cfg)                           // 登录态来自复制过来的 kv.db
tg.Connect(ctx)
m := download.NewManager(download.Options{
    Resolver: &download.MediaResolver{...},
    History:  service.NewHistoryWriter(h),
    Partial:  service.NewPartialStore(h),
    PoolProvider: func() dcpool.Pool { return tg.Pool(ctx) },
    Threads: cfg.Threads, Limit: 2,
})
if os.Getenv("MODE") == "start" {
    m.Start(dir, items)            // 比如 @jam_smith 的 msg 4813（37MB 视频）
    time.Sleep(millis)             // 用 env 调，验证「0 字节」和「已下几 MB」两种
    os.Exit(0)                     // 模拟被强杀
}
fmt.Println("还原任务数 =", m.RestoreResumable())
for _, t := range m.List() { fmt.Printf("  %s: %d 条目 状态=%s 已下=%s\n", t.ID, len(t.Items), t.Status, human(t.DownloadedBytes)) }
```

验完删除 `internal/verifyXX` 与 `_verify\`，工作区保持干净（harness 不进提交）。

## 读库排障

`history.db` 与 `kv.db` 被运行中进程独占，先停进程；只想看 `history.db` 也可以只读复制：

```powershell
$src="$env:APPDATA\TelegramDownloader\history.db"; $dst="$env:TEMP\history-copy.db"
$fs=[IO.File]::Open($src,'Open','Read','ReadWrite'); $o=[IO.File]::Create($dst); $fs.CopyTo($o); $o.Close(); $fs.Close()
```

机器上没有 sqlite3 CLI，查数据用临时 Go 程序（`internal/dbdump`，验完删）调 `store.OpenHistory` 打开复制件：

- `SELECT COUNT(*) FROM download_partial` —— 断点是否真的落库（0 条 + 目录里有 `.tmp` = 断点没写进去）。
- `SELECT status, COUNT(*) FROM download_history GROUP BY status` —— 终态分布。
- `PRAGMA table_info(download_partial)` —— 确认 `task_id` 列在（老库要跑过一次才算迁移）。

旁证：下载目录里 `.tmp` 的数量/大小/创建时间、exe 时间戳、Windows 应用事件日志（是否有崩溃）。

## 提交检查清单

1. `go build ./...` + 相关包 `go test` + `npx tsc --noEmit` 全绿。
2. 删除临时 harness（`internal/verify*`、`internal/dbdump`、`_verify\`）。
3. `git status` 只含预期改动；确认没有 `*.db`、`session/`、`bin/`、`frontend/dist`。
4. 写一条 `docs/PhaseNN-<一句中文>.md`：现象、取证事实、根因、改法、单测、真机验证输出（用户后续排障全靠这堆文档）。
5. `git add -A && git commit -m "PhaseNN: ..."`，然后 `git push origin main`（远程 `AsherHuangDong/telegram-downloader`，public）。
