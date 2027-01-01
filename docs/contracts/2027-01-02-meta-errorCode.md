# 契约登记稿：快照兜底时 meta.errorCode 补同值（TG-CLI-CONTRACT · 变更 A-002）

| 项 | 内容 |
| --- | --- |
| 契约主体 | `tgsearch` CLI（Telegram 下载器） |
| 变更编号 | A-002（取值修正，不加字段、不改字段名） |
| 提出方 | Telegram 下载器技术方 |
| 目标版本 | v0.3.3 |
| 登记状态 | **已由技术方登记 → 待追更管家（OMIYRA）书面确认兼容** |
| 可执行基线 | `internal/contract/baseline.json`（`schemacheck -check-contract`，rc=0 才算一致） |
| 关联门禁 | `schemacheck -snapshot <快照>`（正文深校验） |

## 1 变更内容（只改取值）

| 位置 | 变更前 | 变更后 |
| --- | --- | --- |
| `meta.errorCode`，当 `meta.status = PARTIAL_SUCCESS`（会话库被下载器占用、走只读快照兜底） | `null` | `"PARTIAL_SUCCESS"` |

其他一切不变：

- **flag 26 个**一字未动（`schemacheck -check-contract` 在改动前后均 rc=0）。
- 其余 JSON 字段名、类型、层级一字未动（结构体 15 / 正文键 11 基线不变）。
- 其余状态码的取值行为不变：`SUCCESS` 仍是 `errorCode: null`；`DATA_STALE`、`RESOURCE_LOCKED`、`VALIDATION` 等
  本来就是「status 与 errorCode 同值」，本次只是把 `PARTIAL_SUCCESS` 这唯一一个漏网的状态补上。
- 库结构（`search_index.db` schema v4）与数据目录布局未动，**无迁移**。

## 2 为什么改

既有口径早就写明「非成功态 `errorCode` 必须与 `status` 同值」（`docs/SKILL.md` 与
`internal/evidence/body.go` 的校验规则），但 `cmd/tgsearch` 的快照兜底分支只写了 `Status`、漏了 `ErrorCode`。
结果是**自己的产物过不了自己的门禁**：`schemacheck -snapshot` 对快照输出判 rc=1
（原文：`body.meta.errorCode: 非成功态 PARTIAL_SUCCESS 必须是同值错误码，实际为 null`）。

对下游的实际影响是「读到 `null` 时无法确认这是成功态还是快照兜底」——`status` 字段本来是唯一权威，
但习惯只看 `errorCode` 的读者会把快照结果误当直连结果。

## 3 对下游（追更管家 OMIYRA）的影响与建议断言

1. **只有快照路径的取值变化**：`readMode=snapshot` 时 `errorCode` 由 `null` 变 `"PARTIAL_SUCCESS"`。
   直连（`readMode=direct`）与本地库（`readMode=local`）路径的取值完全不变。
2. **若下游用 `errorCode == null` 判「这次读是干净的」**，需改成按 `status == "SUCCESS"` 判，
   或把 `errorCode` 的接受集合放宽为 `null | "PARTIAL_SUCCESS"`。推荐前者：`status` 是单一权威。
3. 建议断言（消费侧自己的测试里钉住，不必依赖上游）：
   - `status == "SUCCESS"` ⇒ 允许 `errorCode` 为 `null` 或缺省；
   - `status != "SUCCESS"` ⇒ 若有 `errorCode`，必须等于 `status`；若无 `errorCode`，按 `status` 处理即可（容错）。
4. 本变更**不要求**下游改任何代码才能继续跑：`null` 变字符串是「更严格的自洽」，容错读取天然兼容。

## 4 兼容性与回退

- 兼容性：字段名与类型不变（`errorCode` 仍是字符串或 null），只是非成功态不再给 null。属向后兼容的取值收紧。
- 回退方式：若下游书面反馈不兼容，把 `cmd\tgsearch\main.go` 里快照分支的 `meta.softCode(statusPartial)`
  换回 `meta.Status = statusPartial`（一行），重新发一个 patch 即可；本步回退不影响 v0.3.2 已发内容。
- 门禁证据：`go test ./cmd/tgsearch -run TestSnapshotPartialPassesSchemaCheck` rc=0；
  退回旧写法时同一测试 rc=1（已在 v0.3.3 提交说明里留证）。
