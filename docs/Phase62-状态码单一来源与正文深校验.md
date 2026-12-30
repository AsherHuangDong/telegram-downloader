# Phase62：状态码单一来源 + 快照正文深校验

日期：2026-12-31

## 1. 问题一：schemacheck 靠正则从 markdown 抽枚举

改之前 `cmd/schemacheck/main.go` 用 `reCodeRow`（`|\s*`CODE`\s*|`）从
`docs/evidence-schema.md` 第 2 节的表格里抽状态码、从 4.1 的 JSON 里抽 `required`。
这有两个后果：

- 文档表格一改（加列、换措辞、调顺序、改写成列表），正则就抽不到，抽不到就变成
  `statusCodes=nil`，`contains()` 全部返回 false —— 自查程序**静默失效**，
  仍然打印「通过」；
- 状态码字符串在 `internal/evidence/snapshot.go`、`cmd/tgsearch/main.go`、文档表格三处各写一遍，
  三处可以各不相同。

### 改法

- `internal/evidence/status.go`（新增）成为唯一定义处：七个 `Status*` 常量、
  `statusOrder`、`StatusCodes()`、`IsStatusCode()`、`ReadModes()`、`IsReadMode()`、
  `MetaRequiredFields()`，以及状态码表格的语义内容 `StatusDocs()`；
- `cmd/tgsearch/main.go` 的 `statusSuccess…statusUnknown` 全部改成 `evidence.Status*` 的别名，
  不再有第二份字符串字面量；
- `cmd/schemacheck` 的声明全部改成调用 `evidence.StatusCodes()/ReadModes()/MetaRequiredFields()`，
  **不再从 markdown 抽枚举**；
- 反向校验：`schemacheck -check-docs` 把文档表格逐格与 `StatusDocs()` 比对、把 4.1 的
  `required` 与 `ReadModes()` 与代码比对，不一致退出码 1 并指出第几行哪一列；
- 生成：`schemacheck -print-tables` 直接输出该写进文档的表格（改定义后重新生成即可）。

## 2. 问题二：只验了「JSON 合法」，没验结构

改之前 `ReadSnapshot` 只做文件存在 → 头区可解析 → 正文非空 → 字节数 → SHA-256，
正文只 `json.Unmarshal` 一次就算「合法」。于是：

- `hits[0].id` 写成字符串 `"101"` 也合法；
- 3 条命中却写 `total: 1` 也合法；
- 头区 `status=PARTIAL_SUCCESS`、正文 `meta.status=SUCCESS` 也能读成一份「成功」结果。

### 改法

`internal/evidence/body.go`（新增）`ValidateBody(body, header)`，`ReadSnapshot` 与
`schemacheck` 共用：

- 逐字段类型/必填：`chatId/chatTitle/query/kind/total/scanned/hasMore/hits/meta`；
  整数字段不许写成字符串或小数；`kind`、`readMode`、`status` 走枚举；
- 每条命中：`id/text/date/groupedId/album` 必填 + 类型，`album` 里每条媒体的整数字段与字符串字段分别校验；
- 头区与正文交叉：正文 `meta.status` 必须等于头区 `status`；成功态 `errorCode` 必须为 null、
  非成功态必须与 `status` 同值；
- 计数口径：相册展开补出来的成员先扣掉（`albumExtra`），再判
  `total>0 ⇒ eff≤total`、`len(hits)>0 ⇒ scanned>0`、`hasMore ⇒ total==0 或 eff<total`；
- 批量结果按数组逐条校验（带 `page` 的按页；直连批量页字段摊在条目上，`ok=false` 允许没有 page）。

任何一条不过 → `VALIDATION_FAILED`，`ReadSnapshot` 不会返回 `SUCCESS`。

## 3. 验收数字（本机实测，2026-12-31）

改动文件：`internal/evidence/status.go`(新)、`internal/evidence/body.go`(新)、
`internal/evidence/snapshot.go`、`internal/evidence/snapshot_test.go`、
`cmd/schemacheck/main.go`、`cmd/tgsearch/main.go`、`docs/evidence-schema.md`、`docs/SKILL.md`。

- 正例：真实快照（`tgsearch -global -q 金鳞 -limit 3`，readMode=local，total=172/scanned=100/hasMore=true/hits=3）
  → `schemacheck: 通过` rc=0；构造正例 `good.json` → rc=0；
- 3 个浅层负例：`SUCCESSFUL`（枚举外）、头区 sha256 不符、头区缺 `tool`
  → rc=1，分别报 `meta.status` / `meta.sha256` / `meta.tool`；
- 深校验负例：`hits[0].id` 写成字符串 → `VALIDATION_FAILED`（`body.hits[0].id: 必须是整数`）；
  `total:1` 对 3 条命中 → `VALIDATION_FAILED`（`body.hits: 条数 3（扣除相册展开 0）超过 total 1`）；
  两条负例 `SUCCESS=0`；
- 100 次连读：崩溃 0、误判 0；
- 14 条故障注入：误判 SUCCESS 0 次；
- `read_stability`：`TestOpenKVFallsBackToSnapshotWhenLocked` / `TestClassifyLockErrors` / `TestJudgeStale` 全 PASS；
- `go build ./...`（本轮改为按包构建 `./cmd/schemacheck ./cmd/tgsearch ./internal/evidence`，
  避免连带重编 wails GUI）、`go vet`、`gofmt` 对本轮改动文件均干净。

## 4. 保留的权衡

- 仍然不引入第三方 JSON Schema 库：结构校验是手写的、可读的字段级检查，报错带字段路径。
- 相册展开会让 `len(hits)` 大于服务端命中数，这是 Phase55 的正当行为，因此计数口径用
  `eff = len(hits) - albumExtra` 而不是简单比 `len(hits)`，避免把正常相册整组判成矛盾。
- 文档表格仍是 markdown（人要读），但它现在由代码生成、由脚本逐格校验，不再被程序当成数据源。
