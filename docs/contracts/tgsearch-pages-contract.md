# 契约登记稿：tgsearch 旧模式搜索翻页（TG-CLI-CONTRACT · 变更 A-001）

| 项 | 内容 |
| --- | --- |
| 契约主体 | `tgsearch` CLI（TM-02 Telegram 下载器事业部） |
| 变更编号 | A-001（新增能力，不改旧语义） |
| 提出方 | TM-02 |
| 目标版本 | v0.3.1 |
| 登记状态 | **待总经办 TM-00 登记 → 交 TM-03 追更管家确认兼容** |
| 可执行基线 | `internal/contract/baseline.json`（`schemacheck -check-contract`，rc=0 才算一致） |
| 原始样本 | `D:\tools\manager\platform\contracts\tgsearch-pages-sample.txt`（三段包装，一字未改） |

## 1 变更内容（只加不改）

**新增 flag**（两个，都是可选）：

| flag | 语义 | 默认 |
| --- | --- | --- |
| `-pages` | 翻几页。旧模式默认 **1**（`0` 表示用默认）；上限 10 | `0` |
| `-cursor` | 续翻游标，抄上次输出里的 `nextCursor`。旧模式与 `-mode resources -action search` 共用同一个 flag | `""` |

**搜索正文新增两个字段**（原有 `chatId/chatTitle/query/kind/total/scanned/hasMore/hits/meta` 一个没动）：

| 字段 | 类型 | 语义 |
| --- | --- | --- |
| `pages` | 整数 ≥ 1 | 这次实际成功翻了几页（失败页不计） |
| `nextCursor` | 字符串 | 下一页游标；**空串 = 到底了**（`hasMore=false`） |

## 2 语义细则（下游按这段写断言）

1. **游标两形态，同一个 `-cursor` 参数**：
   - 全局：`rate|peerId|peerKind|offsetId`（如 `1798314621|3472522363|channel|3835748`）；
   - 会话内：`0|chatId|chat|offsetId`（`-chat` 模式）。
   下游**原样回传**即可，不要自己拼。
2. **`hasMore` 与 `nextCursor` 同步**：`hasMore=true` ⇒ `nextCursor` 非空；`hasMore=false` ⇒ `nextCursor==""`。
   服务端说还有但没给游标（peer/offset 全 0、`oldestId=0`）时，上游按「翻不下去了」返回 `hasMore=false`。
3. **跨页去重**：上游按「会话 + 消息 ID」去重，两批之间只可能出现边界重叠（实测重叠 1 条）；下游不必再去重，但容忍重复更稳。
4. **软失败**：第 1 页失败 ⇒ 整单失败（`meta.status` 非成功 + rc=1）；第 2 页起失败 ⇒ 只写 stderr，
   已拿到的命中照常返回，`pages` 只计成功页。下游拿到的可能是「不满一批」的结果，靠 `hasMore` 判断是否还能续。
5. **脏游标不致命**：解析不出、或把全局游标传给 `-chat` 模式，上游 stderr 告警并从最新开始，不失败。
   下游若想严格，可自行校验游标四段格式。
6. **直连边界**：`pages<=1 && cursor==""` 才走只读接口直连；`-pages>1` 或带 `-cursor` 一律走本地会话库
   （下载器开着即只读快照，`meta.status=PARTIAL_SUCCESS`，每条多约 1 秒）。

## 3 兼容性与回退

- 不带 `-pages` / `-cursor` 时行为与 v0.3.0 完全一致：直连、一页。
- 旧字段未删未改名（`schemacheck -check-contract` 钉住，基线 26 flags / 15 结构体 / 11 正文键）。
- 回退方式：`git revert <提交>` 或把 `-pages` 固定为 1、不传 `-cursor`；下游对 `pages`/`nextCursor` 做
  「字段缺失」容错即可同时兼容 0.3.0 与 0.3.1。

## 4 对下游（TM-03）的读取要求

- `-out` 是**证据包装三段**：`# tgsearch-evidence v1` 头 / meta 一段 / payload 一段。
  **不要整段 `json.load`**（会解析失败并被当成空结果），跳过 `#` 行后只解析 payload 那段（OMIYRA 侧 `_tg_read_out()`）。
- 续翻策略建议沿用现网：先一页，认不出再带 `nextCursor` 翻一轮，默认最多 2 轮。

## 5 证据

- 真机（v0.3.1，GUI 未开走 local 直连）：`-global -q 双生 -kind media -limit 100 -pages 2`
  → 39 条 / `pages=2` / `scanned=2400` / `nextCursor=1798314621|3472522363|channel|3835748` / `meta=SUCCESS`；
  带该游标续翻 → 50 条 / `pages=1`，与首批**重叠 1 条**，新游标 `1798127747|3472522363|channel|3797394`。
- 样本文件即上面首批的原始 `-out`（三段原样），供下游做容错断言。

## 6 待确认

- TM-00 登记本变更、分配契约版本号（建议 `TG-CLI-CONTRACT v1` 起步）。
- TM-03 确认「读 payload 段 + 按 `nextCursor` 续翻 + `hasMore=false ⇒ 停`」这三条与其实现一致。
- 契约变更的正式生效点：TM-03 确认后，v0.3.1 Release 才对外承诺（Release 由 TM-05 执行）。
