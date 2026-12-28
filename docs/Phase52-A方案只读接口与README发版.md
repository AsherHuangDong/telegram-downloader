# Phase52 A 方案落地（进程内只读接口）+ README/SKILL 收敛与发版

来源：`tools套件体验报告-2026-12-28.md` 第四轮分派单（8.3 / 8.5「仍留待你拍板」）。
本轮四件事：A 方案最小可用版、README 重写、SKILL.md 补 Phase51/52、发版资产与全新 clone 构建验证。

## 1. A 方案：进程内 127.0.0.1 只读接口（默认关闭）

### 为什么做、做到哪一步

Phase51 的快照兜底能用了，但它是「读别人的副本」：每次约多花 1 秒复制，且总有「拷到一半源库在写」的窗口要靠双拷比对去排除。真正根治是让下载器自己回答查询——它本来就持有会话库和会话连接。

成本评估（做之前）：
- 需要暴露的能力：**只要能搜**。发送、删除、下载、改设置一概不暴露，接口面就 3 个端点。
- 需要新增的东西：一个 http handler（约 400 行）、一个设置开关、tgsearch 侧一个 `-direct` 分支（约 180 行）。
- 不需要的东西：不需要 IPC 框架、不需要独立进程、不需要新的存储、不改下载主链路。
结论：成本可控、风险可以做小（只绑回环 + token + 只读），所以**做**，但默认关闭。

### 边界设计

| 项 | 取值 | 理由 |
| --- | --- | --- |
| 监听地址 | `127.0.0.1:0`（系统分配随机端口） | 不暴露到局域网；端口写进描述文件给 tgsearch 读 |
| 鉴权 | `X-TD-Token`，24 字节随机 hex，每次启动重新生成，`subtle.ConstantTimeCompare` | 重启即失效，不落设置库；同时校验来源 IP 是回环 |
| 端点 | `GET /v1/ping`、`POST /v1/search`、`POST /v1/batch` | 全是只读；批量单次上限 50 条 |
| 并发 | 信号量 3 | 再多只会互相抢 Telegram RPC |
| 请求体 | 1 MB | 批量 50 条绰绰有余，防滥用 |
| 审计 | `<数据目录>\localapi.log` 每次调用一行（含被拒绝的），超 2 MB 滚成 `.1` | 「日志记录每次调用」 |
| 发现 | `<数据目录>\localapi.json`（0600）+ 停止即删 | tgsearch 读它；残留但 ping 不通会自动回落 |

返回 JSON 的字段与 tgsearch 的本地路径**逐字一致**（`chatId/chatTitle/query/kind/total/scanned/hasMore/hits[].album[]`）。这一点是硬约束：追更脚本按这套键解析，形状一旦漂移就会解析失败——`internal/localapi/server_test.go` 里专门断言了这组键。

### 开关

- `store.Settings.LocalAPI *bool`（指针，缺省 = 关闭，老设置文件不会因缺字段被误开）。
- `SettingsService` 保存后调 `LocalAPIHook.Apply(enabled)`：开就起、关就停，立即生效不用重启；起不来不阻断保存，状态行显示原因。
- `main.go` 里构造后调 `settingsService.Reapply()`——启动顺序是「先造设置服务、后注入钩子」，不补这一次，上次开着的人重启后接口不会自动起来。
- 设置页新增一行开关 + 状态行（`正在运行 127.0.0.1:PORT，本次已响应 N 次查询` / `没能启动：原因` / `未运行`）。

### tgsearch 侧

- `-direct=auto|on|off`（默认 auto）。auto：能连就连，连不上回落 Phase51 快照；on：连不上直接 rc=1（排查用，避免「悄悄走了慢路径」）；off：始终本地。
- 默认状态（用户没开接口）时 auto **不打印**提示——否则追更日志每次搜索都多一行噪声；只有「描述文件在但连不上」才提示。
- 直连拿回的是紧凑 JSON，统一 `MarshalIndent` 重排一次，保证两条路径产物可读性一致。

## 2. 验证（真机，2026-12-28 23:0x）

下载器 PID 36208 常开，接口开着（端口 1186 那一次启动）：

| 场景 | 命令 | 结果 |
| --- | --- | --- |
| 单元测试（stub，不碰网络） | `go test ./internal/localapi/` | ok；覆盖 401（无 token/错 token）、ping 声明 readOnly、payload 字段、批量 2 条、描述文件 0600 与关闭即删 |
| 直连单条 | `tgsearch -chat t.me/mtdjai8 -q "金鳞岂是池中物黄果" -limit 100 -direct=on` | rc=0、2.9s、命中 2 条、`album` 配对完整 |
| 同一查询本地路径 | `... -direct=off` | rc=0、3.4s、命中 2 条（结论一致；差的是复制快照那 1 秒） |
| 直连批量 | `tgsearch -batch _dreq.json -jobs 2 -direct=on` | rc=0、2.6s、「批量 2 条，成功 2 条」，两条 `ok=true`（2 条 / 20 条命中） |
| 没开接口时 auto | `tgsearch ...`（接口关） | 静默回落，stderr 只有快照那一行，rc=0 |
| 没开接口时 on | `tgsearch ... -direct=on` | rc=1，报「下载器未开启本机只读接口」，符合预期 |
| 调用日志 | `<数据目录>\localapi.log` | 每次搜索/批量一行（含 `from=`、耗时、命中数） |
| 真实调用方 | 追更管家（OMIYRA）在接口开启后的首次搜索 | 日志里出现 `POST /v1/search chat="https://t.me/mtdjai8" q="金鳞岂是池中物黄果" → 2 条（3.079s）`，说明这条链路已被外部工具实际用上 |

## 3. README 重写

新增/重写的内容：简介与版本、环境要求表（Go 1.26+ / Node 20+ / Wails v3.1.0 / **ffmpeg 不需要** / 不需要 CGO）、三种跑法（A Release exe 双击即用 + sha256 校验；B `scripts\build.ps1` 一条命令构建并可选 `-Run`；C `scripts\dev.ps1` 开发模式）、首次登录两条路（导入 Telegram Desktop / 手机号+验证码+两步验证）、本机只读接口与 tgsearch 用法、数据目录与备份、常见问题（速度、会话库占用、重启任务、命名、清理口径、代理、删除语义）、版本与许可。

## 4. 新增 `scripts\build.ps1`

定位 Go → 检查 Node → 缺 wails3 按 v3.1.0 自动安装 → `wails3 task build` → 打印体积/SHA-256 并写 `bin\telegram-downloader.exe.sha256`，可选 `-Run`。`-Check` 只自检。

注意：`.ps1` 必须存成 **UTF-8 with BOM**，否则 PowerShell 5.1 按 GBK 读会把中文注释与提示写坏（本轮踩过，`Unexpected token` 一片）。

## 5. SKILL.md

补了三节：会话库互斥与两条查询路径（快照加固细节 + 直连）、只读接口实现与排障、破坏性操作与口径（删除/全选/整会下载/全部已读，含「全部已读让用户自己点」），以及 tgsearch 参数与限制表；环境段补版本号、`.ps1` 编码、发版不要提交 exe。

## 6. 涉及文件

- 新增 `internal/localapi/server.go`、`server_test.go`、`internal/service/localapi.go`、`internal/version/version.go`、`cmd/tgsearch/direct.go`、`scripts/build.ps1`、`docs/Phase52-*.md`
- 修改 `main.go`（装配 + Reapply）、`internal/store/settings.go`（LocalAPI 字段）、`internal/service/settings.go`（钩子 + Reapply）、`cmd/tgsearch/main.go`（direct 分支 + `-direct` 参数）、`frontend/src/api.ts`、`frontend/src/pages/SettingsPage.tsx`、`frontend/bindings/**`、`README.md`
