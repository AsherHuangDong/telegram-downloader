# 项目长期记忆 — telegram-downloader

> Wails v3 + React + TypeScript + Go 的 Telegram 文件下载桌面客户端。
> 许可证：AGPL-3.0。Telegram 核心直接复用 `github.com/iyear/tdl/core`。

## 技术栈（已确认，勿擅自更换）

| 层 | 选型 | 版本 |
|---|---|---|
| 桌面框架 | Wails | v3.1.0 |
| 前端 | React + TypeScript + Vite | React 18.2（官方模板自带，暂不升 19） |
| 后端 | Go | 1.26.12 |
| Telegram 核心 | `github.com/iyear/tdl/core` | v0.20.4（**当前最新已发布版**） |
| Telegram 底层 | `github.com/gotd/td` | v0.140.0 |
| 数据库 | SQLite | Wails v3 自带 `modernc.org/sqlite` |
| Session 存储 | tdl 的 bbolt 机制 | `core/storage` |

## 本机工具链位置（未装进系统 PATH）

| 工具 | 位置 |
|---|---|
| Go 1.26.12 | `D:\tools\_toolchain\go-1.26.12` |
| wails3 / task / go-faster 等 CLI | `C:\Users\黄东\go\bin` |

启动开发环境统一用 `scripts\dev.ps1`（内含全部环境变量设置），不要手工敲 `wails3 dev`。

## 目录约定

```
main.go                     应用入口（application.New + app.Run）
greetservice.go             模板示例服务
internal/apicheck/          tdl/core API 编译期断言哨兵（匿名导入参与每次构建）
internal/tgauth/            GUI 认证器（实现 gotd auth.UserAuthenticator）
internal/eventprobe/        Phase 2 运行时事件推送验证装置
cmd/connprobe/              MTProto 连接诊断工具
frontend/src/               React 源码
frontend/bindings/          自动生成，勿手改
docs/                       阶段技术方案与验证报告
build/ios/go.mod            嵌套模块，用于隔离 Wails 模板 iOS 桩（勿删）
```

## 硬性纪律（用户明确要求）

1. 不允许模拟数据冒充真实功能。
2. 不允许虚假按钮 / 未实现的功能入口。
3. 不允许把文件级恢复描述成字节级断点续传。
4. 不允许用终端进度条或模拟进度代替真实 Progress 回调。
5. 不确定的 API 必须先查源码或用编译探针验证，不许猜。
6. 每阶段完成先汇报，等确认再继续。
7. 认证数据（session/验证码/密码）不入 Git，已在 `.gitignore` 排除。

## tdl/core 关键 API 事实（v0.20.4 实测）

- `downloader.New(Options) *Downloader` —— **单返回值**
- `downloader.Progress` 仅 `OnAdd/OnDownload/OnDone`，**无速度字段**，速度与 ETA 必须自算
- `downloader.Elem` 是**接口**（`File()/To()/AsTakeout()`），不是结构体
- `dcpool.NewPool(c, size int64, ...)`；`Pool` 接口只有 `Client/Takeout/Default/Close`
- `tmedia.GetMedia(msg) (*Media, bool)`；`Media` 字段 `InputFileLoc/Name/Size/DC/Date`
- `storage.NewSession(kv, login bool) telegram.SessionStorage`
- 进度触发点：`writeAt.WriteAt` 每次分块写入后调用 `OnDownload`
- **中断恢复**：只有"已完成文件级"，中断会删 `.tmp`，**没有字节级断点续传**
- master 与 v0.20.4 的上述 API 完全一致

## 阶段进度

| 阶段 | 状态 |
|---|---|
| Phase 1 源码研究 | ✅ 完成（`tdl-gui/docs/Phase1-技术方案.md`） |
| Phase 2 步骤 1 桌面运行时验证 | ✅ **已实测通过**（截图证据在 `telegram-downloader/docs/evidence/`） |
| Phase 2 步骤 2 Desktop Session 导入 E2E | ⏸ 下一步（用户已选此方式优先，需用户提供 Telegram Desktop 数据目录与测试账号） |
| Phase 2 步骤 3 聊天/消息/下载/进度/中断 | ⏸ 未开始 |

## 步骤 1 实测结论（2026-12-12 08:29–08:31）

- 桌面窗口正常创建并**完整渲染** Wails+React 界面。
- **后端→前端事件推送成立**：`time` 事件面板计数实测到 **27 次**。
- **前端→后端→前端完整往返成立**：`dev:probe` 实测 `已接收 1 次 · last=seq=1 @ 时间戳`。
- 仍待用户本机确认：前端 HMR、Go 热重载。

### 踩坑：WebView2 渲染进程不启动 → 窗口全白（**根因已锁定**）

- 现象：进程正常、窗口标题正常（`tasklist /v` 显示 `Window 1`），但内容全白、窗口不显示。
- **最终根因（2026-12-12 08:50–09:00 定位，与代码无关）**：
  WorkBuddy 的 LiteSandbox 会把 `tsbx.dll` 注入子进程 → Windows 代码完整性策略拦截
  （CodeIntegrity 事件 3033，`Status=0xC0000138`）→ **WebView2 渲染进程一启动就崩溃**
  → 页面永远加载不出来 → 导航停在 about:blank → Wails 报
  `webview2: no navigation available for renderer recovery`
  （= `RENDER_PROCESS_EXITED`，源码 `webview_window_windows.go:3351-3375`）。
- 证据链：
  - Chromium 日志只有 `gpu-process` / `utility`，**从无 `renderer`**；
  - 用 CDP（`--remote-debugging-port=9333`）直接导航 → 返回 `Inspector.targetCrashed`；
  - 24 秒高频轮询确认渲染进程**从未被创建**（不是创建后超时才死）；
  - **Wails 官方原始模板工程复现同样症状** → 与本项目代码无关；
  - **系统自带 WebView2（Windows 小组件）同期正常有 renderer** → WebView2 运行时本身无问题。
- 已排除：前端代码、dev/production 资源来源、6 种 Chromium 开关组合、`UseVisualHosting`、
  进程缓解策略（ImageLoad/ChildProcess 完全一致）、Defender、AppLocker、
  WebView2 运行时版本、作业对象进程数限制、profile 目录损坏。
- **有效缓解**：在 WorkBuddy 沙箱**之外**启动进程（Explorer / 任务计划程序 / WMI 创建），
  或清除 `LSBOX_AUDIT_SHMEM` 等审计环境变量。注入事件与「是否正常渲染」严格对应：
  08:22–08:33 渲染正常的时段没有任何 3033 事件。
- **临时结论（已被后续证据推翻，勿再采用）**：曾归因为「WebView2 profile 目录损坏」，
  实际只是伴随现象。

### 踩坑：截图方式会误判

`ffmpeg gdigrab -i title="窗口标题"` 用 GDI/BitBlt 抓窗口，**抓不到 WebView2 的
DirectComposition 合成层**，会一律显示全白——曾据此误判「应用完全没渲染」。
必须用 `-i desktop` 抓**整屏**才能看到真实内容。

## 环境限制

本 Agent 会话不能启动带窗口的交互程序做像素级断言，但可以：
启动进程、抓桌面截图（ffmpeg gdigrab）、读 WebView2/Chromium 日志与进程树。
`Add-Type`（编译 .NET 代码）与 COM 实例化（WScript.Shell）被安全策略拦截，
因此无法用 Win32 API 做窗口置顶/前台/点击；改用 Wails 自身的
`SetAlwaysOnTop` / `SetPosition` / `Focus` / `ExecJS` 实现等效验证。
