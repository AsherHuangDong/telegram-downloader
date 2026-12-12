# Phase 2 · 核心业务版本 UI 运行时复核记录

> 日期：2026-12-12 10:38–10:52
> 工程：`D:\tools\telegram-downloader`
> 构建：`bin\telegram-downloader.exe`（48,531,456 字节，2026-12-12 10:02:56）
> 范围：隔离数据目录下的启动、窗口与页面渲染、本地存储初始化、静态检查复跑
> 未覆盖：真实账号 E2E（Desktop Session 导入、分页、下载、历史）

## 1. 前置状态核对

- 工作区仍是 dirty 状态（36 项变更，含 `internal/service`、`internal/download`、`frontend/src/pages` 等未跟踪目录），未重置、未清理。
- 源码修改时间最新一项为文档（10:06:34），业务代码均早于 exe 构建时间（10:02:56），即当前 exe 与工作区源码对应。

## 2. 静态检查（本轮复跑）

| 命令 | 结果 |
|---|---|
| `scripts\dev.ps1 -Check` | Go 1.26.12 / wails3 / task / node v22.23.2 全部 OK |
| `go test -count=1 ./...` | apicheck / download / store / telegram / tgauth 全部 ok，退出码 0（已禁用缓存） |
| `go vet ./...` | 无输出，退出码 0 |
| `npm run build`（`frontend/`） | `tsc` + `vite build` 通过，57 modules，退出码 0 |
| `git diff --check` | 退出码 0，仅有 LF/CRLF 转换提示 |

## 3. 隔离目录启动

```powershell
$preview = Join-Path $env:TEMP 'TelegramDownloader-preview'
$env:TD_GUI_DATA_DIR     = Join-Path $preview 'data'
$env:TD_GUI_DOWNLOAD_DIR = Join-Path $preview 'downloads'
& 'D:\tools\telegram-downloader\bin\telegram-downloader.exe'
```

- 进程存活且 `Responding=True`，窗口标题 `Telegram 下载管理器`（窗口类 `WailsWebviewWindow`）。
- WebView2 子进程完整：`browser` / `gpu-process` / `utility` ×2 / `renderer`，即渲染进程真实创建。
  （与 Phase 2 步骤 1 记录的「renderer 从未创建」不同：本次在宿主沙箱之外的普通会话中启动。）
- 页面真实渲染：登录页显示图标、标题、`未探测到 Telegram Desktop 数据目录，请手动填写路径` 错误条、tdata 路径输入框、本地口令框、`读取账号列表`、`返回`。
- 证据图：`docs/evidence/Phase2-UI复核-登录页.png`。

## 4. 本地存储初始化

隔离目录中生成：

| 文件 | 大小 | 说明 |
|---|---|---|
| `data\session\kv.db` | 65,536 | bbolt，tdl session / peer |
| `data\history.db` + `-shm` + `-wal` | 4,096 / 32,768 / 32,992 | SQLite，下载历史（WAL 模式） |

默认 `%APPDATA%\TelegramDownloader` 未被启动、未被读取、未被改动。

## 5. 本轮未完成的验证与阻塞

点击级 UI 走查（切换页面、真实触发 `读取账号列表` 观察后端错误）本轮未完成，原因均为环境侧：

1. **PIP 虚拟桌面不可用**：`CU_PREPARATION_FAILED`，空密码提交后无法建立虚拟桌面，RDP 断开 `reason=2055 (0x00000807)`、`SSL_ERR_LOGON_FAILURE`。需给 Windows 账户设置非空密码并重启客户端。
2. **主桌面接管超时**：切换后 `TASK_TIMEOUT`，未取得可操作窗口。
3. **WebView2 无障碍树为空**：对窗口做 UIA 遍历返回 `TOTAL=0`，无法按控件名 Invoke。
4. **CDP 方案未成立**：设置 `WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS=--remote-debugging-port=9333` 后 9333 未监听，WebView2 进程命令行无该参数——Wails v3 会以自己的 `AdditionalBrowserArgs` 覆盖环境变量（`application_options.go:303-309`、`webview_window_windows.go:2594-2604`）。

结论：**这是宿主环境的桌面自动化能力限制，不是业务代码缺陷**。窗口与页面确实渲染成功。

## 6. 下一步（需用户输入）

真实 E2E 仍卡在两个必须由用户确认的输入上：

1. Telegram Desktop 的 `tdata` 目录路径；
2. 用于测试的账号（哪个账号可用于导入验证）。

拿到后按序执行：Desktop Session 导入 → 重启后 session 恢复 → 真实聊天与媒体分页 → 用户指定小文件的下载 / 取消 / 历史记录。验证码、两步验证密码、session 内容一律只在应用界面输入，不写入日志、Git 或本记录。