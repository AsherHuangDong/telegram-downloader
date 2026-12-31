package searchindex

import (
	"context"
	"database/sql"
)

// schemaVersion 是本包的库结构版本。只允许「向后追加」的迁移，
// 已经发布的版本号不得改动语义。
//
// v2（Phase C / C1）在 v1 之上只做追加：
//   - 新表 candidate_channels / listing_hints / maintenance_log；
//   - source_channels 追加 8 列（access_hash_at 等错误与重试元数据）；
//   - schema_migrations 的 applied_at 列改名 migrated_at（见 ddlV2SchemaMigrations）。
//
// v3（Phase C / R6）把三张表的 CHECK 枚举补齐（SQLite 改 CHECK 必须重建表）：
//   - source_channels.access_status：+ unresolvable / stale_hash（private 保留兼容）；
//   - indexed_messages.parse_status：+ needs_review / skipped_listing；
//   - candidate_channels.ref_kind：+ invite。
//
// v4（Phase D / D1）只做追加，把「剧集归属」从资源身份里分出来：
//   - 新表 series：一部剧一季一行，唯一键 (norm_title, season, channel_scope)；
//   - 新表 series_resources：剧 ↔ 资源 + 集号判断（episode_source / guessed / confidence /
//     release_batch_id）。**guessed=1 的集号不得参与业务**，只用于展示排序；
//   - 迁移在事务内对已有 discovered_resources 全量回填，用户不需要手动跑命令。
//
// **旧二进制门禁有两条线**：
//  1. v1 代码硬编码 `INSERT ... (version, applied_at)`，在 v2 起就缺列 → 直接失败；
//  2. v2 代码的 migrate 只做到 v2，且 v3 重建表时把 schema_migrations 记到 version=3，
//     于是 v2 的 Open 会先撞 ErrSchemaTooNew（版本高于其上限 2），不会半懂不懂地读写；
//  3. v3 代码的 migrate 只做到 v3，遇到 v4 库同样先撞 ErrSchemaTooNew（见 migrate 的版本门禁）。
const schemaVersion = 4

// v3 新增的枚举值定义在这里，与上面的 CHECK 同处一份，避免「常量改了、CHECK 没改」的漂移。
// （model.go 的 AccessStatus/ParseStatus 类型不变，这里只补取值。）
const (
	// AccessUnresolvable：链接形态合法但解析不到会话（可重试，与 invalid 区分）。
	AccessUnresolvable AccessStatus = "unresolvable"
	// AccessStaleHash：库内 access_hash 过期（只做诊断标记，绝不作为请求凭据）。
	AccessStaleHash AccessStatus = "stale_hash"

	// ParseNeedsReview：疑似文本清单但证据不足，待人工复核（原 v2 用 pending 顶替）。
	ParseNeedsReview ParseStatus = "needs_review"
	// ParseSkippedListing：文本清单/文本备注（线索在 listing_hints，不生成资源）。
	ParseSkippedListing ParseStatus = "skipped_listing"
)

// ddlV1 是 v1 的全部表与索引。
//
// 五张核心表：source_channels / indexed_messages / discovered_resources /
// resource_sources / crawl_state；schema_migrations 是迁移基础设施。
//
// 设计要点（与 Phase B 需求逐条对应）：
//   - content_key 唯一索引是 **partial**（WHERE content_key <> ”），
//     否则「多条内容身份未知的资源」会因空串互相冲突；
//   - suspect_key 只建**普通索引**，允许同值多行——「疑似重复」是提示，不是合并；
//   - indexed_messages 以 (source_id, message_id) 为主键，同频道同消息重复写只会更新；
//   - resource_sources 以 (resource_id, source_id, message_id) 为主键，
//     一条消息可挂多个资源（相册），一个资源可来自多个来源；
//   - 不加 ON DELETE CASCADE：来源消失只能 alive=0，归档证据永不删行（不变式 I3）。
const ddlV1 = `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER PRIMARY KEY,
    applied_at TEXT NOT NULL
);

-- ① 双来源频道
CREATE TABLE IF NOT EXISTS source_channels (
    id            TEXT PRIMARY KEY,
    kind          TEXT NOT NULL CHECK (kind IN ('joined_channel','search_channel')),
    ref           TEXT NOT NULL DEFAULT '',
    chat_id       INTEGER NOT NULL DEFAULT 0,
    access_hash   INTEGER NOT NULL DEFAULT 0,
    username      TEXT NOT NULL DEFAULT '',
    title         TEXT NOT NULL DEFAULT '',
    chat_kind     TEXT NOT NULL DEFAULT '',
    enabled       INTEGER NOT NULL DEFAULT 1,
    access_status TEXT NOT NULL DEFAULT 'unknown'
                  CHECK (access_status IN ('unknown','readable','join_required','private','invalid')),
    crawl_mode    TEXT NOT NULL DEFAULT 'head',
    crawl_pages   INTEGER NOT NULL DEFAULT 5,
    interval_min  INTEGER NOT NULL DEFAULT 0,
    last_crawl_at TEXT NOT NULL DEFAULT '',
    last_status   TEXT NOT NULL DEFAULT '',
    cursor_top    INTEGER NOT NULL DEFAULT 0,
    cursor_oldest INTEGER NOT NULL DEFAULT 0,
    added_at      TEXT NOT NULL DEFAULT '',
    updated_at    TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS ux_source_kind_ref ON source_channels(kind, ref);
CREATE INDEX IF NOT EXISTS ix_source_chat ON source_channels(chat_id);
CREATE INDEX IF NOT EXISTS ix_source_sched ON source_channels(enabled, last_crawl_at);

-- ② 已采集消息（parse_status 独立于资源状态/下载状态）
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
CREATE INDEX IF NOT EXISTS ix_msg_source_date ON indexed_messages(source_id, date DESC);
CREATE INDEX IF NOT EXISTS ix_msg_doc ON indexed_messages(document_id);
CREATE INDEX IF NOT EXISTS ix_msg_ckey ON indexed_messages(content_key);
CREATE INDEX IF NOT EXISTS ix_msg_chat_msg ON indexed_messages(chat_id, message_id);
CREATE INDEX IF NOT EXISTS ix_msg_parse ON indexed_messages(parse_status, date DESC);

-- ③ 发现的资源（三层身份各自的列分开）
CREATE TABLE IF NOT EXISTS discovered_resources (
    id              TEXT PRIMARY KEY,
    content_key     TEXT NOT NULL DEFAULT '',
    suspect_key     TEXT NOT NULL DEFAULT '',
    episode_key     TEXT NOT NULL DEFAULT '',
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
CREATE UNIQUE INDEX IF NOT EXISTS ux_resource_content ON discovered_resources(content_key)
    WHERE content_key <> '';
CREATE INDEX IF NOT EXISTS ix_resource_suspect ON discovered_resources(suspect_key)
    WHERE suspect_key <> '';
CREATE INDEX IF NOT EXISTS ix_resource_episode ON discovered_resources(episode_key)
    WHERE episode_key <> '';
CREATE INDEX IF NOT EXISTS ix_resource_feed ON discovered_resources(resource_status, last_seen_at DESC);
CREATE INDEX IF NOT EXISTS ix_resource_doc ON discovered_resources(document_id);
CREATE INDEX IF NOT EXISTS ix_resource_title ON discovered_resources(norm_title);

-- ④ 资源 × 来源（证据行，永不因聚合而删除）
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
CREATE INDEX IF NOT EXISTS ix_rs_resource ON resource_sources(resource_id, alive);
CREATE INDEX IF NOT EXISTS ix_rs_source ON resource_sources(source_id, message_id);
CREATE INDEX IF NOT EXISTS ix_rs_chat ON resource_sources(chat_id, message_id);

-- ⑤ 采集进度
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
`

// ddlV3Rebuild 是 v3 的三张表重建（SQLite 改 CHECK 只能「影子表 + INSERT SELECT + 改名」）。
//
// 三条硬约束：
//  1. 列顺序与 DDL 必须与迁移前**逐列一致**，否则 INSERT SELECT 会按位置错位；
//  2. DROP TABLE 会连带删掉该表所有索引，所以索引必须在改名之后重建（见 ddlV3Indexes）；
//  3. 只改 CHECK 枚举，其余约束（NOT NULL / DEFAULT / UNIQUE / PK）一字不动。
const ddlV3Rebuild = `
CREATE TABLE source_channels_v3 (
    id            TEXT PRIMARY KEY,
    kind          TEXT NOT NULL CHECK (kind IN ('joined_channel','search_channel')),
    ref           TEXT NOT NULL DEFAULT '',
    chat_id       INTEGER NOT NULL DEFAULT 0,
    access_hash   INTEGER NOT NULL DEFAULT 0,
    username      TEXT NOT NULL DEFAULT '',
    title         TEXT NOT NULL DEFAULT '',
    chat_kind     TEXT NOT NULL DEFAULT '',
    enabled       INTEGER NOT NULL DEFAULT 1,
    access_status TEXT NOT NULL DEFAULT 'unknown'
                  CHECK (access_status IN ('unknown','readable','join_required',
                                           'unresolvable','stale_hash','invalid','private')),
    crawl_mode    TEXT NOT NULL DEFAULT 'head',
    crawl_pages   INTEGER NOT NULL DEFAULT 5,
    interval_min  INTEGER NOT NULL DEFAULT 0,
    last_crawl_at TEXT NOT NULL DEFAULT '',
    last_status   TEXT NOT NULL DEFAULT '',
    cursor_top    INTEGER NOT NULL DEFAULT 0,
    cursor_oldest INTEGER NOT NULL DEFAULT 0,
    added_at      TEXT NOT NULL DEFAULT '',
    updated_at    TEXT NOT NULL DEFAULT '',
    access_hash_at     TEXT NOT NULL DEFAULT '',
    access_hash_source TEXT NOT NULL DEFAULT '',
    added_by           TEXT NOT NULL DEFAULT '',
    note               TEXT NOT NULL DEFAULT '',
    last_error_kind    TEXT NOT NULL DEFAULT '',
    last_error_at      TEXT NOT NULL DEFAULT '',
    retry_count        INTEGER NOT NULL DEFAULT 0,
    next_retry_at      TEXT NOT NULL DEFAULT ''
);
INSERT INTO source_channels_v3
    (id, kind, ref, chat_id, access_hash, username, title, chat_kind, enabled, access_status,
     crawl_mode, crawl_pages, interval_min, last_crawl_at, last_status, cursor_top, cursor_oldest,
     added_at, updated_at, access_hash_at, access_hash_source, added_by, note,
     last_error_kind, last_error_at, retry_count, next_retry_at)
SELECT id, kind, ref, chat_id, access_hash, username, title, chat_kind, enabled, access_status,
       crawl_mode, crawl_pages, interval_min, last_crawl_at, last_status, cursor_top, cursor_oldest,
       added_at, updated_at, access_hash_at, access_hash_source, added_by, note,
       last_error_kind, last_error_at, retry_count, next_retry_at
  FROM source_channels;
DROP TABLE source_channels;
ALTER TABLE source_channels_v3 RENAME TO source_channels;

CREATE TABLE indexed_messages_v3 (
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
                 CHECK (parse_status IN ('pending','parsed','skipped','failed',
                                         'needs_review','skipped_listing')),
    content_key  TEXT NOT NULL DEFAULT '',
    indexed_at   TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (source_id, message_id)
);
INSERT INTO indexed_messages_v3
    (source_id, chat_id, message_id, date, kind, document_id, size, mime, name, caption,
     grouped_id, duration, width, height, fwd_chat_id, fwd_name, fwd_msg_id, edit_date, deleted,
     parse_status, content_key, indexed_at)
SELECT source_id, chat_id, message_id, date, kind, document_id, size, mime, name, caption,
       grouped_id, duration, width, height, fwd_chat_id, fwd_name, fwd_msg_id, edit_date, deleted,
       parse_status, content_key, indexed_at
  FROM indexed_messages;
DROP TABLE indexed_messages;
ALTER TABLE indexed_messages_v3 RENAME TO indexed_messages;

CREATE TABLE candidate_channels_v3 (
    id                 TEXT PRIMARY KEY,
    ref                TEXT NOT NULL UNIQUE,
    ref_kind           TEXT NOT NULL DEFAULT ''
                       CHECK (ref_kind IN ('','username','private_id','invite')),
    note               TEXT NOT NULL DEFAULT '',
    submitted_by       TEXT NOT NULL DEFAULT 'user',
    chat_id            INTEGER NOT NULL DEFAULT 0,
    access_hash        INTEGER NOT NULL DEFAULT 0,
    access_hash_at     TEXT NOT NULL DEFAULT '',
    access_hash_source TEXT NOT NULL DEFAULT ''
                       CHECK (access_hash_source IN ('','dialogs','resolve_api','api_probe','none')),
    chat_kind          TEXT NOT NULL DEFAULT '',
    access_status      TEXT NOT NULL DEFAULT 'pending'
                       CHECK (access_status IN ('pending','resolved','join_required',
                                                'unresolvable','invalid','stale_hash')),
    last_error_kind    TEXT NOT NULL DEFAULT '',
    last_error_at      TEXT NOT NULL DEFAULT '',
    retry_count        INTEGER NOT NULL DEFAULT 0,
    next_retry_at      TEXT NOT NULL DEFAULT '',
    probe_note         TEXT NOT NULL DEFAULT '',
    created_at         TEXT NOT NULL,
    probed_at          TEXT NOT NULL DEFAULT '',
    confirmed_at       TEXT NOT NULL DEFAULT ''
);
INSERT INTO candidate_channels_v3
    (id, ref, ref_kind, note, submitted_by, chat_id, access_hash, access_hash_at,
     access_hash_source, chat_kind, access_status, last_error_kind, last_error_at,
     retry_count, next_retry_at, probe_note, created_at, probed_at, confirmed_at)
SELECT id, ref, ref_kind, note, submitted_by, chat_id, access_hash, access_hash_at,
       access_hash_source, chat_kind, access_status, last_error_kind, last_error_at,
       retry_count, next_retry_at, probe_note, created_at, probed_at, confirmed_at
  FROM candidate_channels;
DROP TABLE candidate_channels;
ALTER TABLE candidate_channels_v3 RENAME TO candidate_channels;
`

// ddlV3Indexes 重建被 DROP TABLE 带走的索引（v1/v2 建的那些一个不少）。
const ddlV3Indexes = `
CREATE UNIQUE INDEX IF NOT EXISTS ux_source_kind_ref ON source_channels(kind, ref);
CREATE INDEX IF NOT EXISTS ix_source_chat ON source_channels(chat_id);
CREATE INDEX IF NOT EXISTS ix_source_sched ON source_channels(enabled, last_crawl_at);
CREATE INDEX IF NOT EXISTS ix_source_retry ON source_channels(next_retry_at)
    WHERE next_retry_at <> '';

CREATE INDEX IF NOT EXISTS ix_msg_source_date ON indexed_messages(source_id, date DESC);
CREATE INDEX IF NOT EXISTS ix_msg_doc ON indexed_messages(document_id);
CREATE INDEX IF NOT EXISTS ix_msg_ckey ON indexed_messages(content_key);
CREATE INDEX IF NOT EXISTS ix_msg_chat_msg ON indexed_messages(chat_id, message_id);
CREATE INDEX IF NOT EXISTS ix_msg_parse ON indexed_messages(parse_status, date DESC);

CREATE INDEX IF NOT EXISTS ix_cand_status ON candidate_channels(access_status, created_at DESC);
CREATE INDEX IF NOT EXISTS ix_cand_retry ON candidate_channels(next_retry_at)
    WHERE next_retry_at <> '';
`

// ddlV2Tables 是 v2 新增的三张表。
//
//   - candidate_channels：候选池。用户提交、探针验证、勾选确认，确认后才写
//     source_channels；access_hash 只是「最近一次观测到的诊断快照」，
//     不是请求凭据（r3 §0.1 R-4），值可以为 0、可以过期；
//   - listing_hints：文本清单线索。与 discovered_resources **没有任何外键或关联**，
//     只用来做检索线索，绝不能生成真实资源（r3 §3.2-1）；
//   - maintenance_log：审计行。软删 / 改关联 / 物理清理 / 强制重探都要留一行，
//     actor 必填且只能是 human / system（r3 §4.4）。
const ddlV2Tables = `
CREATE TABLE IF NOT EXISTS candidate_channels (
    id                 TEXT PRIMARY KEY,
    ref                TEXT NOT NULL UNIQUE,
    ref_kind           TEXT NOT NULL DEFAULT ''
                       CHECK (ref_kind IN ('','username','private_id')),
    note               TEXT NOT NULL DEFAULT '',
    submitted_by       TEXT NOT NULL DEFAULT 'user',
    chat_id            INTEGER NOT NULL DEFAULT 0,
    access_hash        INTEGER NOT NULL DEFAULT 0,
    access_hash_at     TEXT NOT NULL DEFAULT '',
    access_hash_source TEXT NOT NULL DEFAULT ''
                       CHECK (access_hash_source IN ('','dialogs','resolve_api','api_probe','none')),
    chat_kind          TEXT NOT NULL DEFAULT '',
    access_status      TEXT NOT NULL DEFAULT 'pending'
                       CHECK (access_status IN ('pending','resolved','join_required',
                                                'unresolvable','invalid','stale_hash')),
    last_error_kind    TEXT NOT NULL DEFAULT '',
    last_error_at      TEXT NOT NULL DEFAULT '',
    retry_count        INTEGER NOT NULL DEFAULT 0,
    next_retry_at      TEXT NOT NULL DEFAULT '',
    probe_note         TEXT NOT NULL DEFAULT '',
    created_at         TEXT NOT NULL,
    probed_at          TEXT NOT NULL DEFAULT '',
    confirmed_at       TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS listing_hints (
    source_id  TEXT NOT NULL,
    message_id INTEGER NOT NULL,
    text       TEXT NOT NULL DEFAULT '',
    links_json TEXT NOT NULL DEFAULT '[]',
    names_json TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL,
    PRIMARY KEY (source_id, message_id)
);

CREATE TABLE IF NOT EXISTS maintenance_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    op          TEXT NOT NULL,
    target      TEXT NOT NULL DEFAULT '',
    detail_json TEXT NOT NULL DEFAULT '{}',
    actor       TEXT NOT NULL CHECK (actor IN ('human','system')),
    actor_ref   TEXT NOT NULL DEFAULT '',
    task_id     TEXT NOT NULL DEFAULT '',
    at          TEXT NOT NULL
);
`

// ddlV2SchemaMigrations 把迁移表在**同一事务内**重建：applied_at → migrated_at，
// 并追加 note。旧二进制（v1）的迁移语句会因为缺列而失败，这是设计的门禁点。
const ddlV2SchemaMigrations = `
CREATE TABLE IF NOT EXISTS schema_migrations_v2 (
    version    INTEGER PRIMARY KEY,
    migrated_at TEXT NOT NULL,
    note       TEXT NOT NULL DEFAULT ''
);
INSERT INTO schema_migrations_v2 (version, migrated_at, note)
    SELECT version, applied_at, '' FROM schema_migrations;
DROP TABLE schema_migrations;
ALTER TABLE schema_migrations_v2 RENAME TO schema_migrations;
`

// ddlV2Indexes 放在 v2 迁移的**最后一步**：前面的表 / 列 / 迁移表重建都已完成，
// 一旦这里失败，整个事务回滚可以把已经做过的 DDL 一起撤销（SQLite 的 DDL 是事务性的）。
const ddlV2Indexes = `
CREATE INDEX IF NOT EXISTS ix_cand_status ON candidate_channels(access_status, created_at DESC);
CREATE INDEX IF NOT EXISTS ix_cand_retry ON candidate_channels(next_retry_at)
    WHERE next_retry_at <> '';
CREATE INDEX IF NOT EXISTS ix_listing_source ON listing_hints(source_id, message_id DESC);
CREATE INDEX IF NOT EXISTS ix_maint_op_at ON maintenance_log(op, at);
CREATE INDEX IF NOT EXISTS ix_source_retry ON source_channels(next_retry_at)
    WHERE next_retry_at <> '';
`

// v2SourceColumns 是 source_channels 在 v2 追加的 8 列。
// SQLite 的 ALTER TABLE 没有 IF NOT EXISTS，逐列存在性检查后再加（见 migrate.go）。
var v2SourceColumns = []struct{ Name, DDL string }{
	{"access_hash_at", "TEXT NOT NULL DEFAULT ''"},
	{"access_hash_source", "TEXT NOT NULL DEFAULT ''"},
	{"added_by", "TEXT NOT NULL DEFAULT ''"},
	{"note", "TEXT NOT NULL DEFAULT ''"},
	{"last_error_kind", "TEXT NOT NULL DEFAULT ''"},
	{"last_error_at", "TEXT NOT NULL DEFAULT ''"},
	{"retry_count", "INTEGER NOT NULL DEFAULT 0"},
	{"next_retry_at", "TEXT NOT NULL DEFAULT ''"},
}

// ddlV4Tables 是 v4 新增的两张表（D1 数据层）。
//
//   - series：一部剧一季一行。unique(norm_title, season, channel_scope) 是「季单独成条」的
//     落地方式（S01 与 S02 是两行）；channel_scope 本期恒为 ”（全频道合并统计），字段留着
//     给将来按频道隔离剧集；
//     episode_count 只数**真实集号**（guessed=0），它是业务口径「这部剧有几集」。
//   - series_resources：剧 ↔ 资源 + 集号判断。episode_source 限定五个取值，” 表示没有集号；
//     guessed=1 表示这是同段连续编号出来的**推测**号，追更 / 自动合并 / 下载去重一律不得读它；
//     release_batch_id 标识「被真实集号锚点切开的连续段」（见 series.go 的 ReleaseBatchID）；
//     ON DELETE CASCADE：剧被删时它的归属行一起走（资源行本身不受影响）。
const ddlV4Tables = `
CREATE TABLE IF NOT EXISTS series (
    id             INTEGER PRIMARY KEY,
    norm_title     TEXT NOT NULL,
    title          TEXT NOT NULL,
    season         INTEGER NOT NULL DEFAULT 0,
    channel_scope  TEXT NOT NULL DEFAULT '',
    resource_count INTEGER NOT NULL DEFAULT 0,
    episode_count  INTEGER NOT NULL DEFAULT 0,
    first_seen_at  TEXT NOT NULL DEFAULT '',
    last_seen_at   TEXT NOT NULL DEFAULT '',
    updated_at     TEXT NOT NULL DEFAULT '',
    UNIQUE(norm_title, season, channel_scope)
);

CREATE TABLE IF NOT EXISTS series_resources (
    series_id        INTEGER NOT NULL,
    resource_id      TEXT NOT NULL,
    episode_number   INTEGER NOT NULL DEFAULT 0,
    episode_source   TEXT NOT NULL DEFAULT ''
                     CHECK(episode_source IN ('','caption','filename','context','sequence_guess')),
    guessed          INTEGER NOT NULL DEFAULT 0,
    confidence       REAL NOT NULL DEFAULT 0,
    release_batch_id TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(series_id, resource_id),
    FOREIGN KEY(series_id) REFERENCES series(id) ON DELETE CASCADE
);
`

// ddlV4Indexes 是 v4 的索引。
//
// idx_sources_document 单独处理：v3 及更早的库可能已经建过同义索引（v1 里叫
// ix_resource_doc），重复建会报错，所以那一条由 migrateV4 先查 sqlite_master 再建。
const ddlV4Indexes = `
CREATE INDEX IF NOT EXISTS idx_series_norm ON series(norm_title, season);
CREATE INDEX IF NOT EXISTS idx_series_last ON series(last_seen_at);
CREATE INDEX IF NOT EXISTS idx_sr_series ON series_resources(series_id, episode_number);
CREATE INDEX IF NOT EXISTS idx_sr_resource ON series_resources(resource_id);
CREATE INDEX IF NOT EXISTS idx_resources_kind_status ON discovered_resources(kind, parse_status);
CREATE INDEX IF NOT EXISTS idx_sources_chat_message ON resource_sources(chat_id, message_id);
`

// ddlV4SourcesDocumentIndex 是「discovered_resources.document_id」的索引，按需建。
const ddlV4SourcesDocumentIndex = `CREATE INDEX IF NOT EXISTS idx_sources_document ON discovered_resources(document_id)`

// SchemaVersion 返回当前库结构版本（供诊断输出）。
func SchemaVersion(ctx context.Context, db *sql.DB) (int, error) {
	var v sql.NullInt64
	err := db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&v)
	if err != nil {
		return 0, err
	}
	if !v.Valid {
		return 0, nil
	}
	return int(v.Int64), nil
}
