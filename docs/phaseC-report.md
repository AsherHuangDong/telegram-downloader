# Phase C 交付报告：双来源影视资源发现 + 统一搜索（v0.3.0 阶段）

本报告只写**实机测到的数**。凡未取得真样本的，集中在第 6 节「未验证 / 限制」里如实标注，不做推断式已验证。

---

## 1. 版本与提交

| 项 | 值 |
| --- | --- |
| 工程版本 | `internal/version` = **0.2.4**（未擅自升号；`v0.3.0` 只是阶段代号） |
| 代码提交链（Phase C 段） | `33e616a`(B) → `3ee6460`(C1) → `b0ba81a`(C2) → `13dc782`(R2) → `87032ca`(C3) → `6218c81`(R3) → `02e7ff8`/`0ed4f5c`(C4) → `8db1b68`(R4) → `ecdb792`(R5) → `8651356`(R6) → 本报告的 `docs(PhaseC-C5)` 提交 |
| 分支 / 远端 | `main`；远端 push 仍搁置（本机 GitHub 凭据失效），本轮只做本地提交 |

## 2. 数据层：v2 → v3 迁移

v3 把三处 CHECK 一次补齐（`source_channels.access_status` 增 `unresolvable`/`stale_hash`、`indexed_messages.parse_status` 增 `needs_review`/`skipped_listing`、`candidate_channels.ref_kind` 增 `invite`），SQLite 改 CHECK 只能重建表，走影子表 + `INSERT SELECT` + 改名 + 重建索引。

实机验证（真实库副本，非 GUI 那份）：

| 项 | 实测值 |
| --- | --- |
| 迁移前 | `schemaVersion=2`，0 行 |
| 迁移后 | `schemaVersion=3`，192,512 B |
| 自动备份 | `search_index.pre-v3.20261231-115203.db`，126,976 B（`VACUUM INTO` 快照，独立可打开、版本仍为 2） |
| 完整性 | `integrity_check = ok`，`foreign_key_check` 返回 0 行 |
| 结构 | 9 张表 / 22 个索引 |
| 版本行 | `schema_migrations` 有 1 / 2 / 3 三条，第 3 条备注正确 |
| 幂等 | 再开一次不再生成第二份 `pre-v3` 备份，版本仍 3 |

旧二进制门禁（用 `git archive 8db1b68` 编出的 v2 二进制）：

```
v2 打 v3 库：searchindex: schema version newer than supported: 库结构版本 3，程序支持到 2   （exit 1）
v2 打 pre-v3 备份：schemaVersion=2，正常
```

新枚举确已落库：

- `access_status` 能写 `unresolvable`，配 `retry_count=1`、`next_retry_at` = 当前 +1h；
- `parse_status` 落的是 `needs_review` / `parsed` / `skipped_listing` 三种真实值（不再用 `pending` 兜）。

## 3. 真样本采集（临时索引库 `index3.db`，会话库 `%APPDATA%\TelegramDownloader\session`）

| 来源 | 页 / 条 | 资源 | 线索 | `stopped` | `access_status` |
| --- | --- | --- | --- | --- | --- |
| `@durov`（公开频道） | 6 页 / 504 条 | 179 | 75 | `done` | `readable` |
| `t.me/c/3918995486`（私有无消息号，AI 短剧） | 20 页 / 2000 条 | 1907 | — | `page_limit` | — |
| `@sousuoo_jisouz`（文本索引频道） | 20 页 / 1857 条 | 1（新增） | 814 | `page_limit` | `readable` |

配套判据：

| 判据 | 实测 |
| --- | --- |
| 内容身份 | 私有频道资源 `content_key` **全部** `doc:<documentID>` 形态 |
| 幂等（R2） | 复位 `next_offset` 后重采 504 条 → `inserted=0 / updated=504 / resources=0 / hints=0`（真幂等，不是空转） |
| 文本类不产资源 | 三类文本（`unknown_text` / `text_listing` / `text_note`）产出资源 **0 行** |
| 跨源串号 | `content_key` 重复 **0 行** |
| invite 链接 | `add` 阶段即拒，exit 1，库内无候选行 |
| 私有链接不可解析 | exit 5，元数据（`accessStatus/lastErrorKind/retryCount/nextRetryAt`）齐 |
| `probe` / `prune`(dry-run) / `stats` | 正常；kv.db 采样 131,072 B、sha 前缀 `9b74a8a3d5a5cd36`、`locked=false` |

## 4. CLI 契约（与旧用法共存）

`-mode resources` 新增 9 个动作（`crawl / probe / sources / candidates / add / confirm / reject / stats / prune`，另 `help`），11 个旧 flag 与其输出 JSON 字段**一个字没动**（OMIYRA 仍走 `-global -kind media -batch`）。

退出码：0 成功 / 1 一般失败（含会话库缺失、无登录态、`SOURCE_STATUS_NOT_PERSISTED`）/ 2 kv.db 被占 / 3 需加入频道 / 4 无效 / 5 解析不到。

两条前置关卡：`-session-dir` 指到不含 `kv.db` 的目录 → `SESSION_MISSING` + exit 1 且**不新建文件**；库在但无 auth key → `AUTH_REQUIRED` + exit 1 且**不发任何网络请求**。

## 5. 本轮（C5）修的一个语义毛病

撞单轮上限时 `crawl_state.phase` 曾停在 `running`（被读成「正在采」）。现在按停止原因落：

| `stopped` | `phase` | `next_offset` |
| --- | --- | --- |
| `done` | `idle` | 已到最早 |
| `page_limit` / `msg_limit` | `partial` | 未采部分的上界 |
| `flood` / `permission` / `error`（含网络） | `error` | 不前进 |

单测 `TestC5PhaseReflectsStopped` 覆盖五档；`TestT06PageLimit` / `TestT06MessageLimit` 各加一条 phase 断言；`partial` 之后再跑一轮会回到 `idle`，且第二次首个取页 offset 等于上一次的 `nextOffset`（不从 0 重来）。

## 6. 未验证 / 限制（如实标注）

1. **`join_required` 分支只有单测**：账号恰好在目标群里，拿不到未加入的真实样本；`enabled=0` → GUI 加入 → `probe` 成功回 `readable`/`enabled=1` 这条链路**未在真机上跑通**，仅有 fake 测试覆盖。
2. **自动重探上限（4 次，1h/6h/24h/72h）只验到第 1 次**：真样本上只观察到 `retry_count=1`、`next_retry_at=+1h`。第 2/3/4 档与「第 4 次后留空停止自动」**没有真样本**，只有单测（`TestC5AccessUnresolvableBackoff` 的 5 轮）。
3. **跨源同 `doc` 合并只有单测与探针**：真库里的两个频道（durov、AI 短剧频道）没有共同文件，`source_count>1` 的真实案例**未出现**；合并逻辑仅在单测与人工构造探针上验过。
4. 本轮没有在真机上重验 v3 迁移后的**已有数据**库（真实 GUI 那份 `search_index.db` 迁移前是 0 行）；带数据迁移的证据来自单测 `TestMigrateV2ToV3PreservesRows`（逐表行数对账）。

## 7. 已知边界（记录在案，不在本期改）

| 边界 | 现状 | 归属 |
| --- | --- | --- |
| 四类媒体都算资源 | `photo` 也进 `discovered_resources`，影视场景噪音大（实测 durov 分布：document 5 / photo 109 / video 65） | 留 v0.3.1 做产品决策（是否只收 media 白名单） |
| `.ts` 无数字名 与 `01.tsx` | 已知误判，已在 C2 披露并由你接受 | 已知残留，**禁止再放开** |
| `LIKE` 未走索引 | `norm_title LIKE '%kw%'` 是整表扫 + 临时 B-tree（`EXPLAIN QUERY PLAN` = `SCAN discovered_resources / USE TEMP B-TREE FOR ORDER BY`） | 数据量上来再加 FTS5 或前缀索引 |

`LIKE` 实测（临时库，行数与真样本对齐：`indexed_messages=4361`、`discovered_resources=1907`；30 轮，含 `ORDER BY ... LIMIT 50`）：

| 查询 | 命中（LIMIT 前） | 耗时 |
| --- | --- | --- |
| `discovered_resources.norm_title LIKE '%短剧%'`（contains） | 1271 | 均值 0.35 ms / 最大 1.16 ms |
| `discovered_resources.norm_title LIKE 'ai短剧%'`（前缀） | 1271 | 均值 0.36 ms / 最大 1.37 ms |
| `indexed_messages.caption LIKE '%短剧%'`（contains） | 4361 | 中位 2.00 ms / 均值 1.88 ms / 最大 3.45 ms |

说明：毫秒级小值受 Windows 计时粒度影响（部分轮次记到 0.00 ms），所以给均值与最大值；前缀形态同样走 `SCAN`，索引在这种 `ORDER BY last_seen_at` 组合下没被用上——这也是第 7 节把它列为已知边界的依据。

## 8. 下一步

- 等你的 Phase C 验收结论；
- v0.3.1 待决的产品项：资源白名单（photo 是否入表）、`LIKE` → FTS5/前缀索引、`join_required` 真样本补齐；
- 远端 push 仍搁置，等你恢复 GitHub 凭据。
