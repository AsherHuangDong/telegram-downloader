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
// 最后一条同时承担「旧二进制门禁」：v1 代码的迁移语句硬编码了
// `INSERT ... (version, applied_at)`，列名不存在会让 v1 的 Open 直接失败，
// 而不是静默地在 v2 库里读写。这是唯一能在「已经编译好的旧二进制」上生效的方向。
const schemaVersion = 2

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
