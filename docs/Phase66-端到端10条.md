# Phase66 — 端到端 10/10（第十轮，2026-12-31）

本轮换赛道：不再按 UI 单点整改，而是把「群组链接 → 解析 → 分片 → 落盘 → 校验」整条链路
跑够 10 条，8 条沙箱（本地 HTTP + 假消息 JSON）+ 2 条真实会话，中途断网 1 次仍要 10/10。

## 1. 怎么让沙箱跑的是「真链路」

下载引擎的调用链是 `exec → fetchOne → fetchFile(ctx, src chunkReader, …)`，分片来源只在这一处
被 new 出来。所以只加一个注入口：

- `download.Options.ChunkSource func(*Elem) ChunkSource`（`internal/download/manager.go`），
  为 nil 时仍走 `newChunkSource(pool, e.Media.DC, e.Media.InputFileLoc)`，
  `Manager.sourceFor()` 负责选来源。
- `run()` 里原来「pool == nil 就整批失败（Telegram 未就绪）」的判断改成
  `pool == nil && m.chunkSource == nil`，否则沙箱没登录会被这条守卫挡住。
- `chunkReader` 保留成 `ChunkSource` 的别名：Handler 侧不用改一行，`fetchFile` 的并发分片、
  连续前缀跟踪、断点、`.tmp → 改名`、大小校验全是原样代码。

沙箱侧只做两件事：**假解析器**（`NewFakeResolver`，按 chatID/messageID 返回 `tmedia.Media`）
和**本地 HTTP Range 源**（`httpSource`）。断网也在这里造：某个用例的首个分片请求先卡 800ms，
再吐一半就 `Hijack()+Close()`，随后 4 秒内该用例所有请求一律 503。

## 2. 10 条用例与结果

命令（无 GUI，全程命令行 + 临时目录）：

```powershell
go run ./cmd/e2e -mode gen                                   # 用 ffmpeg 现造 8 份素材 + 假消息 JSON
go run ./cmd/e2e -mode sandbox                               # 8 条沙箱
go run ./cmd/e2e -mode real -links "https://t.me/mtdjai8/46981,https://t.me/mtdjai8/46945"
go run ./cmd/e2e -mode report                                # 汇总 report.json / report.md
```

证据目录 `C:\Users\Public\e2e-tel-r10\`：`report.json`、`report.md`、`sandbox-manifest.json`、
`assets\`（素材）、`dl\`（落盘成品）、`data-real\`（真实用例用的数据目录副本）。

| 编号 | 来源 | 文件名 | 字节 | 校验 | 耗时 |
|---|---|---|---|---|---|
| S1 | 沙箱 | 金鳞岂是池中物-第01集.mp4 | 262,644 | ffprobe 3.00s + SHA 一致 | 0.10s |
| S2 | 沙箱 | my test clip 02 第02集.mp4 | 355,633 | ffprobe 4.00s + SHA 一致 | 0.10s |
| S3 | 沙箱 | 超长中文名（120+ 字符）…第03集.mp4 | 436,808 | ffprobe 5.00s + SHA 一致 | 0.10s |
| S4 | 沙箱 | 【合集】第3集（高清）#标签&测试.mp4 | 520,265 | ffprobe 6.00s + SHA 一致 | 0.10s |
| S5 | 沙箱 | 相册-封面 01.jpg | 44,894 | 图片可解码 / image2 0.04s | 0.10s |
| S6 | 沙箱 | bulk 4MB 第06集.mp4 | 4,082,307 | ffprobe 30.00s（多分片） | 0.10s |
| S7 | 沙箱 | 音频 第07集.mp3 | 81,127 | ffprobe 5.00s | 0.10s |
| S8 | 沙箱 | 断网续传 第08集.mp4 | 2,970,951 | ffprobe 22.00s，断点 1,048,576 B 续传后 SHA 一致 | 5.50s |
| R1 | 真网络 | TG@TGHUB.mp4（mtdjai8/46981） | 16,520,151 | ffprobe 47.03s | 14.82s |
| R2 | 真网络 | 检测师3(…).mp4（mtdjai8/46945） | 30,010,817 | ffprobe 90.06s | 7.58s |

合计 **10/10**（沙箱 8、真网络 2）；`dl\` 里 `.tmp`/`.part` 残留 **0**；
`kv.db` 用 `store.OpenKVWithTimeout + Verify()` 前后各数一次：副本 **183 → 183**、原始数据目录 **183 → 183**。

真实两条是同一频道里两个不同消息、各 1 个文件（≤50MB），不是「秒传」命中：
`FileProgress.Note` 为空（走的是网络分片，耗时 7–15 秒也对得上）。

## 3. 断网续传的证据口径

第一次跑出来「续传了但断点是 0」，挖出三个坑，全部记进 SKILL：

1. **沙箱没给 `PartialStore`** → `keepOrDropPartial` 里 `m.partials == nil` 直接把 `.tmp` 删掉、
   不留断点记录，`ResumeUnfinished` 只能从头下。→ 沙箱必须注入断点存储（`e2e.MemPartials`），
   否则测的不是续传。
2. **临时文件长度 ≠ 连续字节数**：后面的分片先落盘会把文件长度顶到全量，用它当断点会把断点说大。
   → 断点位置只能取断点记录（`PartialRecord.Bytes`）/ `task.ResumeBytes`。
3. **最后一片不足 `ChunkSize`**：客户端按 `limit` 读满就会 `unexpected EOF`（当时 8 条全失败）。
   → 期望长度以 `resp.ContentLength` 为准。

修正后 S8 的链条是：断网失败（`network`，断点记录 1,048,576 B）→ 等静默期 4.5s →
`ResumeUnfinished` → `task.ResumeBytes = 1,048,576` → 完成、SHA 与源一致、`.tmp` 消失。

## 4. 顺带修掉的一处真实缺陷

`Progress.OnDone` 的失败分支只写了 `state.Error = err.Error()`，没写 `state.Code`。
结果是断网/HTTP 这类非 Telegram 错误到前端只有一个中文句子，没有分类码——
和 Phase63 定下的「文案 + 码 + 详情」三件套不一致。现在补 `state.Code = apperr.CodeOf(err)`。

## 5. 复跑与断言

`report.md` 末尾列了 5 条断言口径：字节数与源一致、SHA-256 与源一致、ffprobe 时长 > 0
或图片可解码、任务状态 `completed`、`.tmp/.part` 归零、`kv.db` 前后可解析且键数不变。
`-mode sandbox` / `-mode real` 任一不达标都会 `exit 1`（沙箱那次 `8/8` 才返回 0）。
