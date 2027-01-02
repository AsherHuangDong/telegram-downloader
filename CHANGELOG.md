# CHANGELOG

本文件记对外可见的变化。版本号只在 `internal/version/version.go` 维护一处，与 git tag 对齐。

## v0.4.2 — 2027-01-02

按用户实机验收意见，把「线索」和「搜索」改成他要的样子。**只动 GUI 交互，库结构（schema v4）、
tgsearch 的 flag 与对外 JSON 字段一字未动。**

- **链接不再单独列清单**：上一版线索卡在正文下面逐行列出 `https://t.me/…` 各带一个「复制」——
  被明确判为「不应该显示链接」。现在链接按原文位置**内嵌在正文里**（高亮 + 下划线 + 可点），
  与 Telegram 消息气泡里看到的样子一致；正文里一个 URL 都没有的线索，才把库里存的链接补在末尾。
  逐行「复制」全去掉，只保留卡片头一个「复制」（复制全文）。
- **点链接留在本客户端**：上一版唤起官方 Telegram 客户端（`tg://`），用户要求「进入的是当前
  客户端的频道」。现在点击先经 `ChatService.OpenLink` 解析成「会话 + 消息 ID」，再交给 App 的
  `onOpenChat` **切到会话页并定位到那条消息**（与消息正文里点链接同一套动作）；资源页不是会话页，
  所以由 App 先把左栏切回「会话」再定位，否则会话会开在背后、用户看着资源页毫无反应。
  解析失败才退回系统协议唤起，并把失败原因显示出来。
- **搜索时直接把内容拿回来**：以前必须先去「线索」tab 手动点「取回 N 条链接」，剧集才会多起来。
  现在在线搜索成功后，本服务自己按关键词去 `listing_hints` 里捞相关清单线索（与线索 tab 同一套
  「原样 + 折叠标点」匹配），把里面的 t.me 链接交给注入的展开实现逐条取回
  （`ExpandMessageLinks` → `IngestSearchPage`，与手动取回、采集完全同一条路径），因此搜出来的
  剧集与清单展开的是同源、会合并成一部。**只做 GUI 这条链路**：tgsearch 的 `-action search`
  不经过 service，CLI flag 与对外 JSON 一字不动，下游追更管家行为不受影响。
  预算：单次最多 25 条链接 / 90 秒（按真机实测「一条链接 ≈2.4 秒」定的，正好不会被掐断）；
  超出的条数（`expandSkipped`）、取不回来的原因（`expandFailed`）、展开这一步本身失败的原因
  （`expandError`）都如实报到界面提示条，不假装全展开、也不推翻已经成功的搜索结果。
- 界面提示条新增：`顺手展开清单 N 条链接（新增 M 条）`、`还有 K 条清单链接这轮没展开
  （可在线索卡的「取回链接」补齐）`、展开失败原因；剧集空态也改成告诉用户点「在线搜索」
  会直接把清单里的链接取回来。
- 测试：新增 `internal/service` 2 条（`TestResourcesSearchAutoExpandsHintLinks` 断言搜索后
  自动把命中线索的链接去重后交给展开实现、新增数合并进报告、无关关键词不调用；
  `TestResourcesSearchAutoExpandLinksCapped` 断言超上限只展开前 25 条、跳过条数如实报出）。
- 真机复验（本机真实库与会话的**副本**，真打服务端）：
  - 关键词 `橙琼明神女录` 在副本库里命中 5 条清单线索 / 共 100 条链接（宽松匹配生效）；
  - 取其中 6 条链接真实展开：取到 6 条消息、涉及 1 个频道、资源 6 条、**新增 6 条**、失败 0，
    耗时 14.2 秒（≈2.4 秒/条）——这就是搜索自动展开走的同一条链路。
- 未验证项：线索卡内嵌链接在真实登录态下的点击跳转（需 GUI 登录态；开二开会抢 `kv.db` 独占锁，
  按纪律不在真机二开点上验证，交给用户手点）、高 DPI 三档下新布局未截图。

## v0.4.1 — 2027-01-02

修 v0.4.0 没修透的「继续翻页」：**上一版只把提示条讲清楚了，真正的翻页 bug 还在**。库结构、CLI flag、
对外 JSON 字段均未动。

- 真机复现（副本库 + 副本会话，真打服务端）：关键词 `橙琼明神女录` 首页 15 条、`hasMore` 真，
  用上一版产出的游标翻第二页拿到 **0 条**；换成宽关键词 `短剧`，首页 100 条、游标翻页仍是**同一页**。
- 根因：续翻游标里的 `rate` 用的是「末条命中的消息日期」，服务端只认它自己给的 `next_rate`。
  同一关键词对比四种组合（探针 `bin\cursorprobe`，不入库）：
  `rate=next_rate + 末条 peer + 末条 id` → 真正下一页（`短剧`：首页 last=75232 → 下一页 last=74591）；
  `rate=末条日期 + 同样 peer/id` → 完整页原样返回首页、分片页返回空。
- 修法：新增纯函数 `cursorFor`（`internal/telegram/search_fetcher.go`）——`rate` 取服务端 `next_rate`，
  拿不到 `next_rate`（`MessagesMessages` 完整结果）就不给游标、`hasMore=false`，界面按钮退回「在线搜索」；
  末条 peer/id 缺失时也不谎报「还有下一页」。顺带修 `runChannelSearch` 里「一页命中全是私聊/普通群
  就直接判定没有下一页」的错判（上一版会把后面的页整段丢掉）。
- 测试：新增 `internal/telegram/search_cursor_test.go` 4 条（有 next_rate 用 next_rate / 完整结果无游标 /
  分片无 next_rate 无游标 / 缺末条定位不谎报），全量 `go test ./...` 顶层 **324 PASS / 0 FAIL / 2 SKIP**。
- 真机复验（同一副本库、真打服务端）：`短剧` 第 1 页 100 条 / 新增 94，游标 `…|75258`；第 2 页 100 条 /
  新增 98，游标推进到 `…|74601`（156 条新资源真的落库）；`橙琼明神女录` 15 条 / `hasMore=false` / 无游标。

## v0.4.0 — 2027-01-02

线索可用版：**只加不改**——库结构（schema v4）、tgsearch 的 flag 与对外 JSON 字段、已有页面行为都没改，
新增的是「线索里的链接能不能变成真资源」和「点链接去哪儿」。

- **线索里的链接能取回成资源**（回答「线索里几十条、剧集只有一个」）：线索是频道里的清单消息
  （`listing_hints`），原先只是把文案和链接存下来给人看，从没去取链接背后的消息，所以「剧集」里
  永远只有已采集到的真实文件。现在每条线索卡上有「取回 N 条链接」：逐条解析 `t.me/<频道>/<id>`、
  `t.me/c/<内部id>/<id>`，取回那条消息，**只收频道消息**（非频道、已删除、无权限的逐条进失败明细并给出原因），
  按频道分组成一页落库（来源 + 资源 + 剧集），回执报「取回 X 条链接：拿到 Y 条消息 · 涉及 Z 个频道 ·
  新增资源 N 条（本批共 M 条）」以及失败明细。取不回来的链接不造资源、不计入成功。
- **线索卡正文与链接合成一块**：链接行始终可见（跟着正文同一块、同一行距），只把正文超过 6 行的部分折叠，
  不再出现「文案一块、链接另起一块」的割裂感。
- **点链接在 Telegram 里跳到那条消息**：公开频道走 `tg://resolve?domain=…&post=…`，私有频道走
  `tg://privatepost?channel=…&post=…`，不再默认弹浏览器；只有唤起失败（例如没装客户端）才退回浏览器，
  并按错误提示「没能唤起 Telegram 客户端（可能未安装），已改用浏览器打开」，不静默当成功。
- **「继续翻页」的提示条说实话**（回答「点了继续分页，数据没有任何更新」）：搜索回执新增「本批新增条数」，
  提示条区分「新增 N 条资源」「这 N 条消息库里都有（没有新资源）」「没有可入库的资源」，
  并按 `hasMore` 说明还有没有更早的一页。翻页命中的消息本来就在库里时，界面不再只显示一个看不懂的 0。
- 测试：`internal/service` 新增 `TestResourcesExpandHintReadsLinksAndReports`（真实迁移库造线索，
  断言链接从库里读出、失败链接原样回传、未接入/不存在/无线索链接分别报 `INDEX_FAILED`/`not_found`/
  `invalid_argument`）、`dialogs_telegram_test.go`（深链翻译 9 组用例 + 非法输入拒绝 + 空链接拦截）。
  全量 `go test ./... -count=1` → 顶层 320 PASS / 0 FAIL / 2 SKIP，15 包全绿。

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
