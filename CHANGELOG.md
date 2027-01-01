# CHANGELOG

本文件记对外可见的变化。版本号只在 `internal/version/version.go` 维护一处，与 git tag 对齐。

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
