# 第三方组件声明（Third-Party Notices）

本项目基于 **AGPL-3.0** 开源（见仓库根目录 `LICENSE`）。

本文件记录项目**直接依赖**的第三方组件、来源、版本与许可证。
间接依赖（transitive dependencies）由 Go module 机制锁定在 `go.mod` / `go.sum` 中，
其完整清单可用 `go list -m all` 导出，各组件许可证随其源码分发。

---

## 一、直接依赖（Go）

| 组件 | 版本 | 来源 | 许可证 | 用途 |
|---|---|---|---|---|
| `github.com/iyear/tdl/core` | v0.20.4 | https://github.com/iyear/tdl/tree/core/v0.20.4 | **AGPL-3.0** | Telegram 下载核心、连接池、媒体解析、Session 存储 |
| `github.com/gotd/td` | v0.140.0 | https://github.com/gotd/td | MIT | MTProto 客户端、认证流程（`auth`） |
| `github.com/wailsapp/wails/v3` | v3.1.0 | https://github.com/wailsapp/wails/tree/v3.1.0 | MIT | 桌面框架、Binding、Events、静态资源服务 |
| `github.com/go-faster/errors` | v0.8.0 | https://github.com/go-faster/errors | BSD-3-Clause | 错误包装（错误链） |

> `tdl/core` 与本项目同为 AGPL-3.0。组合分发时，AGPL-3.0 的传染性条款
> 覆盖整个组合作品，这正是本项目选择以 AGPL-3.0 开源的原因。

## 二、直接依赖（前端）

| 组件 | 版本 | 来源 | 许可证 |
|---|---|---|---|
| `react` / `react-dom` | ^18.2.0 | https://github.com/facebook/react | MIT |
| `@wailsio/runtime` | 3.1.0 | https://github.com/wailsapp/wails | MIT |
| `vite` | ^8.2.4 | https://github.com/vitejs/vite | MIT |
| `typescript` | ^5.2.2 | https://github.com/microsoft/TypeScript | Apache-2.0 |
| `@vitejs/plugin-react` | ^6.0.0 | https://github.com/vitejs/vite-plugin-react | MIT |
| `@types/react` / `@types/react-dom` | ^18.2.x | https://github.com/DefinitelyTyped/DefinitelyTyped | MIT |

字体资源：`Inter`（SIL Open Font License 1.1），见 `frontend/Inter Font License.txt`。

## 三、外部二进制工具（非编译期依赖）

以下为**开发期**使用的构建工具，不进入发行产物：

| 工具 | 版本 | 来源 | 许可证 |
|---|---|---|---|
| Go | 1.26.12 | https://go.dev/ | BSD-3-Clause |
| `wails3` CLI | v3.1.0 | https://github.com/wailsapp/wails | MIT |
| `task` (go-task) | v3.44.1 | https://github.com/go-task/task | MIT |

## 四、源码提供义务（AGPL-3.0 §13）

本项目以网络服务/桌面应用形式分发时，AGPL-3.0 第 13 条要求向用户提供
**完整的对应源码**。当前状态：

- 本仓库即为完整源码，含构建脚本（`Taskfile.yml`、`build/`、`scripts/`）与依赖锁文件（`go.mod`、`go.sum`、`frontend/package-lock.json`）。
- 发行渠道与源码提供方式的最终核对，按约定在**项目发布前逐项核实**。

> 本节为阶段性记录，发布前需重新逐条核对并更新。

## 五、生成物说明

`frontend/bindings/` 下的 TypeScript 文件由 `wails3 generate bindings -ts -i` 自动生成，
头部的 `DO NOT EDIT` 标记来自 Wails 官方模板生成器，属 Wails 项目代码（MIT）。
