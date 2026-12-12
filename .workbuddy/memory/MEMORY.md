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
| Phase 2 步骤 1 桌面运行时验证 | ✅ 本机工具链全绿；**待用户本机确认窗口渲染与事件动态推送** |
| Phase 2 步骤 2 Desktop Session 导入 E2E | ⏸ 未开始（用户已选此方式优先） |
| Phase 2 步骤 3 聊天/消息/下载/进度/中断 | ⏸ 未开始 |

## 环境限制

本 Agent 会话不是交互式桌面会话：可启动进程，但 `MainWindowHandle=0`，
**窗口渲染与 GUI 交互必须在用户本机验证**。
另外 `Add-Type` 与部分进程启动方式被安全策略拦截。
