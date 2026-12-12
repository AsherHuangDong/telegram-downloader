# Phase 3：字节级断点续传

整理日期：2026-12-12
工程：`D:\tools\telegram-downloader`（baseline `af3180d`）
测试账号：5805061762（DC 5），tdata `D:\Telegram Desktop\tdata`
隔离数据目录：`D:\tools\moltbot\tmp\TDfresh\data`
下载目录：`D:\tools\moltbot\tmp\TDfresh\downloads`

## 1. 为什么不能用 tdl 的下载器做续传

读了 `tdl core@v0.20.4 core/downloader` 与 `gotd/td@v0.140.0 telegram/downloader`：

- tdl 的 `Download()` 内部是 `downloader.NewDownloader().WithPartSize(1MB)` + `Parallel(ctx, writeAt)`，**没有偏移入口**，`writeAt.Downloaded` 从 0 累加。
- gotd 的 `reader.next(ctx, offset, limit)` 支持任意偏移，但 `parallel` 固定从 0 开始，`master.Chunk` / `cdn.Chunk` 都未导出。
- `dcpool.Pool.Client(ctx, dc)` 可以拿到任意 DC（含 CDN DC）的客户端。

结论：要做字节级续传只能自建分片取数层。

## 2. 实现

新增 `internal/download/fetcher.go`：

- `ChunkSize = 1MB`；`chunkSource` 主 DC 用 `upload.getFile`（`SetCDNSupported(true)`、`SetPrecise(true)`），收到 `UploadFileCDNRedirect` 后切 `upload.getCDNFile`，AES-CTR 解密 IV 末 4 字节写 `offset/16` 大端。
- 单分片 8 次重试：`FLOOD_WAIT` 直接等待重试；`FILE_REFERENCE_EXPIRED/EMPTY/INVALID` 归类为 `ErrFileReferenceExpired` 交给上层重新解析；429/500/502/503/420、超时走 250ms 起、上限 8s 的指数退避。
- `prefixTracker`：按分片记录完成位，只把**连续前缀**当作可续传字节数。并发写会留空洞，用文件大小当断点会拼出错文件。
- `fetchFile(...)`：errgroup 多 worker 领分片、跳过已完成分片、`WriteAt` 后推进前缀、进度 120ms 节流；失败时返回当前连续前缀供记断点。

存储 `internal/store/partial.go`：`download_partial` 表（迁移 v1+v2），按 `tmp_path` upsert，字段含 `bytes / size / save_name / chat_id / message_id / file_id` 等。

调度 `internal/download/manager.go`：

- 断点写入 2s 节流；`activeTmp` 记录正在下载的临时文件，`ListPartials` 时过滤，避免「正在下载」的文件出现在「可续传」里被重复点续传。
- `prepareResume` 校验源文件大小一致、`Truncate` 到整片对齐的起点，再 `O_RDWR` 打开。
- `fetchOne` 最多三次尝试，每次先 `Truncate(start)`；遇到 `ErrFileReferenceExpired` 重新 `ResolveMedia` 校验 size 后继续。
- 中断/失败：连续前缀 >0 且 < 文件大小 → 保留 `.tmp` 并落库；完成 → 改名 + 删断点记录。

IPC / UI：`ListPartials`、`ResumePartial(id)`、`DiscardPartial(id)`；任务页顶部「可续传」卡片（名称 / 已下字节 / 百分比 / 会话名 / 继续下载 / 删除断点），挂载时加载并 3 秒轮询。

## 3. E2E（真实账号，非模拟）

| 场景 | 结果 |
| --- | --- |
| 下载 147.1 MB mp4 到 96% 时中断 | `.tmp` 保留 144 DB，断点记录落库，重启后卡片显示「141.0 MB / 147.1 MB 96%」 |
| 点「继续下载」 | 进度从 141 MB 起跳（非 0），续传完成后 147.1 MB / 147.1 MB 100%，改名成功 |
| 校验落盘文件 | `ffprobe`：duration 275.17s、size 154277656，可正常解析 |
| 下载 92.9 MB mp4 到 39% 点取消 | 任务「已取消」，`.tmp` 保留，出现可续传卡片（36.0 MB / 92.9 MB 39%），提示「已取消下载，已下载的部分已保留」 |
| 取消后续传 | 从 36 MB 续传到 92.9 MB 100%，改名成功；`ffprobe` duration 237.29s、size 97376908 |
| 断点记录清理 | 续传完成后「可续传」卡片消失，`download_partial` 记录删除 |

证据截图：`docs/evidence/R-断点跨重启.png`、`R-取消保留断点.png`、`R-续传完成.png`。

## 4. 实测暴露并修复的两个缺陷

1. **收尾阶段空指针崩溃（进程直接消失）**：`finalize` 里先 `e.Close()` 把句柄置空，再调 `Elem.Path()` / `PartialID` 相关逻辑取文件名 → `os.(*File).Name` 空指针 panic，整个应用退出（stderr 只有 panic 栈，没有兜底）。修复：`Elem` 增加 `TmpPath` 字段，`Path()` 在句柄为空时返回它。这个 bug 之前表现为「下载到 96% 应用无声退出」，根因就是它。
2. **尾部请求 `400 LIMIT_INVALID`**：最后一篇按 `size-offset` 请求，长度不是 4096 的整数倍被拒。修复：末片同样请求整片 1 MB，多取的字节截掉。

## 5. 行为变化（需要告知用户）

上一阶段「取消即删除 `.tmp`」的语义已改为「**取消保留断点，可在任务页继续**」。取消后磁盘上会留下 `.tmp` 文件，可在「可续传」卡片里点「删除断点」手动清理。

## 6. 验证命令

```
go build ./...
go vet ./...
go test ./internal/...      # download / store 含续传与 upsert 用例
cd frontend && npm run build
wails3 generate bindings -clean -ts -i
wails3 task build
```