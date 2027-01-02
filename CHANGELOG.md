# CHANGELOG

本文件记对外可见的变化。版本号只在 `internal/version/version.go` 维护一处，与 git tag 对齐。

## v0.3.5 — 2027-01-02

搜索匹配修复版：**只动「资源发现」三个列表的关键词匹配**，CLI flag、对外 JSON 字段、库结构（schema v4）一字未动。

- 修「库里有、搜不到」：真机报障的关键词是 `橙琼明神女录`，库里那条剧名是
  `全网首发 — 橙•琼明神女录 第1集上半部分 #改编 …`（中间夹间隔号 `•`），原先只做原样子串
  `LIKE '%关键词%'` 匹配，`橙琼明神女录` 命中 0 条，界面就显示「没有匹配的剧」——数据一直在库里，
  错的是匹配口径。现在剧集/图片/线索都按两条腿匹配：原样子串（照旧吃索引）+ 折叠掉标点与空白后
  的子串（`•·-—–_|#,.，。:：;；!！?？、/()（）[]【】{}<>《》“”‘’` 与空格、制表符都去掉，并统一小写）。
- 边界：折叠后为空的关键词（例如只打了一串标点）退回原文匹配，不会把整库捞出来；
  与原关键词毫不相关的词仍然 0 条命中。同一份真实索引库副本上实测：`橙琼明神女录` 旧口径 0 条 → 新口径 1 条
  （series id=2075，正是列表里那条），`量子力学` 新旧都是 0 条。
- 测试：`internal/service` 新增 `TestResourcesKeywordIgnoresPunctuation`，用真实迁移库 + `UpsertResource`
  真实写入路径造「橙•琼明神女录」剧名/图片/线索，断言不带标点能搜到、带标点也搜到、无关词为 0、
  全标点关键词不放大。

## v0.3.4 — 2027-01-02

断点修复版：**只动下载收尾与进度基线**，CLI flag、对外 JSON 字段、库结构（schema v4）一字未动。

- 修「暂停 → 继续」丢进度、从零重下：暂停时取消上下文，分片层看到的是 `context.Canceled`，
  `OnDone` 把文件状态记成 `canceled`，收尾的 `keepOrDropPartial` 便按「用户主动取消」删掉了
  半截 `.tmp` 和断点记录。任务卡上层被 `isPausing` 纠正成「已暂停」，看上去正常，其实断点已经没了，
  点继续只能整文件重下。现在收尾时把「本轮是暂停、文件层报 canceled」归一成 `paused`，
  保留 `.tmp` 与断点记录（字节按连续进度向下对齐到分片边界）。
- 修「点继续瞬间进度掉到 0%」：切换「下载中」时行字节基线一律清 0，整组进度只累加未重置的行。
  现在重置时带上该行暂停时的字节（`prepareRunRowsLocked` 的 seed），扫完断点后再用 SQLite 里的
  真实断点字节校准一次（`applyResumeBaselineLocked`）；扫不到断点的条目才归零，不拿旧数字假装还在。
- 取消的语义不变：点「取消」仍然删 `.tmp` + 删断点，「继续未完成」从 0 开始（有测试钉住）。
- 新增回归 `internal/download/manager_resume_test.go`：真跑 `Start → 下到 6 片 → Pause → ResumeTask
  → 完成`，断言续传首个分片偏移等于断点字节、继续后最小进度不低于暂停时看到的字节、最终文件
  与源数据逐字节一致；另一条 `TestCancelThenResumeStartsFromZero` 断言取消后重下从 0 开始。
  退回旧代码时第一条测试失败（已实测：断点记录被删、首个分片偏移 0）。
- 下游影响：无。tgsearch 的 flag / JSON 字段 / 状态码 / 库结构均未改，契约基线未动。

## v0.3.3 — 2027-01-02

取值修正版：**只动一个字段的取值**，flag、其余 JSON 字段、库结构（schema v4）一字未动。

- 快照兜底（`meta.status=PARTIAL_SUCCESS`）时 `meta.errorCode` 由 `null` 改为同值字符串 `"PARTIAL_SUCCESS"`。
  这是既有口径（`docs/SKILL.md`、`internal/evidence/body.go` 早就写着「非成功态 errorCode 与 status 同值」）
  在代码里漏写，导致自己的门禁 `schemacheck -snapshot` 判 rc=1。修后门禁转绿。
- 新增测试 `cmd/tgsearch/snapshot_schemacheck_test.go`：占住会话库 → 走生产路径落 `-out` 证据包装 →
  真跑 `schemacheck -snapshot`，要求 rc=0；退回旧写法时该测试 rc=1（已实测）。
- 下游影响：只把 `null` 变成字符串，其余状态与非快照路径无变化；对「按 `errorCode==null` 判成功态」的读者
  可能敏感，已按红线登记（`docs/contracts/2027-01-02-meta-errorCode.md`）并知会追更管家确认。

## v0.3.2 — 2027-01-02

体验补齐版：**CLI flag、对外 JSON 字段、库结构（schema v4）一字未动**，不带新参数时行为与 v0.3.1 一致；只补界面信息与失败计数口径。

- 资源列表行补齐三件事（P1）：`totalSize`（不含图片的字节合计）、`missingCount`/`missingSummary`（缺集）、
  `sourceCount`/`sourceChannels`（来源频道，最多预览 3 个，按资源条数排序）。前端多了一个「缺 N 集」角标
  与「来自 A、B +N」文案，窄窗口（≤1100 CSS px）把「最近」让位，保证单行不裁切。
- 剧集详情头显示缺集结论，并给出缺集条（最多列 24 个集号，其余 `+N`）。
- 图片格显示字节大小（原来只在 tooltip 里）。
- 退避计数按「客户端可达时长」（P2）：断网 / DNS 失败 / dial 被拒这类**客户端不可达**的失败记为
  `last_error_kind=offline`，**不推进** `retry_count` / `next_retry_at`，只写一行 `maintenance_log(op=probe_offline)`；
  服务端错误（含限流、连上之后被掐断）维持原 1h/6h/24h/72h 阶梯。

## v0.3.1 — 2027-01-01

CLI 契约收口版：对外**只加不改**，旧 flag 与旧 JSON 字段一字未动。

- 旧模式搜索支持游标翻页：`-pages`（默认 0＝旧模式 1 页，上限 10）、`-cursor`（两模式共用四段游标）。
  `-pages>1` 或带 `-cursor` 时走本地会话库（下载器开着→只读快照），直连只跑一页。
- 搜索正文新增 `pages`（实际翻了几页）与 `nextCursor`（下一页游标，**到底给空串**）；跨页按「会话 + 消息 ID」去重；
  第 1 页失败整单失败、第 2 页起失败只写 stderr 并保留已拿到的结果。
- 会话内游标为 `0|chatId|chat|offsetId`，脏游标或拿全局游标当会话内游标用会被拒（stderr 告警、从最新开始，不失败）。
- 正文深校验（`internal/evidence`）对 `pages`/`nextCursor` 做**可选**校验：直连正文没有这两个字段，
  出现则验类型（`pages` 整数 ≥1、`nextCursor` 字符串）与 `hasMore` 自洽。
- 新增发版门禁 `schemacheck -check-contract`（`-print-contract` / `-write-contract`）：
  从 `cmd/tgsearch` 源码抽 flag 名、带 json tag 的结构体字段、搜索正文键集，与
  `internal/contract/baseline.json` 比对，少键/改键即 rc=1。
- `scripts/release-check.ps1` 串起门禁（版本三处一致 + vet + test + check-docs + check-contract），
  `scripts/build.ps1 -Gate` 会在构建前跑它。

## v0.3.0 — 2026-12-31

- 双来源资源发现：`search_index.db`（schema v4）、`-mode resources` 子命令族（crawl / search / stats / probe / confirm / upgrade …）。
- 客户端新增顶层「资源发现」页：状态条 / 剧集·图片·线索三 tab / 剧集详情 / 行内播放与下载 / 批量入队未下载的集 / 显式「升级索引」。
- 统一搜索：频道（`searchGlobal` broadcasts_only）与全域（频道 + 群组）两条腿合成一份资源，支持官方游标翻页。
- 证据包装（`# tgsearch-evidence v1` 三段）与正文深校验（`VALIDATION_FAILED`）落地。

## v0.2.4 — 2026-12-29

- 只读查询接口 + tgsearch 直连；会话库快照兜底（`PARTIAL_SUCCESS`）；启动自检与失败诊断。
