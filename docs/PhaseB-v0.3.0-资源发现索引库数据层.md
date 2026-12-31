# Phase B：v0.3.0 资源发现索引库（数据层）

> 上游：`docs/PhaseA-v0.3.0-双来源影视资源发现-源码现状与技术实施方案.md`（HEAD `f686e11`，纯只读勘查）
> 本轮范围：**只做数据层**。不碰 GUI、不做自动下载、不改 OMIYRA、不重写会话管理、不接入完整采集流程。
> 真实版本：`internal/version/version.go` → `0.2.4`（Phase67）。v0.3.0 是目标版本，尚未打号。

---

## 0. 本轮做了什么（一句话）

新增独立库 `search_index.db` 与包 `internal/searchindex`，用**三层身份**（content / episode / source）落五张核心表，提供事务化幂等写入、唯一约束与索引、备份恢复，并先把 H1（未加入的公开频道能否直读历史）**实测**清楚。

`kv.db`、`history.db` 表结构、`watchlist.json`、`library.db`、下载内核、`go.mod`、`cmd/tgsearch` 全部未改动。

---

## 1. H1 先验：未加入的公开频道到底能不能读

**约束遵守情况**：全程只用 tdl 的独立登录态 `C:\Users\黄东\.tdl\data\default`（bucket `default`，key `session`），
**从未**打开 GUI 的 `session\kv.db` 或其副本（副本同 auth key 一样会踢掉在线会话），GUI（PID 33164）未关闭、未干扰。
登录身份 `id=5805061762 username=jam_smith`，与 GUI 同账号但**独立 auth key**，因此并发连接不踢 GUI。

探针与原始输出（仓库外，不入库）：
- `C:\Users\Public\phaseB\kvls\` — 只读列出 tdl bolt 的 bucket/key 结构
- `C:\Users\Public\phaseB\h1probe\` — 建 client → `resolveUsername` → `MessagesGetHistory(limit=5)`
- `C:\Users\Public\phaseB\h1-result.txt` — 全部实测输出（2177 B）
- 跑前登录态备份：`C:\Users\Public\phaseB\tdl-session-backup\default`（SHA-256 `50327760a78b3f17f209e376871121253c6d97126709055a0a551b53974984ef`）

| 场景 | 实测结果 | 对应 `access_status` |
| --- | --- | --- |
| 未加入**广播频道** `@durov`（id=1006503122） | ✅ resolve 成功 → 历史成功，`count=510`，取到 5 条真实消息（最新 id=585） | `readable` |
| 广播频道分页深度（durov，10 页×100） | ✅ 6 页取到 **504/510**（100/99/98/97/100/10），可翻到最早，无中途封顶 | `readable` |
| 未加入广播频道 `@telegram`（id=1005640892） | ✅ 5 条，且**带完整 document 元信息**：`doc=4931865153055491682 size=5697716 mime=video/mp4 name="signed gifts.mp4"` | `readable` |
| 未加入**群(megagroup)** `@tdlibchat`（id=1279877202） | ⚠️ resolve 成功、`count=137794`，但**消息 0 条** | `join_required` |
| 私有 `t.me/c/4348282842`（无 accessHash） | ❌ `rpc error 400: CHANNEL_INVALID` | `invalid` |
| 对照：已加入的 megagroup（id=3472522363） | ✅ `count=286432`，取到 3 条 → 排除「解析 bug 导致 0 条」 | `readable` |

**结论（可对外声称的范围）**：来源 B（`search_channel`）对**未加入的公开广播频道**可用——能 resolve 拿 accessHash、能读历史、能翻页、能拿 `document.id / size / mime / 文件名`。
所以 `content_key` 可以走 `doc:<id>` 强关联，不必全靠 `nm:` 兜底。
对**未加入的群**不可用（必须 `join_required`，等用户手动确认加入，**不自动加入**）；对**无 accessHash 的私有 `t.me/c`** 不可用（`invalid`）。

---

## 2. 表结构（`internal/searchindex/schema.go`，`schemaVersion = 1`）

六张表：`schema_migrations`（迁移基础设施）+ 五张核心表。

```sql
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER PRIMARY KEY,
    applied_at TEXT NOT NULL
);

-- ① 双来源频道：joined_channel / search_channel 共用一表，靠 kind 区分、各自独立启停
CREATE TABLE IF NOT EXISTS source_channels (
    id            TEXT PRIMARY KEY,
    kind          TEXT NOT NULL CHECK (kind IN ('joined_channel','search_channel')),
    ref           TEXT NOT NULL DEFAULT '',          -- @username 或 t.me 链接或 chat_id
    chat_id       INTEGER NOT NULL DEFAULT 0,
    access_hash   INTEGER NOT NULL DEFAULT 0,
    username      TEXT NOT NULL DEFAULT '',
    title         TEXT NOT NULL DEFAULT '',
    chat_kind     TEXT NOT NULL DEFAULT '',          -- broadcast|megagroup|group|user|bot
    enabled       INTEGER NOT NULL DEFAULT 1,
    access_status TEXT NOT NULL DEFAULT 'unknown'
                  CHECK (access_status IN ('unknown','readable','join_required','private','invalid')),
    crawl_mode    TEXT NOT NULL DEFAULT 'head',      -- head|backfill|tail
    crawl_pages   INTEGER NOT NULL DEFAULT 5,
    interval_min  INTEGER NOT NULL DEFAULT 0,
    last_crawl_at TEXT NOT NULL DEFAULT '',
    last_status   TEXT NOT NULL DEFAULT '',
    cursor_top    INTEGER NOT NULL DEFAULT 0,
    cursor_oldest INTEGER NOT NULL DEFAULT 0,
    added_at      TEXT NOT NULL DEFAULT '',
    updated_at    TEXT NOT NULL DEFAULT ''
);

-- ② 已采集消息：主键即幂等键
CREATE TABLE IF NOT EXISTS indexed_messages (
    source_id    TEXT NOT NULL,
    chat_id      INTEGER NOT NULL DEFAULT 0,
    message_id   INTEGER NOT NULL,
    date         INTEGER NOT NULL DEFAULT 0,
    kind         TEXT NOT NULL DEFAULT '',
    document_id  INTEGER NOT NULL DEFAULT 0,
    size         INTEGER NOT NULL DEFAULT 0,
    mime         TEXT NOT NULL DEFAULT '',
    name         TEXT NOT NULL DEFAULT '',
    caption      TEXT NOT NULL DEFAULT '',
    grouped_id   INTEGER NOT NULL DEFAULT 0,
    duration     INTEGER NOT NULL DEFAULT 0,
    width        INTEGER NOT NULL DEFAULT 0,
    height       INTEGER NOT NULL DEFAULT 0,
    fwd_chat_id  INTEGER NOT NULL DEFAULT 0,
    fwd_name     TEXT NOT NULL DEFAULT '',
    fwd_msg_id   INTEGER NOT NULL DEFAULT 0,
    edit_date    INTEGER NOT NULL DEFAULT 0,
    deleted      INTEGER NOT NULL DEFAULT 0,
    parse_status TEXT NOT NULL DEFAULT 'pending'
                 CHECK (parse_status IN ('pending','parsed','skipped','failed')),
    content_key  TEXT NOT NULL DEFAULT '',
    indexed_at   TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (source_id, message_id)
);

-- ③ 发现的资源：三层身份的列分开，三个状态列互相独立
CREATE TABLE IF NOT EXISTS discovered_resources (
    id              TEXT PRIMARY KEY,
    content_key     TEXT NOT NULL DEFAULT '',   -- doc:<id>，强关联
    suspect_key     TEXT NOT NULL DEFAULT '',   -- nm:<sha1>，仅供提示
    episode_key     TEXT NOT NULL DEFAULT '',   -- <标题>#S<n>E<n>，仅供聚合
    title           TEXT NOT NULL DEFAULT '',
    norm_title      TEXT NOT NULL DEFAULT '',
    season          INTEGER NOT NULL DEFAULT 0,
    episode         INTEGER NOT NULL DEFAULT 0,
    quality         TEXT NOT NULL DEFAULT '',
    codec           TEXT NOT NULL DEFAULT '',
    subtitle        TEXT NOT NULL DEFAULT '',
    kind            TEXT NOT NULL DEFAULT '',
    size            INTEGER NOT NULL DEFAULT 0,
    mime            TEXT NOT NULL DEFAULT '',
    document_id     INTEGER NOT NULL DEFAULT 0,
    source_count    INTEGER NOT NULL DEFAULT 1,
    parse_status    TEXT NOT NULL DEFAULT 'pending'
                    CHECK (parse_status IN ('pending','parsed','skipped','failed')),
    resource_status TEXT NOT NULL DEFAULT 'discovered'
                    CHECK (resource_status IN ('discovered','parsed','accessible','downloadable','unavailable')),
    download_status TEXT NOT NULL DEFAULT 'none'
                    CHECK (download_status IN ('none','queued','downloading','downloaded','failed')),
    first_seen_at   TEXT NOT NULL DEFAULT '',
    last_seen_at    TEXT NOT NULL DEFAULT ''
);

-- ④ 资源 × 来源：证据行，永不因聚合而删除
CREATE TABLE IF NOT EXISTS resource_sources (
    resource_id TEXT NOT NULL,
    source_id   TEXT NOT NULL,
    chat_id     INTEGER NOT NULL DEFAULT 0,
    message_id  INTEGER NOT NULL,
    document_id INTEGER NOT NULL DEFAULT 0,
    size        INTEGER NOT NULL DEFAULT 0,
    name        TEXT NOT NULL DEFAULT '',
    caption     TEXT NOT NULL DEFAULT '',
    link        TEXT NOT NULL DEFAULT '',
    seen_at     TEXT NOT NULL DEFAULT '',
    alive       INTEGER NOT NULL DEFAULT 1,
    PRIMARY KEY (resource_id, source_id, message_id)
);

-- ⑤ 采集进度（断点续采）
CREATE TABLE IF NOT EXISTS crawl_state (
    source_id   TEXT PRIMARY KEY,
    phase       TEXT NOT NULL DEFAULT 'idle',
    next_offset INTEGER NOT NULL DEFAULT 0,
    scanned     INTEGER NOT NULL DEFAULT 0,
    parsed      INTEGER NOT NULL DEFAULT 0,
    resources   INTEGER NOT NULL DEFAULT 0,
    started_at  TEXT NOT NULL DEFAULT '',
    updated_at  TEXT NOT NULL DEFAULT '',
    note        TEXT NOT NULL DEFAULT ''
);
```

### 索引与唯一约束

| 表 | 名称 | 类型 | 列 | 为什么这样建 |
| --- | --- | --- | --- | --- |
| source_channels | `ux_source_kind_ref` | UNIQUE | `(kind, ref)` | 同一 ref 在两种来源下可以各存一条（A/B 独立），同类内不许重复 |
| source_channels | `ix_source_chat` | 普通 | `chat_id` | 按 chat 反查来源 |
| source_channels | `ix_source_sched` | 普通 | `(enabled, last_crawl_at)` | 调度扫描「该采的源」 |
| indexed_messages | PK | 主键 | `(source_id, message_id)` | 同频道同消息重复写只更新 |
| indexed_messages | `ix_msg_source_date` | 普通 | `(source_id, date DESC)` | 按源按时间倒序翻页 |
| indexed_messages | `ix_msg_doc` / `ix_msg_ckey` | 普通 | `document_id` / `content_key` | 按文件身份反查消息 |
| indexed_messages | `ix_msg_parse` | 普通 | `(parse_status, date DESC)` | 待解析队列 |
| discovered_resources | `ux_resource_content` | **UNIQUE, partial** `WHERE content_key <> ''` | `content_key` | 只有「有内容身份」的资源才唯一；空串不能互撞 |
| discovered_resources | `ix_resource_suspect` | 普通, partial | `suspect_key` | 疑似重复要允许同值多行，**故意不唯一** |
| discovered_resources | `ix_resource_episode` | 普通, partial | `episode_key` | 聚合展示只做归组查询，不当唯一键 |
| discovered_resources | `ix_resource_feed` | 普通 | `(resource_status, last_seen_at DESC)` | 发现页 feed |
| discovered_resources | `ix_resource_doc` / `ix_resource_title` | 普通 | `document_id` / `norm_title` | 反查与同名聚合 |
| resource_sources | PK | 主键 | `(resource_id, source_id, message_id)` | 一条消息多资源（相册）、一条资源多来源 |
| resource_sources | `ix_rs_resource` | 普通 | `(resource_id, alive)` | 取某资源的有效来源 |
| resource_sources | `ix_rs_source` | 普通 | `(source_id, message_id)` | 按来源回溯 |
| resource_sources | `ix_rs_chat` | 普通 | `(chat_id, message_id)` | 按 chat 定位 |
| crawl_state | PK | 主键 | `source_id` | 一源一条进度 |

---

## 3. 三层身份与三条不变式（`internal/searchindex/model.go`）

| 层 | 键 | 生成规则 | 代码位置 | 能做什么 / 不能做什么 |
| --- | --- | --- | --- | --- |
| content | `content_key` = `doc:<documentID>` | `DocumentID > 0` 才有；转发保持 doc id 不变 | `model.go:201 ContentKeyDoc` | 相同即「同一文件」，强关联可合并；为空表示内容身份未知 |
| content（弱） | `suspect_key` = `nm:<sha1(归一标题\|size\|mime)>` | `size > 0` 才算；归一化含全角转半角、去空白标点、小写 | `model.go:210 SuspectKey` | **只标记疑似**，绝不据此合并或删源 |
| episode | `episode_key` = `<归一标题>#S<季>E<集>` | 标题为空则不给键（不能只凭集数聚合） | `model.go:219 EpisodeKey` | 聚合展示；**不代表同一文件** |
| source | `resource_sources` 行 | 频道 + 消息 ID + 可选 link | `schema.go:131` | 一条资源可多条；**永不删行**，消失只 `alive=0` |

不变式写死在包注释（`model.go:19-24`），不允许被后续「优化」掉：

- **I1** 同 `episode_key` ≠ 同一文件：聚合只归组，不合并行、不删行。
- **I2** 不同清晰度 / 编码 / 字幕版本必须并存：`quality`/`codec`/`subtitle` 参与区分。
- **I3** 聚合展示不得删除任何 `resource_sources` 行：只能 `alive=0`。

`Resource.ID` 的派生规则：
- 有 `content_key` → 先按 `content_key` 查，命中就复用该行 id（`Created=false`、`Merged=true`），`source_count` 重算。
- 无 `content_key` → id 由指纹 `sha1(nm|suspect|episode|quality|codec|subtitle|source_id|message_id|document_id)` 派生，**不同消息必不合并**（同消息重放才是幂等）。

---

## 4. 写入语义（`internal/searchindex/store.go`）

- `Open(path)`：`MkdirAll` + DSN `?_pragma=journal_mode(WAL)&busy_timeout(5000)&synchronous(NORMAL)&foreign_keys(1)`，`SetMaxOpenConns(1)`，Ping + `migrate`（事务内跑 DDL + `INSERT OR IGNORE schema_migrations`），**重复初始化不产生任何变化**。
- `UpsertMessages`：单事务 + 两条预编译语句（exists / upsert）；`SourceID` 空或 `MessageID <= 0` → `ErrInvalid` 让**整批回滚**；返回 `WriteStats{Inserted,Updated,Unchanged}`。
- `UpsertResource`：先按三层键定位（规则见上），再 upsert 资源行，逐条 `ON CONFLICT(resource_id,source_id,message_id)` 只复活不删行，最后 `source_count = COUNT(DISTINCT source_id) WHERE alive=1`，并查同 `suspect_key` 其它资源数置 `Suspect`。
- `MarkSourceAlive`：事务内改 `alive` 并重算 `source_count`，**不删行**。
- `SetResourceStatus`：`resource_status` 与 `download_status` 是两列，互不覆盖。
- 备份恢复：`Backup` 用 `VACUUM INTO`（先删目标、路径走 `sqlQuote`）；`Restore` 先 `VerifyFile` → 复制到 `.tmp` → 原子 rename；`Verify` 跑 `PRAGMA integrity_check`，`VerifyFile` 额外校验六张表齐全。

---

## 5. 验收对照（10 条，缺一不算过）

| # | 验收项 | 覆盖测试 | 结果 |
| --- | --- | --- | --- |
| 1 | 库可重复初始化 | `TestOpenTwiceKeepsData` | PASS（二次 Open 后 `schemaVersion=1`、行数不变、`Verify` ok） |
| 2 | 同频道同消息重复写不产生重复行 | `TestMessagesUpsertIsIdempotent` | PASS（3 条写两次：3 inserted → 0 inserted / 3 updated，行数仍 3） |
| 3 | 一条消息可关联多个资源 | `TestOneMessageManyResources` | PASS（同一 `("s1",900)` 挂 doc 601/602 → resources=2、resource_sources=2） |
| 4 | 同一资源可关联多个来源 | `TestOneResourceManySources` | PASS（doc:701 来自 s1/msg1 与 s2/msg2 → 同 id、`Merged=true`、Sources=2；重放仍 2 行，`source_count=2`） |
| 5 | 不同视频不因标题/大小/MIME 相同被强制合并 | `TestSuspectNeverMerged` | PASS（doc 801/802 三元组全同 → 两个不同 id、资源数 2、`suspect_key` 相同、`content_key` 不同、第二次 `Suspect=true`） |
| 6 | 不同清晰度版本可并存 | `TestQualityVariantsCoexist` | PASS（1080p / 2160p 不同 doc 同 episode → 2 行，Feed 里同一 `episode_key` 出现 2 次） |
| 7 | 事务失败可回滚 | `TestTransactionRollback` | PASS（批里第 3 条 `messageID=0` → `errors.Is(err, ErrInvalid)`，落库 0 行） |
| 8 | 异常退出后库可重新打开 | `TestReopenAfterAbruptExit` | PASS（子进程写 5 条后**不 Close 直接 os.Exit(0)**，父进程 Open 后 `Verify` ok、5 行在） |
| 9 | A/B 两种来源可独立启停 | `TestSourcesToggleIndependently` | PASS（joined + search 两源不同 id，关 A 后 enabled 只剩 B，再开回 2） |
| 10 | 备份恢复成功 | `TestBackupAndRestore` + `TestInitAtDataDir` | PASS（`Backup` → `VerifyFile` → 直接 Open 备份比对 stats → `Restore` 到新路径 → Open + `Verify` + stats 一致） |

补充测试：`TestSourceEvidenceNeverDeleted`（证据行永不删）、`TestStatusColumnsIndependent`（三个状态列互不影响）、`TestCrawlStateRoundTrip`、`TestKeyFunctions`。

**实跑输出（`go test ./internal/searchindex/ -v -count=1`）**：

```
--- PASS: TestOpenTwiceKeepsData (0.02s)
--- PASS: TestMessagesUpsertIsIdempotent (0.01s)
--- PASS: TestOneMessageManyResources (0.01s)
--- PASS: TestOneResourceManySources (0.01s)
--- PASS: TestSuspectNeverMerged (0.01s)
--- PASS: TestQualityVariantsCoexist (0.01s)
--- PASS: TestTransactionRollback (0.01s)
--- PASS: TestReopenAfterAbruptExit (0.24s)
--- PASS: TestSourcesToggleIndependently (0.01s)
--- PASS: TestBackupAndRestore (0.03s)
--- PASS: TestSourceEvidenceNeverDeleted (0.01s)
--- PASS: TestStatusColumnsIndependent (0.01s)
--- PASS: TestCrawlStateRoundTrip (0.01s)
--- PASS: TestKeyFunctions (0.00s)
PASS
ok  github.com/pczx/telegram-downloader/internal/searchindex  1.008s
```

### 真实数据目录现场验证（`SI_INIT_DIR` 触发，默认 skip）

```
初始化完成 path=C:\Users\黄东\AppData\Roaming\TelegramDownloader\search_index.db version=1
写入完成 resource=nm:460dbc35228b3df33bd3240427e18077c196e89d created=true
备份完成 backup=...\TelegramDownloader\backup\search_index-20261231-091310.db
  stats={SchemaVersion:1 Sources:1 SourcesEnabled:1 Messages:2 Resources:1
         ResourceSources:1 ByResourceStatus:map[discovered:1] BySourceKind:map[search_channel:1]}
恢复完成 path=...\TelegramDownloader\restore-check\search_index.db  stats=…（同上）
--- PASS: TestInitAtDataDir (0.12s)
```

即：新库在真实数据目录里被建出来、写完、备份、再从备份重建，stats 完全一致。

---

## 6. 构建与静态检查

| 项 | 命令 | 结果 |
| --- | --- | --- |
| 构建 | `go build ./...` | exit 0 |
| 静态检查 | `go vet ./...` | exit 0 |
| 全量测试 | `go test ./... -count=1` | 21 个有测试的包全 `ok`，7 个 `no test files`，无 FAIL |
| 格式（本轮 5 个文件） | `gofmt -l internal\searchindex\ internal\appcfg\` | 空（干净） |

`internal/appcfg/appcfg.go` 的 const 块对齐在 HEAD 就已不符合 gofmt（历史遗留），本轮既改该文件，顺带把该块格式化。
全仓仍有 **39 个**历史文件不符合 gofmt（`build/ios/*`、`internal/download/advanced.go` 等，本轮未动），**有意不修**以免扩大范围。

---

## 7. `kv.db` 前后对比（证明没碰）

| 时点 | SHA-256 | 大小 | mtime |
| --- | --- | --- | --- |
| Phase A 记录 | `cf9bd89e052f3b05548680e3e33ade6db666c6a19201cbbb2d00dc2f681e66e3` | 131,072 | 2026-12-31T08:45:44 |
| **本轮开始前** | `d09716e0737929aa5fc7679d03371236136646c9a5e438206707ce5c32fd7856` | 131,072 | 2026-12-31T09:04:11 |
| **本轮结束后** | `d09716e0737929aa5fc7679d03371236136646c9a5e438206707ce5c32fd7856` | 131,072 | 2026-12-31T09:04:11 |

**本轮前后完全一致。** 与 Phase A 记录的差异发生在两轮之间，归因 GUI 自己在运行（PID 33164 持锁并持续更新 session/peer 缓存），不是本轮操作——代码级证据：

```
Select-String -Path internal\searchindex\*.go -Pattern "bbolt|kv\.db|store\.OpenKV"
→ 命中 0
```

本包只用 `modernc.org/sqlite` 打开 `search_index.db`；H1 探针只收到 `.tdl\data\default` 一个路径。
读取方式：GUI 持独占锁，`Get-FileHash` 会失败，必须 `[IO.File]::Open($p,'Open','Read','ReadWrite')` 共享读后算 SHA。

---

## 8. 改动文件清单与 diff

```
 M internal/appcfg/appcfg.go      | 13 +++++++++++-------   (+6 行 SearchIndexPath()，+7/-7 const 块对齐)
?? internal/searchindex/model.go      8,543 B  三层身份 + 枚举 + 键函数
?? internal/searchindex/schema.go     8,653 B  ddlV1（六表 + 全部索引）+ 幂等 migrate
?? internal/searchindex/store.go     36,168 B  Open/Upsert*/Feed/Stats/备份恢复
?? internal/searchindex/store_test.go 19,261 B  15 个测试（含现场验证）
```

`go.mod`、`kv.db`、`history.db`、`cmd/tgsearch`、`main.go`、下载内核、Wails 前端：**0 改动**。

---

## 9. 有意不做 / 未解决问题

1. **`cmd/tgsearch -mode resources` 尚未加**（用户已定方向，但不在 Phase B 范围清单里）。CLI 骨架留待 Phase C，语义保持「默认模式、旧 flag、旧 JSON 完全不变，新模式独立解析」。
2. **未接入 `main.go`**：`appcfg.SearchIndexPath()` 已提供路径，但 GUI 启动未 Open 该库，属 Phase C/D。
3. **H2 未验**：私有 `t.me/c` 在**已登录且有 peer 缓存**时能否拿到 accessHash（`peers:key:channel_:<id>` 在 tdl 库里存在，但本轮测的 4348282842 不在）。影响 `access_status=private` 的可用性判断。
4. **H3 未验**：`modernc.org/sqlite` 是否编译进 FTS5。当前 feed 走 `norm_title` 普通索引 + `LIKE`，若后续要全文检索需先验 FTS5，否则退回「标题归一 + 前缀」方案。
5. **`source_count` 语义**：现为 `COUNT(DISTINCT source_id) WHERE alive=1`，即「有几个来源频道」，不是「有几条证据行」。相册同一频道多条消息仍算 1，这是刻意的——若产品要「证据条数」需另加列。
6. **`deleted` 感知**：表里有 `deleted` 列，但 MTProto 侧如何拿到删除事件（`UpdateDeleteMessages` 需长期在线）尚未接，Phase B 只留列。

---

## 10. 复现命令

```powershell
$env:GOROOT='D:\tools\_toolchain\go-1.26.12'
$env:PATH='D:\tools\_toolchain\go-1.26.12\bin;'+$env:PATH
$env:GOTOOLCHAIN='local'
cd D:\tools\telegram-downloader

gofmt -l -w internal\searchindex\
go build ./...
go vet ./...
go test ./internal/searchindex/ -v -count=1
go test ./... -count=1

# 真实数据目录现场验证（会建 search_index.db，不碰 kv.db）
$env:SI_INIT_DIR='C:\Users\黄东\AppData\Roaming\TelegramDownloader'
go test ./internal/searchindex/ -run TestInitAtDataDir -v -count=1
Remove-Item Env:\SI_INIT_DIR
```
