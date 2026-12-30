# Evidence 快照与运行元信息规范（tgsearch）

> 适用范围：本仓库命令行工具 `tgsearch`（`cmd/tgsearch`）落盘的结果快照及其伴随元信息。
> 本规范只约束本工具自己的产物字段与状态码；**不引入跨工具共享运行时**：调用方（追更管家等）
> 按本文档列出的字符串字段自行解析，不依赖本仓库的 Go 包或 Python 模块。
>
> 代码实现：`internal/evidence/snapshot.go`；回归测试：`internal/evidence/snapshot_test.go`。

## 1. 产物形态

一次搜索用 `-out <path>` 落盘时，目录下只出现**一个**快照文件 `<path>`，头区元信息与正文合并在同一文件内：

```
# tgsearch-evidence v1          // 首行 Magic 标识
{"tool":"tgsearch",...}         // 头区 Meta JSON（单行，含完整性指纹）
                                 // 空行分隔
<结果正文 JSON>                  // 业务数据（搜索命中与正文 meta）
```

不落盘到 stdout 时（`-out` 留空）不产生文件，只把正文打到标准输出。

### 原子落盘保证（单次提交，无半新半旧中间态）

正文与头区合并成单文件后，按下面顺序写：

1. 在**同一目录**写临时文件 `<path>.tmp`；
2. 写完 `fsync` 落盘；
3. 一次原子替换为正式文件（同目录 rename，不跨盘，避免跨盘 rename 失败残留半截文件）；
4. 任一步失败都清理临时文件，不产生半截正式文件。

头区和正文在同一次 rename 里提交：要么两者都是新的，要么两者都还是旧的，
不存在「正文已落新文件、头区仍旧」的可被读成 `SUCCESS` 的中间态。
SHA-256 与字节数在落盘前由正文计算，写进头区。

### 回读校验顺序（先校验后解析）

`evidence.ReadSnapshot` 按以下顺序校验，**任何一环不过都判非成功态，绝不回落到 SUCCESS**：

1. 文件存在 → 缺失判 `RESOURCE_MISSING`；
2. 头区可解析（Magic、头区 JSON、空行分隔齐全）→ 缺失/损坏判 `VALIDATION_FAILED`；
3. 正文可读 → 权限/占用判 `RESOURCE_LOCKED`，其余未归类判 `UNKNOWN_ERROR`；
4. 正文非空 → 空文件判 `VALIDATION_FAILED`；
5. 字节数与头区 `size` 一致 → 不符判 `VALIDATION_FAILED`；
6. 重算 SHA-256 与头区 `sha256` 一致 → 不符判 `VALIDATION_FAILED`。

完整性校验通过后，状态码沿用头区 `status` 记录的取值；已记录的 `PARTIAL_SUCCESS`、
`DATA_STALE` 等非成功态不会被升级成 `SUCCESS`。

## 2. (a) 统一状态码映射（七态）

> 本节表格与 4.1 的 `required`、`readMode` 枚举都由代码里的唯一定义生成：
> 定义在 `internal/evidence/status.go`，`docs/evidence-schema.md` 只是它的呈现。
> 改了定义跑 `go run ./cmd/schemacheck -print-tables` 重新生成表格，
> 用 `go run ./cmd/schemacheck -check-docs` 校验文档与代码逐格一致（不一致退出码 1）。
> `cmd/schemacheck` 不再用正则从本文档抽枚举——文档表格怎么改都不会让自查静默失效。

| 状态码 | 含义 | 典型触发条件 | 调用方可否重试 |
| --- | --- | --- | --- |
| `SUCCESS` | 快照完整、可读、内容可信 | 直连正常返回，或本地直连会话库正常读取 | — |
| `PARTIAL_SUCCESS` | 结果来自只读快照兜底，可用但非直连 | 会话库被下载器独占，已复制只读副本读取 | 可重试；若直连恢复下轮即回到 `SUCCESS` |
| `DATA_STALE` | 快照完整，但数据年龄超过 `-stale-after` 阈值 | `sourceDbMtime` 距今秒数超过给定阈值 | 一般不重试；按业务决定是否继续采信 |
| `RESOURCE_LOCKED` | 资源被其它进程独占，连读都读不到 | 文件被对方以独占共享模式打开；或读取命中权限异常 | 可退避后重试 |
| `RESOURCE_MISSING` | 快照正文文件不存在 | 结果文件被删除、路径错误 | 不重试；检查输出路径 |
| `VALIDATION_FAILED` | 完整性校验未过 | 正文截断、字节被改写、指纹不符、头区缺失/损坏、字节数不符、空文件、正文结构不合规（hits 字段类型错、total/scanned/hasMore 与条数矛盾）、会话库本身损坏 | 不重试；产物不可信，需重新生成 |
| `UNKNOWN_ERROR` | 未归类的读取/序列化错误 | 未列入上述分类的异常 | 可重试；仍失败转人工排查 |

补充口径：

- 非成功态时，结果 JSON 的 `meta.errorCode` 与 `meta.status` 同值；CLI stderr 带机读前缀
  `[tgsearch] 失败: error_code=<CODE> …`。
- 状态码是跨工具约定的字符串，不含内部实现（bbolt / 文件 / 接口）细节；调用方只看这七个值决定重试与否。
- `VALIDATION_FAILED` 与 `DATA_STALE` 的区别：前者是**完整性不可信**（别采信），后者是**完整但陈旧**（可采信但要标注）。

## 3. (b) Run metadata 字段

结果正文 JSON 的 `meta` 块（批量模式每条结果的 `page.meta` 各带一份）字段如下：

| 字段 | 类型 | 出现条件 | 含义 |
| --- | --- | --- | --- |
| `readMode` | string | 总是 | 读取路径：`direct`（进程内只读接口）/ `local`（本地直连会话库）/ `snapshot`（只读快照兜底） |
| `databaseLocked` | bool | 总是 | 会话库是否被其它进程占用 |
| `snapshotCreatedAt` | string (RFC3339 UTC) | 仅 `snapshot` 模式 | 快照副本生成时刻；**不代表数据新鲜度** |
| `sourceDbMtime` | string (RFC3339 UTC) | `local` / `snapshot` 模式 | 源会话库最后一次被写入的时间，才是数据本身的新旧 |
| `dataAgeSeconds` | int64 | `local` / `snapshot` 模式 | 源库最后写入距今秒数 |
| `readAt` | string (RFC3339 UTC) | 总是 | 本次读取发生时刻 |
| `status` | string | 总是 | 七态状态码，见第 2 节 |
| `errorCode` | string \| null | 非成功态 | 与 `status` 同值；成功态为 `null` |
| `warnings` | string[] | 有提醒时 | 非致命提醒列表（如「结果来自只读快照」） |

三个时间字段分开记，不要混成一个：

- `snapshotCreatedAt`：副本什么时候抓的；
- `sourceDbMtime`：源数据最后什么时候被写的；
- `readAt`：这次读取什么时候发生的。

把「快照新」当成「数据新」会误判新鲜度，过期判断只依据 `dataAgeSeconds` 与 `-stale-after`。

快照文件头区在上述字段之外还携带完整性指纹字段（见第 4 节）。

## 4. (c) Evidence JSON Schema（本工具字段）

### 4.1 快照文件头区 Meta

头区是快照文件第二行的单行 JSON（首行为 Magic，第三行为空行）。JSON Schema（draft-07）：

```json
{
  "$schema": "http://json-schema.org/draft-07/schema#",
  "title": "tgsearch snapshot header meta",
  "type": "object",
  "additionalProperties": false,
  "required": ["tool", "writtenAt", "status", "sha256", "size"],
  "properties": {
    "tool": {
      "type": "string",
      "const": "tgsearch",
      "description": "产出该快照的工具名"
    },
    "version": {
      "type": "string",
      "description": "产出工具版本号（与 internal/version.Version 对齐）"
    },
    "writtenAt": {
      "type": "string",
      "format": "date-time",
      "description": "快照落盘时刻，RFC3339 UTC"
    },
    "status": {
      "type": "string",
      "enum": [
        "SUCCESS",
        "PARTIAL_SUCCESS",
        "DATA_STALE",
        "RESOURCE_LOCKED",
        "RESOURCE_MISSING",
        "VALIDATION_FAILED",
        "UNKNOWN_ERROR"
      ]
    },
    "readMode": {
      "type": "string",
      "enum": ["direct", "local", "snapshot"]
    },
    "sourceDbMtime": {
      "type": "string",
      "format": "date-time"
    },
    "dataAgeSeconds": {
      "type": ["integer", "null"],
      "minimum": 0
    },
    "warnings": {
      "type": "array",
      "items": { "type": "string" }
    },
    "sha256": {
      "type": "string",
      "pattern": "^[0-9a-f]{64}$",
      "description": "正文的十六进制 SHA-256，回读必须与重算值一致"
    },
    "size": {
      "type": "integer",
      "minimum": 0,
      "description": "正文字节数，回读必须与实际长度一致"
    }
  }
}
```

### 4.2 结果正文（单条搜索）

```json
{
  "$schema": "http://json-schema.org/draft-07/schema#",
  "title": "tgsearch single result",
  "type": "object",
  "additionalProperties": false,
  "required": ["chatId", "chatTitle", "query", "kind", "total", "scanned", "hasMore", "hits", "meta"],
  "properties": {
    "chatId": { "type": "integer" },
    "chatTitle": { "type": "string" },
    "query": { "type": "string" },
    "kind": { "type": "string", "enum": ["all", "media", "photo", "document"] },
    "total": { "type": "integer" },
    "scanned": { "type": "integer" },
    "hasMore": { "type": "boolean" },
    "hits": {
      "type": "array",
      "items": { "$ref": "#/definitions/hit" }
    },
    "meta": { "$ref": "#/definitions/meta" }
  },
  "definitions": {
    "meta": {
      "type": "object",
      "required": ["readMode", "databaseLocked", "readAt", "status"],
      "properties": {
        "readMode": { "type": "string", "enum": ["direct", "local", "snapshot"] },
        "databaseLocked": { "type": "boolean" },
        "snapshotCreatedAt": { "type": "string", "format": "date-time" },
        "sourceDbMtime": { "type": "string", "format": "date-time" },
        "dataAgeSeconds": { "type": ["integer", "null"], "minimum": 0 },
        "readAt": { "type": "string", "format": "date-time" },
        "status": { "type": "string" },
        "errorCode": { "type": ["string", "null"] },
        "warnings": { "type": "array", "items": { "type": "string" } }
      }
    },
    "hit": {
      "type": "object",
      "required": ["id", "text", "date", "groupedId", "album"],
      "properties": {
        "id": { "type": "integer" },
        "text": { "type": "string" },
        "date": { "type": "integer" },
        "groupedId": { "type": "integer" },
        "album": {
          "type": "array",
          "items": { "$ref": "#/definitions/media" }
        },
        "chatId": { "type": "integer" },
        "chatTitle": { "type": "string" },
        "chatUsername": { "type": "string" },
        "chatKind": { "type": "string" }
      }
    },
    "media": {
      "type": "object",
      "properties": {
        "id": { "type": "integer" },
        "kind": { "type": "string" },
        "file": { "type": "string" },
        "ext": { "type": "string" },
        "size": { "type": "integer" },
        "duration": { "type": "integer" },
        "width": { "type": "integer" },
        "height": { "type": "integer" },
        "text": { "type": "string" }
      }
    }
  }
}
```

### 4.3 批量结果

批量模式（`-batch`）正文是上面单条结果的数组，每条带自己的 `page.meta`：

```json
[
  {
    "chat": "t.me/xxx",
    "query": "剧名",
    "ok": true,
    "page": { "/* 同 4.2 单条结果字段，含 meta */" : {} },
    "error": "仅 ok=false 时出现"
  }
]
```

## 5. 正文深校验（结构 + 计数口径）

头区和正文合法性验完还不够：一份字节没坏、JSON 也合法的正文，照样可能字段类型写错或
计数自相矛盾。这类快照一律判 `VALIDATION_FAILED`，绝不因为「指纹对得上」就落到 `SUCCESS`。

实现：`internal/evidence/body.go` 的 `ValidateBody`，回读（`ReadSnapshot`）与
`schemacheck` 共用同一份校验。

结构校验：

- 单条结果必填 `chatId`(int)、`chatTitle`(string)、`query`(string)、`kind`(枚举)、
  `total`(int)、`scanned`(int)、`hasMore`(bool)、`hits`(array)、`meta`(object)；
- 整数字段必须是整数，写成字符串或小数直接判错（不接受隐式转换）；
- `kind` 只能是 `all` / `media` / `photo` / `document`；
- `hits` 每条必填 `id`(int)、`text`(string)、`date`(int)、`groupedId`(int)、`album`(array)；
  可选 `chatId` / `chatTitle` / `chatUsername` / `chatKind` 校验类型；
- `album` 每条媒体的 `id/size/duration/width/height` 必须是整数、`kind/file/ext/text` 必须是字符串；
- `meta` 必填 `readMode`(三态枚举)、`databaseLocked`(bool)、`readAt`(非空 string)、`status`(七态枚举)；
  `errorCode` 成功态必须为 `null`，非成功态必须与 `status` 同值；`warnings` 必须是字符串数组；
- **头区与正文交叉**：正文 `meta.status` 必须与头区 `status` 同值，两处不一致判 `VALIDATION_FAILED`
  （防止「头区写失败、正文写成功」这种错配被当成成功）。

计数口径一致性（相册展开补出来的成员要先扣掉：同一 `groupedId` 的命中，`album` 里除第一条外的
成员不来自服务端本页命中，记作 `albumExtra`；有效命中数 `eff = len(hits) - albumExtra`）：

- `total ≥ 0`、`scanned ≥ 0`；
- `total > 0 ⇒ eff ≤ total`（命中条数不可能超过服务端报告的命中总数）；
- `len(hits) > 0 ⇒ scanned > 0`（一条都没扫到却声称有命中，矛盾）；
- `hasMore == true ⇒ total == 0 或 eff < total`（声称还有下一页，就不能已经取满 total）。

批量结果（`-batch`）按数组逐条校验：带 `page` 的按页校验；直连批量把页字段摊在条目上、
`ok=false` 的条目允许没有 `page`；两者都不满足的条目判错。

## 6. 故障注入覆盖

回归测试在临时目录造假快照，不触碰真实 `kv.db` 与下载产物。注入用例与判定：

| 故障 | 注入方式 | 判定状态码 |
| --- | --- | --- |
| 正文截断 | 保留文件前半段覆写 | `VALIDATION_FAILED` |
| 字节翻转 | 正文区域某字节 XOR 0xFF | `VALIDATION_FAILED` |
| SHA 不符 | 头区写成错误哈希 | `VALIDATION_FAILED` |
| 头区缺失 | 文件只保留正文，无 Magic/头区/空行 | `VALIDATION_FAILED` |
| 空文件 | 文件覆写为 0 字节 | `VALIDATION_FAILED` |
| 字节数不符 | 头区 `size` 加 1 | `VALIDATION_FAILED` |
| 头区 JSON 损坏 | 头区写成未闭合 JSON | `VALIDATION_FAILED` |
| 正文缺失 | 删除快照文件 | `RESOURCE_MISSING` |
| rename 前崩溃 | 临时文件已写、未提交正式文件 | `RESOURCE_MISSING` |
| rename 后头区不可用 | 正式文件只有正文、头区缺失 | `VALIDATION_FAILED` |
| 记录快照兜底 | 头区 `status = PARTIAL_SUCCESS`，正文完整 | `PARTIAL_SUCCESS` |
| 记录数据过期 | 头区 `status = DATA_STALE`，正文完整 | `DATA_STALE` |
| 记录占用 | 头区 `status = RESOURCE_LOCKED`，正文完整 | `RESOURCE_LOCKED` |
| 记录缺资源 | 头区 `status = RESOURCE_MISSING`，正文完整 | `RESOURCE_MISSING` |
| 记录校验失败 | 头区 `status = VALIDATION_FAILED`，正文完整 | `VALIDATION_FAILED` |
| 记录未知错误 | 头区 `status = UNKNOWN_ERROR`，正文完整 | `UNKNOWN_ERROR` |

核心断言：以上任何一条都不得被判 `SUCCESS`。
