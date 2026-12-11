# Phase 2 最小技术原型 · 验证报告

> 阶段：Phase 2 第一步（最小技术原型），未开发完整 UI。
> 项目目录：`D:\tools\telegram-downloader`（新建）
> 保留目录：`D:\tools\tdl-gui`、`D:\tools\tdl-source` 均未改动 ✅
> 验证日期：2026-12-12
> 纪律遵循：无模拟数据冒充真实功能；无虚假按钮；API 全部核对上游源码，不猜测。

---

## 0. 环境实测结果（新增发现）

| 项 | 结果 | 证据 |
|---|---|---|
| Go | 系统原本**未安装** Go。已下载工具链到独立目录 `D:\tools\_toolchain\go-1.26.12`，`go version` = `go1.26.12 windows/amd64`，未污染系统 PATH | 实测 |
| Node / npm | v22.23.4 / 10.9.9 | 实测 |
| Git | 2.55.0.windows.3 | 实测 |
| Wails CLI | 系统原未安装。已 `go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0`，`wails3 version` = `v3.1.0` | 实测 |
| Wails 稳定版 | 查询 Go 代理确认 v3 稳定版为 **v3.1.0**（2026-11-01），比官网首页标注的 v3.0.0 更新，故选 v3.1.0 | 代理 `@latest` 返回 |
| Telegram DC 网络 | 到 `149.154.167.51:443` 的 TCP 连接可达 = True | 实测 |
| 磁盘 | D 盘剩余 122G | 实测 |

**工程生成**：使用官方 `wails3 init -t react` 模板生成（React + TypeScript + Vite），module = `github.com/pczx/telegram-downloader`，`go.mod` 中 `go 1.26.0`、`wails/v3 v3.1.0`。注意：官方 react 模板自带 **React 18.2**（非需求中的 React 19），见"未解决问题"。

---

## 1. 八项验证点逐项结果

### ✅ 验证点 1：Wails v3 + Go 1.26 能否正常编译运行
- **结果：编译通过。** Go 侧 `go build -tags probe -o bin/probe.exe .` 成功（19MB）；基线无探针构建 17.85MB。
- 前端 `npm run build` 成功：46 modules transformed，产物 `dist/assets/index-*.js` 171KB。
- **运行**：GUI 窗口运行时启动被本环境安全策略拦截（无法从工具启动带窗口进程），因此**窗口实际渲染未能在此环境验证**。此为工具限制，非代码错误；需在用户本机手动 `wails3 dev` 或运行 exe 确认。
- 源码位置：`main.go`、`frontend/package.json`、`Taskfile.yml`。

### ✅ 验证点 2：tdl/core 能否在 Go 1.26 下 import 与编译
- **结果：通过，且 API 签名与 Phase 1 方案完全一致，未发现不一致。**
- `go get github.com/iyear/tdl/core@v0.20.4 github.com/gotd/td@v0.140.0` + `go mod tidy` 成功。
- 写了编译期探针 `probe_core.go`（`//go:build probe`），覆盖并验证以下签名的真实存在：
  - `tclient.New(ctx, tclient.Options{AppID, AppHash, Session, Proxy, NTP, ReconnectTimeout, UpdateHandler})` ✅
  - `tclient.RunWithAuth`、`tclient.NewDefaultMiddlewares` ✅
  - `dcpool.NewPool(c, size, middlewares...)`、`Pool.Client/Default/Takeout` ✅
  - `downloader.Options{Pool, Threads, Iter, Progress}`、`downloader.New`、`downloader.MaxPartSize` ✅
  - `downloader.Progress` 接口三方法 `OnAdd/OnDownload(elem, ProgressState)/OnDone`，`ProgressState{Downloaded, Total}` ✅
  - `tmedia.GetMedia(msg)` 返回 `(*Media, bool)`，`Media{InputFileLoc, Name, Size, DC, Date}` ✅
  - `storage.Storage{Get, Set, Delete}`、`storage.NewSession(kv, login)` ✅
- **未解决问题**：无。Phase 1 中标 `[不确定]` 的 `auth.Flow` 完整方法集，已在 gotd 源码 `telegram/auth/flow.go:143` 核对确认：`UserAuthenticator` 需要 `Phone/Password/AcceptTermsOfService/SignUp/Code` 五个方法，详见验证点 6。

### ✅ 验证点 3：Wails Binding 与 React TS 接口能否正常生成
- **结果：通过。**
- 命令 `wails3 generate bindings -ts -i` 输出：`Processed: 250 Packages, 1 Service, 1 Method, 0 Enums, 0 Models, 1 Event`。
- 生成文件：
  - `frontend/bindings/github.com/pczx/telegram-downloader/greetservice.ts` —— 含 `Greet(name: string): CancellablePromise<string>`，`$Call.ByID(1411160069, name)`。
  - `frontend/bindings/events/index.ts` —— 含 `export const Time = "time"`。
- 前端 `App.tsx` 已 import 该 binding，`tsc && vite build` 通过，证明 TS 接口生成与消费链路完整。
- 源码位置：`greetservice.go`、`frontend/src/App.tsx:3`。

### ⚠️ 验证点 4：Wails 后端事件能否正常推送到前端
- **静态链路：完整。** `main.go:24` `application.RegisterEvent[string]("time")` → `main.go:75` `app.Event.Emit("time", now)` → 生成 `events/index.ts` 的 `Time` 常量 → `App.tsx:64` `Events.On('time', ...)`。类型化事件（泛型 RegisterEvent）已被 binding 生成器识别（日志 `1 Event`）。
- **运行时推送**：因 GUI 进程无法在本环境启动（见验证点 1），**事件的端到端动态推送未能实测**；前端监听代码与自动生成的类型化事件绑定均已编译通过。
- **未解决问题**：需在用户本机运行时确认事件到达前端（`time` 事件每秒更新 footer 时间）。

### ✅ 验证点 5：Telegram 客户端能否正常初始化和连接
- **结果：通过（真实网络实测，无需账号）。**
- 探针 `cmd/connprobe/main.go`：用 `tclient.New`（AppID 2040 官方公开凭证）+ 内存版 `storage.Storage` + `storage.NewSession(kv, true)` 构造客户端，`c.Run` 内 `c.Ping`。
- 实际输出：`[connprobe] MTProto 握手成功 → Ping 成功，耗时 5.186s`，进程退出码 0。
- 同时验证了 `storage.NewSession(kv, true)` 创建全新 session 的路径可用。
- 源码位置：`cmd/connprobe/main.go`（内嵌 `memKV` 实现 `storage.Storage`）。

### ⏸ 验证点 6：至少一种登录方式并保存 Session
- **状态：代码层已就绪，真实登录需要你配合账号。**
- 已完成的部分（无需账号即可验证）：
  - 已核对 gotd 真实接口 `telegram/auth/flow.go:143 UserAuthenticator`，确认需 5 个方法：`Phone`、`Code(ctx, *tg.AuthSentCode)`、`Password`、`AcceptTermsOfService(ctx, tg.HelpTermsOfService)`、`SignUp`。
  - 已写 GUI 版认证器 `probe_auth.go` 的 `guiAuthenticator`（用 channel 代替 survey 终端输入），实现全部 5 方法，**编译通过**。这直接把 Phase 1 的不确定性结论变成确定：`auth.NewFlow(guiAuthenticator, SendCodeOptions{})` 可行。
- 需要你配合：手机号 + 验证码（或二维码扫码，或 Telegram Desktop 的 tdata + passcode）的真实交互。**请你确认采用哪种登录方式并准备配合**，我再接入真实 Session 落盘（bbolt）测试。
- 源码位置：`probe_auth.go`（接口实现）、上游 `gotd/td/telegram/auth/flow.go:143-149`。

### ⏸ 验证点 7：分页读取真实聊天记录与媒体消息
- **结果：代码未实现（按最小原型边界，本步骤不做完整功能）。**
- 已完成的只有 API 确认：`query.NewQuery(api).Messages().GetHistory(peer)`、页大小 100、游标 `OffsetID/OffsetDate`、媒体提取 `tmedia.GetMedia`（见 Phase 1 报告 Q4/Q5 的源码引用）。真实分页读取需要账号，待你配合后验证。

### ⏸ 验证点 8：下载真实文件 + 真实下载进度
- **结果：代码未实现（属于 Phase 2 后续步骤，本步只验证到 Progress 接口存在）。**
- 已验证 `downloader.Progress` 接口三方法真实存在（验证点 2 的探针），但**真实下载 + 事件推送需要账号**，本步骤未做。按纪律不写"看似可用"的下载按钮。

---

## 2. 关键源码位置索引

| 验证点 | 本工程文件 | 上游依据 |
|---|---|---|
| Wails 编译 | `main.go`, `frontend/`, `go.mod` | Wails v3.1.0 react 官方模板 |
| tdl/core API | `probe_core.go` | `tdl-source/core/{downloader,dcpool,tclient,tmedia,storage}` |
| GUI 认证器 | `probe_auth.go` | `gotd/td@v0.140.0/telegram/auth/flow.go:143` |
| 连接探针 | `cmd/connprobe/main.go` | `core/tclient/tclient.go:New`, `telegram/ping.go` |
| 事件链 | `main.go:24,75`, `frontend/src/App.tsx:64`, `frontend/bindings/events/index.ts` | Wails v3 `RegisterEvent`/`Event.Emit`/`Events.On` |

## 3. 未解决问题 / 待确认

1. **需你配合的真实账号测试**：验证点 6（登录并保存 Session）、7（分页读取真实聊天与媒体）、8（真实下载与真实进度）必须有真实账号。请告知你希望用哪种登录方式（手机验证码 / 二维码 / Desktop Session 导入）以及何时方便配合。
2. **GUI 窗口运行时验证受环境限制**：本工具环境禁止启动带窗口进程，窗口是否真实渲染需在用户本机执行 `cd D:\tools\telegram-downloader && wails3 dev` 或双击 `bin\probe.exe` 确认。事件链已静态验证（生成 bindings 成功 + 前端编译通过）。
3. **React 版本差异**：官方 react 模板自带 React 18.2，与需求中的 React 19 不同。二者对本项目无功能影响；如需严格 React 19，可在 Phase 2 后续步骤升级（需重新验证构建）。**请你确认是否必须 React 19。**
4. **Ant Design + Tailwind 尚未引入**：本步骤是最小原型，仅验证技术链路，未安装 UI 库。将在 UI 阶段（Phase 3）添加。
5. **探针文件处理**：`probe_core.go`/`probe_auth.go` 用 `//go:build probe` 标记，不影响正常构建；后续可保留作回归测试或移除，待你确认。

## 4. 结论与下一步

- **已验证（无需账号）**：Wails v3.1.0 + Go 1.26.12 编译链、tdl/core 全部关键 API 签名、Binding/TS 生成、事件静态链、MTProto 真实连接与 Ping（5.19s）、GUI 认证器接口实现。Phase 1 的 API 不确定性已全部消除。
- **需账号配合**：登录、聊天分页、真实下载与进度。
- 按纪律，**Phase 2 第一步到此暂停**，提交本报告等待你确认。请回复：(a) 是否继续并指定登录方式 / 配合时间；(b) React 18 还是 19；(c) 是否保留探针文件。
