# Phase 2 · 步骤 1：桌面运行时验证操作说明

> 目标：在本机跑通 Wails v3 开发模式，并**实测**「Go 后端 → React 前端」的事件动态推送。
> 本文档只覆盖步骤 1。真实账号 E2E（步骤 2）与聊天/下载验证（步骤 3）在步骤 1 通过后开始。

---

## 〇、验证结论（已实测通过）

**步骤 1 已在本机完成验证，结果见 `docs/evidence/`。**

| 验证项 | 结果 | 证据 |
|---|---|---|
| Wails v3 桌面窗口创建 | ✅ 窗口正常出现，标题 `Window 1`，1000×618 | `evidence/phase2-清理后正式构建.png` |
| 前端完整渲染 | ✅ Wails/React 标志、标题、输入框、页脚全部渲染 | 同上 |
| **后端 → 前端事件推送（`time`）** | ✅ 面板计数持续增长，实测 **已接收 27 次** | 同上 |
| **前端 → 后端 → 前端 完整往返（`dev:probe`）** | ✅ `已接收 1 次 · last=seq=1 @ 2026-12-12T08:29:31+08:00` | `evidence/phase2-事件推送验证.png` |
| Go 构建 / vet / 测试 | ✅ 全 0 退出码 | `go build/vet/test ./...` |
| TS 类型检查 + 打包 | ✅ 通过 | `npm run build` |

> ⚠️ **过程中踩到并已定位一个真实问题**：WebView2 在某些情况下**只启动浏览器进程、不启动渲染进程**，
> 导致窗口全白。根因与处置见 [第七、八节](#七常见问题排查)。这不是本项目的代码缺陷——
> 用官方原始模板复现出同样的现象，换一个 WebView2 profile 目录即恢复。

---

## 一、结论先行

| 项目 | 结论 |
|---|---|
| 启动命令 | `powershell -NoProfile -ExecutionPolicy Bypass -File D:\tools\telegram-downloader\scripts\dev.ps1` |
| 是否需要手工设置环境变量 | **不需要**，脚本已全部设置；也可用 `-Check` 只做自检 |
| 前端入口 | `frontend/src/main.tsx` → `frontend/index.html`，Vite dev server 在 `http://localhost:9245` |
| Go 后端入口 | `main.go`（`package main`），`application.New(...)` + `app.Run()` |
| 事件验证方法 | 应用内新增的「Phase 2 运行时验证」面板，两条独立证据链 |
| 探针处理 | 已从根目录迁出：编译期断言 → `internal/apicheck`；GUI 认证器 → `internal/tgauth`；根目录已无探针文件 |

---

## 二、已安装的工具链（实测版本）

| 组件 | 版本 | 位置 | 说明 |
|---|---|---|---|
| Go | **1.26.12** | `D:\tools\_toolchain\go-1.26.12` | 独立安装，未污染系统 PATH |
| Wails CLI | **v3.1.0** | `C:\Users\黄东\go\bin\wails3.exe` | 最新稳定版 |
| go-task | **3.44.1** | `C:\Users\黄东\go\bin\task.exe` | **本次新装**，官方 dev 配置依赖它（见下） |
| Node.js | v22.23.4 | 系统 PATH | 模板要求 |
| npm | 10.9.9 | 系统 PATH | 模板要求 |

> **为什么新装 go-task**：官方模板 `build/config.yml` 的 `dev_mode.executes` 里写的是
> `wails3 task common:dev:frontend` 与 `wails3 task run`，这两条命令由 go-task 解释执行。
> 没有 `task.exe` 时 `wails3 dev` 会直接失败。

---

## 三、启动方式

### 3.1 推荐：一键脚本

```powershell
# 仅做环境自检，不启动
powershell -NoProfile -ExecutionPolicy Bypass -File D:\tools\telegram-downloader\scripts\dev.ps1 -Check

# 启动开发会话（前端 HMR + Go 热重载）
powershell -NoProfile -ExecutionPolicy Bypass -File D:\tools\telegram-downloader\scripts\dev.ps1
```

自检输出示例（已实测）：

```
=== 环境自检 ===
项目根目录 : D:\tools\telegram-downloader
GOROOT     : D:\tools\_toolchain\go-1.26.12
GOPROXY    : https://goproxy.cn,direct
GOTOOLCHAIN: local
go version go1.26.12 windows/amd64
[OK] C:\Users\黄东\go\bin\wails3.exe
[OK] C:\Users\黄东\go\bin\task.exe
[OK] node v22.23.4
```

### 3.2 等价的手工命令

若你想手工复现（等价于脚本内部逻辑）：

```powershell
$env:GOROOT      = 'D:\tools\_toolchain\go-1.26.12'
$env:PATH        = "$env:GOROOT\bin;C:\Users\黄东\go\bin;$env:PATH"
$env:GOPROXY     = 'https://goproxy.cn,direct'
$env:GOTOOLCHAIN = 'local'
Set-Location 'D:\tools\telegram-downloader'
& 'C:\Users\黄东\go\bin\wails3.exe' dev -config ./build/config.yml -port 9245
```

### 3.3 环境变量说明

| 变量 | 值 | 为什么需要 |
|---|---|---|
| `GOROOT` | `D:\tools\_toolchain\go-1.26.12` | Go 未装在系统 PATH，必须显式指定 |
| `PATH` | 追加 `$GOROOT\bin` 与 `C:\Users\黄东\go\bin` | 前者提供 `go`/`gofmt`，后者提供 `wails3`/`task` |
| `GOPROXY` | `https://goproxy.cn,direct` | 依赖拉取加速 |
| `GOTOOLCHAIN` | `local` | 禁止 Go 自动下载其他工具链，避免版本漂移 |
| `FRONTEND_DEVSERVER_URL` | `http://localhost:9245` | **由 `wails3 dev` 自动设置**，无需手工配置 |

> `FRONTEND_DEVSERVER_URL` 是 Wails v3 dev 模式的关键机制：
> 非 `production` 构建下，资源服务器会读这个变量并把请求**反向代理**到 Vite dev server
> （源码：`internal/assetserver/build_dev.go:160` `GetDevServerURL()`、
> `internal/assetserver/build_dev.go:109` 的 `httputil.NewSingleHostReverseProxy`）。
> 这就是为什么改前端代码能热更新，而 `main.go` 里仍是 `URL: "/"`。
> `wails3 dev` 设置它的位置：`internal/commands/dev.go:82-84`。

### 3.4 `wails3 dev` 实际做了什么

依据 `build/config.yml` 的 `dev_mode.executes`，它按顺序做三件事：

| 阶段 | 命令 | 作用 | 类型 |
|---|---|---|---|
| 1 | `wails3 build DEV=true` | 用 `DEV=true` 编译 Go 二进制到 `bin/telegram-downloader.exe` | blocking |
| 2 | `wails3 task common:dev:frontend` | 在 `frontend/` 跑 `npm run dev -- --port 9245 --strictPort` | background |
| 3 | `wails3 task run` | 运行 `bin/telegram-downloader.exe`，此时它已被注入 `FRONTEND_DEVSERVER_URL` | primary |

---

## 四、入口代码位置

### 4.1 前端

| 项 | 路径 |
|---|---|
| HTML 宿主 | `frontend/index.html` |
| React 挂载 | `frontend/src/main.tsx` |
| 根组件 | `frontend/src/App.tsx` |
| **本次新增验证面板** | `frontend/src/DevProbePanel.tsx` |
| 样式 | `frontend/public/style.css` |
| Vite 配置 | `frontend/vite.config.ts`（`host: 127.0.0.1`, `port: 9245`, `strictPort: true`） |
| 生成的 TS 绑定 | `frontend/bindings/`（`wails3 generate bindings -ts -i` 产出，勿手改） |

### 4.2 Go 后端

| 项 | 路径 |
|---|---|
| 应用入口 | `main.go` |
| 服务注册 | `main.go` 的 `Services: []application.Service{...}` |
| 事件推送验证服务 | `internal/eventprobe/service.go` |
| 编译期 API 断言 | `internal/apicheck/apicheck.go` |
| GUI 认证器（步骤 2/3 用） | `internal/tgauth/gui.go` |
| 连接诊断工具 | `cmd/connprobe/main.go` |

---

## 五、事件动态推送测试方法

### 5.1 验证装置的设计

`internal/eventprobe` 注册了一个带类型的事件：

```go
const EventName = "dev:probe"

type Payload struct {
    Seq  int64  `json:"seq"`
    Time string `json:"time"`
}

func init() {
    application.RegisterEvent[Payload](EventName)
}
```

服务方法 `Emit()` 会自增序号并推送事件：

```go
func (s *Service) Emit() (int64, error) {
    app := application.Get()
    seq := s.seq.Add(1)
    app.Event.Emit(EventName, Payload{Seq: seq, Time: time.Now().Format(time.RFC3339Nano)})
    return seq, nil
}
```

绑定生成器已确认发现它（实测输出）：
`Processed: 387 Packages, 2 Services, 3 Methods, 0 Enums, 1 Model, 2 Events`

生成的 TS 常量：`frontend/bindings/events/index.ts` → `export const DevProbe = "dev:probe";`

### 5.2 两条独立证据链

界面上的「Phase 2 运行时验证」面板同时观察两件事：

| 事件 | 发起方 | 验证内容 | 通过标准 |
|---|---|---|---|
| `time` | **后端定时器**，每秒主动推送 | 后端自发推送链路通畅；前端订阅未丢事件 | 「已接收」计数**持续增长**，与右下角时钟同步跳动 |
| `dev:probe` | **用户点击按钮** → 前端调后端 → 后端 Emit | IPC 调用 + 事件回推的完整闭环（含载荷） | 点一次按钮，「已接收」+1，`last` 显示 `seq=N @ 时间戳`，且 N 每次 +1 |

> 两条链路互相独立：一条不经过前端主动调用（排除"只是函数返回了值"的假象），
> 一条走完整往返（排除"只收到了空事件"的假象）。

### 5.3 操作步骤与**实测结果**

1. 执行 `scripts\dev.ps1`
2. 等待应用窗口出现（标题 `Window 1`）
3. 观察窗口中部的 **「Phase 2 运行时验证」** 面板：
   - `time` 行：应看到 `已接收 N 次`，N 持续增长
   - `dev:probe` 行：初始为 `已接收 0 次`
4. 点击 **「发送测试事件」** 按钮
5. 确认 `dev:probe` 行变为 `已接收 1 次 · last=seq=1 @ 2026-...`
6. 再点 2–3 次，确认 seq 依次为 2、3、4（顺序不乱、不丢事件）
7. 确认右下角时钟（模板自带 `time` 事件）与面板 `time` 行都在刷新

**本机实测记录（2026-12-12 08:29–08:31）**：

| 时点 | 观测 |
|---|---|
| 08:29:50 截图 | `time` → `已接收 23 次 · 最后 08:29:50`（绿点）；`dev:probe` → `已接收 1 次 · 最后 seq=1 @ 2026-12-12T08:29:31.777999+08:00`（绿点） |
| 08:31:12 截图（清理诊断代码后的正式构建） | `time` → `已接收 27 次 · 最后 08:31:12`（绿点） |

> `time` 计数持续增长 = 后端每秒主动推送被前端稳定接收；
> `dev:probe` 从 0 变 1 且带 seq 与时间戳 = 前端调用后端成功 **且** 事件回到前端，完整往返成立。

### 5.4 附加验证：热更新与 Go 热重载

| 验证项 | 操作 | 预期 |
|---|---|---|
| 前端 HMR | 在 `frontend/src/DevProbePanel.tsx` 里改一处文案并保存 | 窗口内文字**自动更新**，无需重启 |
| Go 热重载 | 在 `main.go` 里改一处 `Title` 并保存 | Wails dev watcher 重新编译并重启应用，窗口标题变化 |

---

## 六、我在本环境已实测通过的部分（供你对照）

以下是我在当前机器上**实际执行并观测到**的结果，可作为"命令是否正确"的基准：

| 检查项 | 方法 | 结果 |
|---|---|---|
| 环境自检脚本 | 执行 `dev.ps1 -Check` | 退出码 0，Go / wails3 / task / node 全部 `[OK]` |
| Go 编译 | `go build -o bin\telegram-downloader.exe .` | 退出码 0，产出 18.9 MB 二进制 |
| Go 静态检查 | `go vet ./...` | 退出码 0，无告警 |
| 单元测试 | `go test ./...` | 全部 ok |
| TS 类型检查 + 打包 | `npm run build`（含 `tsc`） | 通过，49 modules，产物 173.86 kB |
| 绑定生成 | `wails3 generate bindings -ts -i` | 2 Services / 3 Methods / 1 Model / 2 Events |
| **Vite dev server** | `Invoke-WebRequest http://localhost:9245/` | **HTTP 200**，返回含 `/@react-refresh` 的 HTML（证明 HMR 已挂载） |
| **dev 模式 Go 构建** | 观察 `bin\telegram-downloader.exe` 时间戳 | 自动重新生成，18.3 MB |
| **应用窗口创建** | `tasklist /v` | 窗口标题 `Window 1`，会话 1，用户 `DESKTOP-A5EM7D2\黄东` |
| **窗口实际渲染** | ffmpeg 抓桌面截图 | ✅ 完整渲染 Wails+React 界面与验证面板（见 `evidence/`） |
| **事件动态推送** | 面板计数 | ✅ `time` 已接收 27 次；`dev:probe` 已接收 1 次（seq=1） |
| **WebView2 渲染进程** | 查进程树 `--type=` | ✅ `crashpad-handler / gpu-process / utility ×2 / renderer` |

> **截图方法的重要提示**：用 `ffmpeg gdigrab -i title="窗口标题"` 抓**单个窗口**时，
> WebView2 走 DirectComposition 合成，GDI 抓不到，**会误报成全白**。
> 必须抓**整屏**（`-i desktop`）才能看到真实内容。这条曾让我误判了相当久。

---

## 七、常见问题排查

| 现象 | 原因 | 处理 |
|---|---|---|
| `go: command not found` | 未设置 `GOROOT` / `PATH` | 用 `scripts\dev.ps1` 启动，不要手工敲 `wails3 dev` |
| `task: command not found` | go-task 未安装 | `go install github.com/go-task/task/v3/cmd/task@v3.44.1` |
| `port 9245 already in use` | 上一次 dev 会话没退干净 | 停掉占用进程，或用 `-Port 9246` 换端口（两处都要改） |
| `FRONTEND_DEVSERVER_URL` 未生效 | 直接跑了 `bin\*.exe` 而非 `wails3 dev` | 必须用 `wails3 dev`；裸 exe 走的是内嵌资源（生产模式） |
| **窗口全白（重要）** | **WebView2 只启动了浏览器/GPU 进程，没有启动渲染进程**，导航停在 about:blank | 见下方「八、白屏根因与处置」 |
| 面板里 `time` 计数不动 | 事件订阅未建立 | 确认前端是通过 `wails3 dev` 启动的；检查 DevTools Console 报错 |
| 脚本中文乱码 | PS 5.1 按 ANSI 读 UTF-8 | 脚本已加 UTF-8 BOM；若自行新建 `.ps1`，务必带 BOM 或改用纯 ASCII |

---

## 八、白屏根因与处置（实测定位）

### 8.1 现象

应用进程正常启动、窗口正常创建（`tasklist /v` 显示标题 `Window 1`），
但**窗口内容全白**，前端完全没渲染。

### 8.2 定位过程（全部有据可查）

| 环节 | 证据 |
|---|---|
| WebView2 日志 | `msedgewebview2.exe` 启动了 `gpu-process` 与 `utility`，**从未出现 `renderer`** |
| Chromium 导航记录 | 只有 `DidFinishNavigation uncommitted initial navigation`（即 about:blank），从未导航到真实 URL |
| Wails 自身日志 | `ERR webview2: no navigation available for renderer recovery` → 对应 `COREWEBVIEW2_PROCESS_FAILED_KIND_RENDER_PROCESS_EXITED`（源码 `webview_window_windows.go:3351-3375`） |
| 执行 JS 探针 | 在页面里执行 `document.title = ...`，**标题始终不变** → 页面 JS 从未运行 |
| 排除前端代码 | 同一份 `frontend/dist` 用静态服务器 + 无头 Edge 加载，**渲染完全正常**（截图确认） |
| 排除本项目代码 | 用官方原始 Wails 模板复现出**同样现象** |
| 排除资源来源 | dev 模式（Vite 代理）与 production 模式（内嵌资源）都复现 |
| 排除 Chromium 开关 | `--disable-gpu` / `--disable-gpu-sandbox` / `--no-sandbox` / `--in-process-gpu` / `--disable-features=RendererCodeIntegrity` / `UseVisualHosting` 六种组合全部无效 |
| 排除启动上下文 | 由 `explorer.exe`（交互式桌面 shell）启动，父进程确认为 explorer.exe，仍然复现 |
| **定位到触发条件** | **同一个二进制换一个文件名（即换一个 WebView2 profile 目录）后立刻正常渲染** |

### 8.3 结论

触发条件是 **WebView2 的用户数据目录（profile）状态异常**。
Wails v3 默认把 WebView2 profile 放在 `%APPDATA%\<可执行文件名>.exe`
（源码 `application_options.go:296`）。

在本机实测中，被**强制结束**（`Stop-Process -Force`）过的实例会留下
损坏或被占用的 profile，导致后续同 profile 启动时：

- 浏览器进程、GPU 进程、utility 进程照常启动；
- 但**渲染进程不再被创建**，导航永远停在 about:blank；
- 表现为窗口全白，且日志里只看到 `RENDER_PROCESS_EXITED`。

换一个干净的 profile 目录后，一切正常。

### 8.4 处置方法

**优先（推荐）**：正常关闭窗口，不要强杀进程。强杀是本问题的直接诱因。

**已经白屏时**：

```powershell
# 1) 确认没有残留实例
Get-Process telegram-downloader -ErrorAction SilentlyContinue | Stop-Process -Force

# 2) 删掉损坏的 WebView2 profile（应用自己的缓存目录，不含任何业务数据）
Remove-Item "$env:APPDATA\telegram-downloader.exe" -Recurse -Force -ErrorAction SilentlyContinue

# 3) 重新启动
```

> profile 目录里只有 WebView2 的浏览器缓存与本地设置，**不含 Telegram 账号信息**，
> 删除后首次启动会重新生成，不影响任何业务数据。

---

## 九、探针整理评估（回应你的第 3 点）

**结论：值得整理，已完成。** 原来的 `probe_core.go` / `probe_auth.go` 放在根 `main` 包里，
带 `//go:build probe` 标签，属于"临时探针污染正式业务代码"。现调整为：

| 原来 | 现在 | 位置 | 性质 |
|---|---|---|---|
| `probe_core.go` | `internal/apicheck/apicheck.go` + `apicheck_test.go` | 独立包 | **编译期断言哨兵**：上游 API 漂移会在构建期立即失败 |
| `probe_auth.go`（`guiAuthenticator`） | `internal/tgauth/gui.go` + `gui_test.go` | 独立包 | **正式业务代码**：步骤 2/3 的二维码/手机号登录直接用，带单元测试 |
| 根目录 | 仅保留 `main.go` + `greetservice.go` | — | 业务代码目录干净 |

关键改进：原来的探针**只是"调用一次不报错"**，并不能锁定返回值个数
（例如 `downloader.New` 实际只返回 `*Downloader`，但探针写成 `_, _ = downloader.New(...)`，
那其实是个二元组赋值，根本没断言返回个数）。
现在 `internal/apicheck` 改用「函数值赋给具名函数类型」的写法，
**同时锁定参数类型、参数个数、返回值个数**：

```go
_ func(downloader.Options) *downloader.Downloader = downloader.New
_ func(*telegram.Client, int64, ...telegram.Middleware) dcpool.Pool = dcpool.NewPool
_ func(tg.MessageClass) (*tmedia.Media, bool) = tmedia.GetMedia
```

并通过 `main.go` 的匿名导入参与**每一次**构建：

```go
_ "github.com/pczx/telegram-downloader/internal/apicheck"
```

---

## 十、顺带核实的 API 事实（供步骤 2/3 直接引用）

均为 `github.com/iyear/tdl/core@v0.20.4` 实测源码：

| 事实 | 源码位置 |
|---|---|
| `downloader.New(opts Options) *Downloader`（**单返回值**） | `core/downloader/downloader.go:30` |
| `downloader.Progress` 只有 3 个方法，**无速度字段** | `core/downloader/progress.go:9-14` |
| `downloader.Elem` 是**接口**（`File()/To()/AsTakeout()`），不是结构体 | `core/downloader/iter.go:16` |
| `dcpool.NewPool(c, size int64, ...)`，`size` 是 **int64** | `core/dcpool/dcpool.go:41` |
| `dcpool.Pool` 接口：`Client/Takeout/Default/Close`，**没有** `DC(ctx,dc,size)` | `core/dcpool/dcpool.go:23-28` |
| `tmedia.GetMedia(msg) (*Media, bool)`，字段 `InputFileLoc/Name/Size/DC/Date` | `core/tmedia/media.go:7-13, 27` |
| `storage.NewSession(kv, login bool) telegram.SessionStorage` | `core/storage/session.go:17` |
| `tg.AuthSentCode` 字段是 `Type/PhoneCodeHash/NextType/Timeout`，**没有 `Length`** | gotd `tg/tl_auth_sent_code_gen.go:38-63` |
| tdl 官方对 `AcceptTermsOfService` 的处理是返回 `&auth.SignUpRequired{...}` | `app/login/code.go:69-70` |
| `core@v0.20.4` 是**当前最新已发布版本**（2026-08-23），master 与其关键 API 一致 | `proxy.golang.org/.../@latest` |

> **`core@v0.20.4` 是最新发布版**——`go.mod` 锁在这个版本是对的，
> 不存在"master 有新 API 但模块还没发版"的缺口。

---

## 十一、附：顺手修掉的一个构建噪音

Wails v3 模板把 iOS 脚手架放在 `build/ios/`（`main_ios.go` / `app_options_ios.go` /
`app_options_default.go`），它们声明 `package main` 但**没有 `func main`**——
因为 iOS 构建并不把它们当独立包编译，而是用 `-overlay build/ios/xcode/overlay.json`
把这些文件覆盖注入到根包的 `main.go`（见 `build/ios/Taskfile.yml` 的 build 任务）。

后果：在 Windows 上执行 `go build ./...` 会把 `build/ios` 当成一个缺 main 的 main 包，
报 `function main is undeclared in the main package`。

**处理**：在 `build/ios/` 加一个嵌套模块（`build/ios/go.mod`），把它从根模块的包集合中隔离。

处理后实测：

| 检查 | 结果 |
|---|---|
| `go build ./...` | 退出码 0（修复前失败） |
| `go vet ./...` | 退出码 0 |
| `go test ./...` | 全部 ok |
| `go build build/ios/scripts/deps/install_deps.go` | 退出码 0（iOS 依赖检查脚本仍可用） |
| `wails3 generate bindings -ts -i` | 仍为 `387 Packages, 2 Services, 3 Methods, 1 Model, 2 Events` |

`build/ios/go.mod` 内附有完整注释说明其存在理由，避免后续被误删。

---

## 十二、步骤 1 结论与下一步

**步骤 1 已全部通过**（见第〇节与 `docs/evidence/`）：

- ✅ 桌面窗口正常创建并完整渲染
- ✅ 后端定时事件 `time` 持续推送到前端（实测已接收 27 次）
- ✅ 前端调用后端 + 后端回推事件的完整往返成立（`dev:probe` seq=1）
- ✅ Go 构建 / vet / 测试、TS 类型检查与打包、绑定生成全部通过
- ✅ 白屏问题已定位到 WebView2 profile 状态并给出处置方法（第八节）

### 仍需你本机确认的两项（不影响启动，只影响开发体验）

1. **前端 HMR**：改 `frontend/src/DevProbePanel.tsx` 的一处文案保存，窗口应自动更新。
2. **Go 热重载**：改 `main.go` 的 `Title` 保存，Wails dev watcher 应重新编译并重启应用。

### 下一步

**步骤 2：Desktop Session 导入的真实账号 E2E**（用户已确认优先采用此登录方式）。
按约定要求执行：

- 不输出 Session、验证码、密码等敏感信息；
- 不将认证数据写入 Git（`.gitignore` 已排除 `*.session` / `session/` / `data/` 等）；
- 使用正式的 `tdl/core` 与 `gotd` API；
- 验证 Session 能保存、关闭应用后重新加载；
- 记录连接失败、授权失败等错误。

> 实施前需要你配合提供 Telegram Desktop 的数据目录（此前 Electron 版用的是 `D:\Telegram Desktop\tdata`，
> 请确认路径是否仍然有效），以及一个可用的测试账号。

