# Telegram 下载器

基于 Wails v3、React/TypeScript、Go 和 `github.com/iyear/tdl/core` 的 Windows 桌面应用。界面浏览 Telegram 会话与媒体消息，用户选择文件后由 tdl 核心执行下载；进度来自真实的下载器回调。

## 当前功能

- 从 Telegram Desktop 导入现有会话，或使用手机号、验证码和两步验证登录。
- 浏览会话、搜索已加载会话，并分页查看消息和媒体。
- 使用 Telegram 中的原始文件名下载；也可为单个文件指定名称。
- 查看任务汇总和逐文件进度、速度、剩余时间；完成后打开下载目录。
- 在 SQLite 历史记录中查看结果并打开文件目录。

## 开发

Windows 上推荐使用项目脚本。它会配置本项目使用的 Go 工具链和开发环境：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File D:\tools\telegram-downloader\scripts\dev.ps1 -Check
powershell -NoProfile -ExecutionPolicy Bypass -File D:\tools\telegram-downloader\scripts\dev.ps1
```

前端入口是 `frontend/src/main.tsx`，Go/Wails 入口是 `main.go`。前端开发服务器使用 `http://localhost:9245`。

常用验证命令：

```powershell
$env:GOROOT = 'D:\tools\_toolchain\go-1.26.12'
$env:PATH = "$env:GOROOT\bin;$env:USERPROFILE\go\bin;$env:PATH"
$env:GOPROXY = 'https://goproxy.cn,direct'
$env:GOTOOLCHAIN = 'local'
go test ./...
go vet ./...
Push-Location frontend
npm run build
Pop-Location
```

修改 Go 服务或模型后，重新生成 Wails TypeScript 绑定：

```powershell
& "$env:USERPROFILE\go\bin\wails3.exe" generate bindings -clean=true -ts -i
```

## 本地数据和配置

默认数据目录位于系统用户配置目录下的 `TelegramDownloader`。bbolt 保存 tdl session 和 peer 缓存，SQLite 保存下载历史。默认下载目录配置为用户 `Downloads\Telegram`；下载页面也允许为每次任务选择目录。

可用环境变量：

| 变量 | 用途 |
| --- | --- |
| `TD_GUI_DATA_DIR` | 覆盖应用数据目录 |
| `TD_GUI_DOWNLOAD_DIR` | 覆盖默认下载目录 |
| `TD_GUI_PROXY` | Telegram 代理，例如 `socks5://127.0.0.1:1080` |
| `TD_GUI_THREADS` | 单文件分片并发数，范围 1–32 |
| `TD_GUI_POOL_SIZE` | DC 连接池大小，范围 1–64 |
| `TD_GUI_LIMIT` | 同时下载文件数，范围 1–32 |
| `TD_GUI_APP_ID` / `TD_GUI_APP_HASH` | 可选的 Telegram API 凭据覆盖 |

登录凭据、验证码和密码不会写入 Git。不要将本地 bbolt session、`.env` 或其他认证数据提交到版本库。

## 下载行为

下载过程中写入 `.tmp` 文件，完整且大小校验通过后才改为最终文件名。取消或失败会删除未完成的临时文件。当前没有暂停功能，也没有字节级断点续传；重新开始时，未完成文件会重新下载。

## 许可

本项目采用 AGPL-3.0，第三方依赖和许可信息见 [THIRD-PARTY-NOTICES.md](THIRD-PARTY-NOTICES.md)。
