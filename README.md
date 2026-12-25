# Telegram 下载器

基于 Wails v3、React/TypeScript、Go 和 [`github.com/iyear/tdl/core`](https://github.com/iyear/tdl) 的 Windows 桌面应用：在一个窗口里浏览 Telegram 会话与媒体消息、挑选文件下载，进度和速度都来自真实下载回调。目标是给 tdl 补一个微信式的单窗口界面。

## 功能

- **登录**：从 Telegram Desktop 导入现有会话，或用手机号 + 验证码 + 两步验证登录。
- **浏览**：会话列表、会话内搜索、全局搜索（命中可直接定位到那条消息）、上下翻页加载更多；相册按组展示。
- **下载**
  - 单条「下载」弹系统另存为，可当场改目录和文件名；批量下载直接落页面目录，不弹窗。
  - 支持消息链接（`t.me/...`）、官方导出的 JSON、应用自己导出的 JSON 三种入口。
  - 断点续传：每个文件开工即落库，进程被杀/崩溃后重启会还原成「已暂停」卡，点「全部继续」接着下。
  - 暂停 / 继续 / 全部暂停 / 全部继续 / 失败原地重试；任务卡一行显示实时速度、剩余时间。
  - 命名：有原名用原名，否则用文案首行，再否则 `video_<消息ID>`；支持自定义模板、查找替换、批量改名（含「剧名1-2 → 剧名 第1-2集」的区间整理）。
- **其它**：消息导出（JSON）、转发/上传到收藏夹、删除消息、会话订阅、本地 HTTP 服务给外部播放器取片、内置播放器。

## 目录结构

```
main.go              Wails 入口，装配服务
internal/service     暴露给前端的服务（下载、会话、消息、导出、发送、设置、播放）
internal/download    下载管理器：任务、并发、断点、命名、历史落库
internal/telegram    tdl client 封装：登录、拉会话/消息、取媒体
internal/store       SQLite（历史 + 断点）与 bbolt（session + 设置）
frontend/            React + TypeScript 界面
docs/                每个 Phase 的改动说明与真机验证记录
```

## 开发

需要 Go 1.26、Node.js 20+、Wails3 CLI。

```powershell
# 后端
go build ./...
go test ./internal/download/ ./internal/store/ ./internal/telegram/

# 前端类型检查
cd frontend; npx tsc --noEmit; cd ..

# 生成 Wails 绑定（改了 Go 服务签名后）
wails3 generate bindings -clean -ts -i

# 打包 exe（输出 bin/telegram-downloader.exe）
wails3 task build
```

前端开发服务器默认 `http://localhost:9245`。

## 本地数据

默认数据目录在用户配置目录下的 `TelegramDownloader`：bbolt 保存 tdl session 与设置，SQLite 保存下载历史与断点。登录凭据、验证码、密码不会写入版本库。

可用环境变量：

| 变量 | 用途 |
| --- | --- |
| `TD_GUI_DATA_DIR` | 覆盖应用数据目录 |
| `TD_GUI_DOWNLOAD_DIR` | 覆盖默认下载目录 |
| `TD_GUI_PROXY` | Telegram 代理，例如 `socks5://127.0.0.1:7890` |
| `TD_GUI_THREADS` | 单文件分片并发数，1–32 |
| `TD_GUI_POOL_SIZE` | DC 连接池大小，1–64 |
| `TD_GUI_LIMIT` | 同时下载文件数，1–32 |
| `TD_GUI_APP_ID` / `TD_GUI_APP_HASH` | 可选的 Telegram API 凭据覆盖 |

## 说明

- 下载先写 `.tmp`，长度校验通过才改成最终文件名。
- 断点记录以「任务 ID + 消息」为键，重启按任务还原，不会把同一个频道里分别下的文件合并成一张卡。
- 受线路影响，Telegram 的实际带宽通常远低于本机带宽；客户端默认不限速，分片大小与 tdl 一致。

## 许可

AGPL-3.0，第三方组件与许可见 [THIRD-PARTY-NOTICES.md](THIRD-PARTY-NOTICES.md)。
