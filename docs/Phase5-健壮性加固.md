# Phase 5 — 健壮性加固

整理日期：2026-12-12
基线：`bc7ea1b`（整会话批量下载）

## 1. 范围

按用户选择的三项：磁盘空间预检、失败重试与友好错误、同名冲突校验与验证。

## 2. 友好错误（`internal/apperr/classify.go`）

`Classify(err)` 把底层错误翻译成面向用户的一句话，`MessageOf` 对已知错误不再输出「发生未知错误：…」前缀。规则：

| 触发 | 错误码 | 提示 |
| --- | --- | --- |
| `context.Canceled` | canceled | 操作已取消 |
| `context.DeadlineExceeded` | network | 操作超时，请稍后重试 |
| no space left / disk full | io | 磁盘空间不足，请清理后重试 |
| permission denied / access is denied | io | 没有写入权限，请更换下载目录 |
| AUTH_KEY_UNREGISTERED / SESSION_REVOKED 等 | not_logged_in | 登录状态已失效，请重新登录 |
| LIMIT_INVALID / OFFSET_INVALID | invalid_argument | 分片请求被服务端拒绝，请重试 |
| FILE_REFERENCE_EXPIRED / INVALID | network | 文件下载引用已过期，已尝试重新获取 |
| FLOOD_WAIT_n | network | Telegram 限流，请等待 n 秒后重试 |
| connection reset / timeout / EOF 等 | network | 网络连接异常，请检查网络后重试 |

配套动作：

- `finalize` 里状态为 `canceled` 的文件不再保留错误文本——取消是用户主动行为，界面显示「已取消」即可。此前批量取消会在历史和界面里出现「发生未知错误：context canceled」。
- `prepareOne` 创建临时文件失败改为「无法创建临时文件：<友好原因>」。
- `run` 在 `prepare` 后一个元素都没成功时，不再只报「没有可下载的文件」，而是带上逐文件失败原因，例如「1 个文件全部失败：无法创建临时文件：没有写入权限，请更换下载目录」。

## 3. 磁盘空间预检（`internal/download/disk_windows.go` + `manager.go`）

- `diskFree(dir)` 用 `GetDiskFreeSpaceExW` 取目标卷可用字节（非 Windows 用 `statfs`；取不到就跳过预检，不误拦）。
- `prepare` 之后、真正下载之前调用 `checkDiskSpace`：按剩余字节（续传任务只算没下完的部分）求和，留 64 MB 余量，不足则整任务失败并提示「磁盘剩余空间不足：本次需要 X，<目录> 只剩 Y」。
- 判定逻辑拆成 `spaceError(required, free, dir)`，单测覆盖（真实磁盘可用空间不可控）。

## 4. 失败重试

- `Manager.RetryFailed(taskID)` 把任务里状态为 `failed` 的条目重新入队（复用原目录），返回新任务 ID；任务还在跑时拒绝（`busy`），没有失败项时提示「这个任务没有失败的条目」。
- 按 `progressKey(chatID, messageID)` 找回原始 `ItemSpec`，与并发 `prepare` 后的顺序无关。
- IPC：`DownloadService.RetryFailed(taskID)`；任务页在「失败数 > 0 且任务已结束」时显示「重试失败项」按钮。

## 5. 同名冲突

`UniquePath` + `O_EXCL` 双重防覆盖的既有逻辑本次做了真实客户端验证：同一文件下载两次，第二次落盘为 `6118589502440805099 (1).jpg`，原文件未被覆盖，两者大小一致（164613 B）。

## 6. 真实账号 E2E

| 场景 | 操作 | 结果 |
| --- | --- | --- |
| 同名冲突 | 掘徒群同一张 jpg 连续下载两次 | 第二次保存为 `…5099 (1).jpg`，目录内两文件并存 |
| 批量取消 | 最近 100（238.7 MB）下到 11/100 点取消 | 任务「已取消」、逐文件状态「已取消」、无 `context canceled` 文本；历史 `canceled` 行错误为空 |
| 无写权限 | 下载到 `C:\Windows\System32` | 任务「失败」，提示「1 个文件全部失败：无法创建临时文件：没有写入权限，请更换下载目录」 |
| 失败重试 | 上一步任务点「重试失败项」 | 新建任务并重新执行该条目（同样因权限失败），流程与按钮均正常 |

证据：`docs/evidence/F-同名自动加序号.png`、`F-取消友好状态.png`、`F-无权限友好错误与重试.png`。

## 7. 已知限制

1. 「重试失败项」沿用原任务的下载目录，所以因目录权限/磁盘满失败的任务，重试仍会在同一目录失败；要换目录需重新发起下载。
2. 磁盘预检用的是发起时刻的可用空间，不预留其他程序同时写入的空间（只留 64 MB 余量）。
3. 批量取消后 `.tmp` 若不足一个 1 MB 分片会被丢弃（`keepOrDropPartial` 的既有规则），此时不会出现在「可续传」。本次实测取消发生在准备阶段附近，目录内 0 个 `.tmp`、断点表 0 行，符合该规则。