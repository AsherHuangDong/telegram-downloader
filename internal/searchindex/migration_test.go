package searchindex

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// v1DDL 是 v1 二进制会执行的那一段 DDL（与 schema.go 的 ddlV1 同源）。
// 测试里用它单独造一个「老库」，这样迁移测试不依赖 Open 的自动迁移。
const v1SchemaMigrationsInsert = `INSERT OR IGNORE INTO schema_migrations (version, applied_at) VALUES (1, '2026-12-30T00:00:00Z')`

// newRawDB 以 WAL + busy_timeout 打开一个裸连接（测试专用，绕开 Store）。
func newRawDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	dsn := "file:" + filepath.ToSlash(path) + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("raw open: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// makeV1DB 造一个带数据的 v1 库，返回路径。
//
// 数据覆盖五张表的「关键字段」，供迁移前后逐字段对照。
func makeV1DB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "search_index.db")
	db := newRawDB(t, path)
	ctx := context.Background()

	if _, err := db.ExecContext(ctx, ddlV1); err != nil {
		t.Fatalf("apply v1 ddl: %v", err)
	}
	if _, err := db.ExecContext(ctx, v1SchemaMigrationsInsert); err != nil {
		t.Fatalf("record v1: %v", err)
	}

	stmts := []struct {
		q    string
		args []any
	}{
		{`INSERT INTO source_channels (id, kind, ref, chat_id, access_hash, username, title, chat_kind,
            enabled, access_status, crawl_mode, crawl_pages, cursor_top, cursor_oldest, added_at, updated_at)
          VALUES ('joined:111','joined_channel','t.me/demo',111, 987654321,'demo','演示频道','broadcast',
            1,'readable','head',5, 500, 10, '2026-12-30T00:00:00Z','2026-12-30T00:00:00Z')`, nil},
		{`INSERT INTO indexed_messages (source_id, chat_id, message_id, date, kind, document_id, size, mime, name,
            caption, parse_status, content_key, indexed_at)
          VALUES ('joined:111',111,500,1767000500,'video',42,1048576,'video/mp4','第1集.mp4','第1集',
            'parsed','doc:42','2026-12-30T00:00:00Z')`, nil},
		{`INSERT INTO indexed_messages (source_id, chat_id, message_id, date, kind, document_id, size, mime, name,
            caption, parse_status, content_key, indexed_at)
          VALUES ('joined:111',111,499,1767000499,'text',0,0,'','','一条纯文本清单 [00:10] t.me/x',
            'pending','','2026-12-30T00:00:00Z')`, nil},
		{`INSERT INTO discovered_resources (id, content_key, suspect_key, episode_key, title, norm_title,
            season, episode, quality, kind, size, mime, document_id, source_count, parse_status,
            resource_status, download_status, first_seen_at, last_seen_at)
          VALUES ('res:doc:42','doc:42','nm:abc','demo#S1E1','第1集','demo',1,1,'1080p','video',1048576,
            'video/mp4',42,1,'parsed','discovered','none','2026-12-30T00:00:00Z','2026-12-30T00:00:00Z')`, nil},
		{`INSERT INTO resource_sources (resource_id, source_id, chat_id, message_id, document_id, size, name,
            caption, link, seen_at, alive)
          VALUES ('res:doc:42','joined:111',111,500,42,1048576,'第1集.mp4','第1集','t.me/demo/500',
            '2026-12-30T00:00:00Z',1)`, nil},
		{`INSERT INTO crawl_state (source_id, phase, next_offset, scanned, parsed, resources, started_at, updated_at, note)
          VALUES ('joined:111','paused',500,100,80,40,'2026-12-30T00:00:00Z','2026-12-30T01:00:00Z','')`, nil},
	}
	for _, s := range stmts {
		if _, err := db.ExecContext(ctx, s.q, s.args...); err != nil {
			t.Fatalf("seed v1 (%s): %v", strings.Fields(s.q)[0], err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close v1 db: %v", err)
	}
	return path
}

func tableNames(t *testing.T, db *sql.DB) map[string]bool {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		got[n] = true
	}
	return got
}

func indexNames(t *testing.T, db *sql.DB) map[string]bool {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `SELECT name FROM sqlite_master WHERE type='index'`)
	if err != nil {
		t.Fatalf("list indexes: %v", err)
	}
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scan index name: %v", err)
		}
		got[n] = true
	}
	return got
}

func columnsOf(t *testing.T, db *sql.DB, table string) map[string]bool {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `PRAGMA table_info(`+table+`)`)
	if err != nil {
		t.Fatalf("table_info %s: %v", table, err)
	}
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var (
			cid, notNull, pk int
			name, ctype      string
			dflt             sql.NullString
		)
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("scan column: %v", err)
		}
		got[name] = true
	}
	return got
}

// C1-1 迁移：v1 → v3 成功（一次跨两代），数据逐字段保留，v3 结构齐全。
func TestMigrateV1ToV3PreservesData(t *testing.T) {
	ctx := context.Background()
	path := makeV1DB(t)

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open v1 db: %v", err)
	}
	defer s.Close()

	if v := mustVersion(t, ctx, s); v != 3 {
		t.Fatalf("schema version = %d, want 3", v)
	}
	if s.MigrationBackup() == "" {
		t.Fatalf("v1 -> v3 迁移必须产生迁移前备份")
	}

	// 迁移前备份存在、能独立打开、且仍是 v1；文件名用 pre-v3 前缀（按目标版本命名）。
	backup := s.MigrationBackup()
	if !strings.Contains(filepath.Base(backup), PreV3BackupPrefix) {
		t.Fatalf("备份文件名应带 %s 前缀，实际 %s", PreV3BackupPrefix, filepath.Base(backup))
	}
	if _, err := os.Stat(backup); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	if err := VerifyFile(ctx, backup); err != nil {
		t.Fatalf("backup verify: %v", err)
	}
	bdb := newRawDB(t, backup)
	if v, err := SchemaVersion(ctx, bdb); err != nil || v != 1 {
		t.Fatalf("backup version = %d err=%v, want 1", v, err)
	}

	// 关键字段逐项对照（不只看行数）。
	var (
		accessHash, cursorTop, cursorOldest int64
		title, accessStatus, username       string
	)
	if err := s.DB().QueryRowContext(ctx, `SELECT access_hash, cursor_top, cursor_oldest, title, access_status, username
        FROM source_channels WHERE id='joined:111'`).
		Scan(&accessHash, &cursorTop, &cursorOldest, &title, &accessStatus, &username); err != nil {
		t.Fatalf("source row: %v", err)
	}
	if accessHash != 987654321 || cursorTop != 500 || cursorOldest != 10 ||
		title != "演示频道" || accessStatus != "readable" || username != "demo" {
		t.Fatalf("source row 迁移后不一致: hash=%d top=%d oldest=%d title=%q status=%q user=%q",
			accessHash, cursorTop, cursorOldest, title, accessStatus, username)
	}

	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if st.Messages != 2 || st.Resources != 1 {
		t.Fatalf("stats after migrate = %+v, want messages=2 resources=1", st)
	}
	if n, err := s.CountResourceSources(ctx); err != nil || n != 1 {
		t.Fatalf("resource sources = %d err=%v, want 1", n, err)
	}
	cs, ok, err := s.LoadCrawlState(ctx, "joined:111")
	if err != nil || !ok || cs.NextOffset != 500 || cs.Phase != "paused" {
		t.Fatalf("crawl_state = %+v ok=%v err=%v", cs, ok, err)
	}

	// v2 追加的 8 列 + 3 张新表 + 索引。
	cols := columnsOf(t, s.DB(), "source_channels")
	for _, c := range []string{"access_hash_at", "access_hash_source", "added_by", "note",
		"last_error_kind", "last_error_at", "retry_count", "next_retry_at"} {
		if !cols[c] {
			t.Fatalf("source_channels 缺少 v2 列 %s", c)
		}
	}
	tables := tableNames(t, s.DB())
	for _, tn := range []string{"candidate_channels", "listing_hints", "maintenance_log"} {
		if !tables[tn] {
			t.Fatalf("缺少 v2 表 %s", tn)
		}
	}
	idx := indexNames(t, s.DB())
	for _, name := range []string{"ix_cand_status", "ix_cand_retry", "ix_listing_source",
		"ix_maint_op_at", "ix_source_retry", "ux_source_kind_ref", "ux_resource_content"} {
		if !idx[name] {
			t.Fatalf("缺少索引 %s", name)
		}
	}

	// 迁移表已重建：applied_at 消失、migrated_at 出现、两行版本都在。
	mcols := columnsOf(t, s.DB(), "schema_migrations")
	if mcols["applied_at"] {
		t.Fatalf("schema_migrations 仍是 applied_at 形状")
	}
	if !mcols["migrated_at"] || !mcols["note"] {
		t.Fatalf("schema_migrations 缺少 migrated_at/note: %v", mcols)
	}
	var versions int
	if err := s.DB().QueryRowContext(ctx, `SELECT COUNT(1) FROM schema_migrations`).Scan(&versions); err != nil {
		t.Fatalf("count versions: %v", err)
	}
	if versions != 3 {
		t.Fatalf("版本行 = %d, want 3（v1 + v2 + v3）", versions)
	}

	if err := s.Verify(ctx); err != nil {
		t.Fatalf("integrity_check: %v", err)
	}
	assertNoForeignKeyViolation(t, s.DB())
}

// C1-2 幂等：第二次 Open 不再迁移、不再生成备份，版本与数据不变。
func TestMigrateV3IsIdempotent(t *testing.T) {
	ctx := context.Background()
	path := makeV1DB(t)

	s1, err := Open(path)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	first := s1.MigrationBackup()
	st1, _ := s1.Stats(ctx)
	_ = s1.Close()

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer s2.Close()
	if v := mustVersion(t, ctx, s2); v != 3 {
		t.Fatalf("version after reopen = %d, want 3", v)
	}
	if s2.MigrationBackup() != "" {
		t.Fatalf("已是 v3 的库不应再生成迁移前备份，got %q", s2.MigrationBackup())
	}
	st2, _ := s2.Stats(ctx)
	if st1.SchemaVersion != st2.SchemaVersion || st1.Messages != st2.Messages ||
		st1.Resources != st2.Resources || st1.ResourceSources != st2.ResourceSources ||
		st1.Sources != st2.Sources {
		t.Fatalf("重开 stats 变化: %+v -> %+v", st1, st2)
	}
	if _, err := os.Stat(first); err != nil {
		t.Fatalf("first backup vanished: %v", err)
	}
}

// C1-3 回滚：迁移中途失败 → 库整体回到 v1（DDL 也被撤销），数据完好。
//
// 失败注入不靠测试钩子：预先放一张形状不对的 maintenance_log，
// 让 v2 迁移在**最后一步**建索引时失败，从而证明前面的建表 / 加列 / 迁移表重建
// 都能被同一事务回滚。
func TestMigrateV2RollsBackOnFailure(t *testing.T) {
	ctx := context.Background()
	path := makeV1DB(t)

	db := newRawDB(t, path)
	if _, err := db.ExecContext(ctx, `CREATE TABLE maintenance_log (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("inject conflicting table: %v", err)
	}
	_ = db.Close()

	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat before: %v", err)
	}

	s, err := Open(path)
	if err == nil {
		_ = s.Close()
		t.Fatalf("迁移应当失败（maintenance_log 形状冲突），但它成功了")
	}
	if !strings.Contains(err.Error(), "ix_maint_op_at") && !strings.Contains(err.Error(), "no such column") {
		t.Fatalf("失败信息不符合预期: %v", err)
	}

	// 迁移前的备份仍然生成了（这是回退依据，失败也要留）。
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	backups := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), PreV3BackupPrefix) {
			backups++
		}
	}
	if backups != 1 {
		t.Fatalf("迁移失败也应有 1 份迁移前备份，实际 %d", backups)
	}

	// 现场检查：仍是 v1，DDL 已整体回滚。
	chk := newRawDB(t, path)
	if v, err := SchemaVersion(ctx, chk); err != nil || v != 1 {
		t.Fatalf("回滚后版本 = %d err=%v, want 1", v, err)
	}
	mcols := columnsOf(t, chk, "schema_migrations")
	if !mcols["applied_at"] || mcols["migrated_at"] {
		t.Fatalf("迁移表未回滚: %v", mcols)
	}
	cols := columnsOf(t, chk, "source_channels")
	if cols["access_hash_at"] {
		t.Fatalf("source_channels 的新列没有回滚")
	}
	tables := tableNames(t, chk)
	if tables["candidate_channels"] || tables["listing_hints"] {
		t.Fatalf("新表没有回滚: candidate=%v listing=%v", tables["candidate_channels"], tables["listing_hints"])
	}
	if idx := indexNames(t, chk); idx["ix_cand_status"] {
		t.Fatalf("新索引没有回滚")
	}
	var (
		messages, resources, sources, states int
	)
	_ = chk.QueryRowContext(ctx, `SELECT COUNT(1) FROM indexed_messages`).Scan(&messages)
	_ = chk.QueryRowContext(ctx, `SELECT COUNT(1) FROM discovered_resources`).Scan(&resources)
	_ = chk.QueryRowContext(ctx, `SELECT COUNT(1) FROM resource_sources`).Scan(&sources)
	_ = chk.QueryRowContext(ctx, `SELECT COUNT(1) FROM crawl_state`).Scan(&states)
	if messages != 2 || resources != 1 || sources != 1 || states != 1 {
		t.Fatalf("回滚后数据不完整: msg=%d res=%d src=%d state=%d", messages, resources, sources, states)
	}
	var hash int64
	_ = chk.QueryRowContext(ctx, `SELECT access_hash FROM source_channels WHERE id='joined:111'`).Scan(&hash)
	if hash != 987654321 {
		t.Fatalf("回滚后 access_hash = %d", hash)
	}
	var out string
	if err := chk.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&out); err != nil || !strings.EqualFold(out, "ok") {
		t.Fatalf("回滚后 integrity_check = %q err=%v", out, err)
	}
	if after, err := os.Stat(path); err == nil && after.Size() == 0 {
		t.Fatalf("库文件被清空（before=%d）", before.Size())
	}
}

// C1-4 旧二进制门禁（第一代）：v1 的迁移语句在 v3 库上必须失败，而不是静默成功。
//
// v1 硬编码 `INSERT ... (version, applied_at)`，而 v2 起该列已改名 migrated_at；
// 库升到 v3 后这条门禁依然成立（列名不存在是结构性的，与版本号无关）。
func TestV1MigrateStatementFailsOnV3(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	// 完整复制 v1 二进制的迁移动作：先跑 v1 DDL（IF NOT EXISTS 全部跳过），再记 v1 版本行。
	if _, err := s.DB().ExecContext(ctx, ddlV1); err != nil {
		t.Fatalf("v1 ddl 在 v3 库上不应报错（IF NOT EXISTS）: %v", err)
	}
	_, err := s.DB().ExecContext(ctx, v1SchemaMigrationsInsert)
	if err == nil {
		t.Fatalf("v1 的 INSERT ...(version, applied_at) 在 v3 库上必须失败")
	}
	if !strings.Contains(err.Error(), "applied_at") {
		t.Fatalf("失败原因应指向 applied_at: %v", err)
	}
	t.Logf("v1 迁移语句在 v3 库上的实际错误: %v", err)

	// 库结构没被这次失败改动。
	if v := mustVersion(t, ctx, s); v != 3 {
		t.Fatalf("version = %d, want 3", v)
	}
}

// C1-5 未来版本拒绝：库版本高于程序上限时 Open 失败且不写任何东西。
func TestOpenRefusesNewerSchema(t *testing.T) {
	ctx := context.Background()
	s, path := openTemp(t)
	if _, err := s.DB().ExecContext(ctx,
		`INSERT OR REPLACE INTO schema_migrations (version, migrated_at, note) VALUES (99, '2099-01-01T00:00:00Z', 'future')`); err != nil {
		t.Fatalf("seed future version: %v", err)
	}
	before := tableNames(t, s.DB())
	_ = s.Close()

	_, err := Open(path)
	if !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("Open 应返回 ErrSchemaTooNew，got %v", err)
	}

	chk := newRawDB(t, path)
	if v, err := SchemaVersion(ctx, chk); err != nil || v != 99 {
		t.Fatalf("拒绝后版本应保持 99，got %d err=%v", v, err)
	}
	after := tableNames(t, chk)
	if len(before) != len(after) {
		t.Fatalf("拒绝路径不应改动库结构: before=%d after=%d", len(before), len(after))
	}
	for name := range before {
		if !after[name] {
			t.Fatalf("拒绝路径删除了表 %s", name)
		}
	}
}

// C1-6 + R6 v3 结构与约束：列默认值、CHECK 枚举（三类新枚举）、唯一键、部分索引。
func TestV3SchemaShapeAndConstraints(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	db := s.DB()

	// source_channels 新列默认值。
	if _, _, err := s.UpsertSource(ctx, SourceChannel{
		Kind: SourceJoined, Ref: "t.me/shape", ChatID: 222, Username: "shape",
		Title: "形状测试", AccessStatus: AccessReadable, Enabled: true,
	}); err != nil {
		t.Fatalf("upsert source: %v", err)
	}
	var (
		retry     int
		nextRetry string
		hashSrc   string
		addedBy   string
	)
	if err := db.QueryRowContext(ctx, `SELECT retry_count, next_retry_at, access_hash_source, added_by
        FROM source_channels WHERE chat_id=222`).Scan(&retry, &nextRetry, &hashSrc, &addedBy); err != nil {
		t.Fatalf("read new cols: %v", err)
	}
	if retry != 0 || nextRetry != "" || hashSrc != "" || addedBy != "" {
		t.Fatalf("新列默认值 = retry:%d next:%q src:%q by:%q，want 0/''/''/''", retry, nextRetry, hashSrc, addedBy)
	}

	// candidate_channels：唯一 ref、状态枚举、默认 pending。
	if _, err := db.ExecContext(ctx, `INSERT INTO candidate_channels (id, ref, ref_kind, created_at)
        VALUES ('cand:1','t.me/a','username','2026-12-31T00:00:00Z')`); err != nil {
		t.Fatalf("insert candidate: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO candidate_channels (id, ref, ref_kind, created_at)
        VALUES ('cand:2','t.me/a','username','2026-12-31T00:00:00Z')`); err == nil {
		t.Fatalf("重复 ref 必须被 UNIQUE 拒绝")
	}
	// ref_kind=invite 自 v3 起**允许**（R6-1.3：候选池要能记录「这是个邀请链接」这一事实，
	// 拒绝发生在 CLI 的 add/confirm 层，不在库层；R5 之前这条断言是反的）。
	if _, err := db.ExecContext(ctx, `INSERT INTO candidate_channels (id, ref, ref_kind, access_status, created_at)
        VALUES ('cand:3','t.me/+AbCdEf','invite','pending','2026-12-31T00:00:00Z')`); err != nil {
		t.Fatalf("ref_kind=invite 在 v3 必须被接受: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO candidate_channels (id, ref, ref_kind, created_at)
        VALUES ('cand:5','t.me/c/1','weird_kind','2026-12-31T00:00:00Z')`); err == nil {
		t.Fatalf("非法 ref_kind 仍必须被 CHECK 拒绝")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO candidate_channels (id, ref, access_status, created_at)
        VALUES ('cand:4','t.me/c','weird','2026-12-31T00:00:00Z')`); err == nil {
		t.Fatalf("非法 access_status 必须被 CHECK 拒绝")
	}
	var status string
	if err := db.QueryRowContext(ctx, `SELECT access_status FROM candidate_channels WHERE id='cand:1'`).Scan(&status); err != nil {
		t.Fatalf("read candidate: %v", err)
	}
	if status != "pending" {
		t.Fatalf("候选默认状态 = %q, want pending", status)
	}

	// maintenance_log：actor 枚举必填，op 无枚举限制但必须有值。
	if _, err := db.ExecContext(ctx, `INSERT INTO maintenance_log (op, actor, at) VALUES ('soft_delete','robot','x')`); err == nil {
		t.Fatalf("actor=robot 必须被 CHECK 拒绝")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO maintenance_log (op, actor, at) VALUES ('soft_delete','system','2026-12-31T00:00:00Z')`); err != nil {
		t.Fatalf("actor=system 应允许: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO maintenance_log (op, actor, at) VALUES ('prune','human','2026-12-31T00:00:00Z')`); err != nil {
		t.Fatalf("actor=human 应允许: %v", err)
	}

	// listing_hints：主键 (source_id, message_id)，且与资源表之间没有外键。
	if _, err := db.ExecContext(ctx, `INSERT INTO listing_hints (source_id, message_id, text, created_at)
        VALUES ('joined:111', 10, '[00:10] t.me/x', '2026-12-31T00:00:00Z')`); err != nil {
		t.Fatalf("insert listing hint: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO listing_hints (source_id, message_id, text, created_at)
        VALUES ('joined:111', 10, '重复', '2026-12-31T00:00:00Z')`); err == nil {
		t.Fatalf("listing_hints 主键必须拒绝重复 (source_id,message_id)")
	}
	if fks := foreignKeysOf(t, db); len(fks) != 0 {
		t.Fatalf("r3 要求表间不建外键，实际: %v", fks)
	}

	// R6-1.1 / R6-1.2：三类新枚举必须真的能写进去（R5 的硬伤就是被 CHECK 挡掉）。
	for _, st := range []string{"unresolvable", "stale_hash", "private", "unknown",
		"readable", "join_required", "invalid"} {
		if _, err := db.ExecContext(ctx,
			`UPDATE source_channels SET access_status = ? WHERE chat_id = 222`, st); err != nil {
			t.Fatalf("access_status=%q 在 v3 必须被接受: %v", st, err)
		}
	}
	if _, err := db.ExecContext(ctx,
		`UPDATE source_channels SET access_status = 'bogus' WHERE chat_id = 222`); err == nil {
		t.Fatalf("非法 access_status 仍必须被 CHECK 拒绝")
	}

	for i, ps := range []string{"pending", "parsed", "skipped", "failed", "needs_review", "skipped_listing"} {
		if _, err := db.ExecContext(ctx, `
INSERT INTO indexed_messages (source_id, chat_id, message_id, parse_status) VALUES (?, ?, ?, ?)`,
			"shape", 222, 900+i, ps); err != nil {
			t.Fatalf("parse_status=%q 在 v3 必须被接受: %v", ps, err)
		}
	}
	if _, err := db.ExecContext(ctx, `
INSERT INTO indexed_messages (source_id, chat_id, message_id, parse_status) VALUES ('shape',222,999,'bogus')`); err == nil {
		t.Fatalf("非法 parse_status 仍必须被 CHECK 拒绝")
	}

	if n, err := s.CountResources(ctx); err != nil || n != 0 {
		t.Fatalf("新库里资源数 = %d err=%v, want 0", n, err)
	}
	if err := s.Verify(ctx); err != nil {
		t.Fatalf("integrity_check: %v", err)
	}
	assertNoForeignKeyViolation(t, db)
}

// makeV2DB 造一个带数据的 v2 库（v1 DDL + v2 追加一步不落），返回路径。
//
// 数据里刻意保留 v2 时代的两类老 parse_status（pending / skipped），
// 用来验证 v3 重建表时**旧行一个不丢、老值仍然合法**。
func makeV2DB(t *testing.T) string {
	t.Helper()
	path := makeV1DB(t)
	ctx := context.Background()
	db := newRawDB(t, path)

	if _, err := db.ExecContext(ctx, ddlV2Tables); err != nil {
		t.Fatalf("apply v2 tables: %v", err)
	}
	for _, col := range v2SourceColumns {
		if _, err := db.ExecContext(ctx,
			`ALTER TABLE source_channels ADD COLUMN `+col.Name+` `+col.DDL); err != nil {
			t.Fatalf("alter add %s: %v", col.Name, err)
		}
	}
	if _, err := db.ExecContext(ctx, ddlV2SchemaMigrations); err != nil {
		t.Fatalf("rebuild schema_migrations: %v", err)
	}
	if _, err := db.ExecContext(ctx, ddlV2Indexes); err != nil {
		t.Fatalf("v2 indexes: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations (version, migrated_at, note) VALUES (2, '2026-12-30T00:00:00Z', 'v2')`); err != nil {
		t.Fatalf("record v2: %v", err)
	}

	stmts := []string{
		`INSERT INTO candidate_channels (id, ref, ref_kind, created_at)
		 VALUES ('cand:v2','t.me/v2demo','username','2026-12-30T00:00:00Z')`,
		`INSERT INTO candidate_channels (id, ref, ref_kind, created_at)
		 VALUES ('cand:v2p','t.me/c/1234567890/1','private_id','2026-12-30T00:00:00Z')`,
		`INSERT INTO indexed_messages (source_id, chat_id, message_id, parse_status)
		 VALUES ('joined:111',111,498,'skipped')`,
		`INSERT INTO listing_hints (source_id, message_id, text, created_at)
		 VALUES ('joined:111',499,'[00:10] t.me/x','2026-12-30T00:00:00Z')`,
		`UPDATE source_channels SET retry_count = 2, next_retry_at = '2026-12-30T02:00:00Z',
		        last_error_kind = 'unresolvable', access_status = 'unknown' WHERE id = 'joined:111'`,
	}
	for _, q := range stmts {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed v2: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close v2 db: %v", err)
	}
	return path
}

// tableCounts 数几张关键表的行数（迁移前后逐表对账）。
func tableCounts(t *testing.T, db *sql.DB) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, tb := range []string{"source_channels", "indexed_messages", "discovered_resources",
		"resource_sources", "crawl_state", "candidate_channels", "listing_hints", "maintenance_log"} {
		var n int
		if err := db.QueryRowContext(context.Background(), `SELECT COUNT(1) FROM `+tb).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", tb, err)
		}
		out[tb] = n
	}
	return out
}

// R6-1 v2 → v3：三张表重建，行数逐表一致、老值仍合法、新枚举可写、索引全部回来。
func TestMigrateV2ToV3PreservesRows(t *testing.T) {
	ctx := context.Background()
	path := makeV2DB(t)

	pre := newRawDB(t, path)
	if v, err := SchemaVersion(ctx, pre); err != nil || v != 2 {
		t.Fatalf("造出来的库版本 = %d err=%v, want 2", v, err)
	}
	before := tableCounts(t, pre)
	beforeIdx := indexNames(t, pre)
	_ = pre.Close()
	t.Logf("v3 迁移前行数: %v", before)

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open v2 db: %v", err)
	}
	defer s.Close()

	if v := mustVersion(t, ctx, s); v != 3 {
		t.Fatalf("version = %d, want 3", v)
	}
	backup := s.MigrationBackup()
	if !strings.Contains(filepath.Base(backup), PreV3BackupPrefix) {
		t.Fatalf("v2 -> v3 必须留 pre-v3 备份，实际 %q", backup)
	}
	bdb := newRawDB(t, backup)
	if v, err := SchemaVersion(ctx, bdb); err != nil || v != 2 {
		t.Fatalf("备份版本 = %d err=%v, want 2", v, err)
	}

	after := tableCounts(t, s.DB())
	t.Logf("v3 迁移后行数: %v", after)
	for tb, n := range before {
		if after[tb] != n {
			t.Fatalf("表 %s 行数变化: %d -> %d", tb, n, after[tb])
		}
	}
	for name := range beforeIdx {
		if strings.HasPrefix(name, "sqlite_") {
			continue
		}
		if !indexNames(t, s.DB())[name] {
			t.Fatalf("重建表后索引 %s 丢了", name)
		}
	}

	// 老值仍然合法（不因重建被改写成别的值）。
	var oldStatus, oldParse string
	if err := s.DB().QueryRowContext(ctx,
		`SELECT parse_status FROM indexed_messages WHERE source_id='joined:111' AND message_id=498`).Scan(&oldParse); err != nil {
		t.Fatalf("读老 parse_status: %v", err)
	}
	if oldParse != "skipped" {
		t.Fatalf("老 parse_status = %q, want skipped（重建不许改值）", oldParse)
	}
	if err := s.DB().QueryRowContext(ctx,
		`SELECT access_status FROM source_channels WHERE id='joined:111'`).Scan(&oldStatus); err != nil {
		t.Fatalf("读老 access_status: %v", err)
	}
	if oldStatus != "unknown" {
		t.Fatalf("老 access_status = %q, want unknown", oldStatus)
	}

	// 新枚举确实可写（R6-1.1 / R6-1.2 / R6-1.3）。
	if _, err := s.DB().ExecContext(ctx,
		`UPDATE source_channels SET access_status='unresolvable' WHERE id='joined:111'`); err != nil {
		t.Fatalf("v3 后 access_status=unresolvable 必须可写: %v", err)
	}
	if _, err := s.DB().ExecContext(ctx,
		`UPDATE indexed_messages SET parse_status='needs_review' WHERE source_id='joined:111' AND message_id=498`); err != nil {
		t.Fatalf("v3 后 parse_status=needs_review 必须可写: %v", err)
	}
	if _, err := s.DB().ExecContext(ctx,
		`UPDATE candidate_channels SET ref_kind='invite' WHERE id='cand:v2'`); err != nil {
		t.Fatalf("v3 后 ref_kind=invite 必须可写: %v", err)
	}

	if err := s.Verify(ctx); err != nil {
		t.Fatalf("integrity_check: %v", err)
	}
	assertNoForeignKeyViolation(t, s.DB())
}

// v2MaxVersion 是 v2 二进制能理解的最高库结构版本（历史常量，只在测试里复刻用）。
const v2MaxVersion = 2

// openAsV2 逐字复刻 v2 二进制的 Open 门禁：读版本 → 版本高于 2 就 ErrSchemaTooNew。
//
// 我们没法在测试里跑真 v2 二进制，但 v2 的拒绝**完全**由这一条门禁决定
// （它不会、也不可能去理解 v3 的表结构），所以把这段逻辑抄过来测它就是测真门禁。
func openAsV2(t *testing.T, path string) error {
	t.Helper()
	ctx := context.Background()
	db := newRawDB(t, path)
	cur, err := SchemaVersion(ctx, db)
	if err != nil {
		if !tableExists(ctx, db, "schema_migrations") {
			cur = 0
		} else {
			return err
		}
	}
	if cur > v2MaxVersion {
		return fmt.Errorf("%w: 库结构版本 %d，程序支持到 %d", ErrSchemaTooNew, cur, v2MaxVersion)
	}
	return nil
}

// R6-1.5 旧二进制门禁（第二代）：v2 的 Open 打 v3 库必须失败（版本高于其上限）。
func TestV2BinaryRefusesV3DB(t *testing.T) {
	ctx := context.Background()
	path := makeV2DB(t)

	s, err := Open(path) // 先升到 v3
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if v := mustVersion(t, ctx, s); v != 3 {
		t.Fatalf("version = %d, want 3", v)
	}
	_ = s.Close()

	err = openAsV2(t, path)
	if !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("v2 二进制打 v3 库必须得到 ErrSchemaTooNew，got %v", err)
	}
	t.Logf("v2 门禁的实际错误: %v", err)

	// 库没被这次拒绝改动。
	chk := newRawDB(t, path)
	if v, err := SchemaVersion(ctx, chk); err != nil || v != 3 {
		t.Fatalf("拒绝后版本 = %d err=%v, want 3", v, err)
	}
}

// R6-1.5 旧二进制门禁：v2 打 v1 库仍走原路径（不误判、不误拒）。
func TestV2BinaryStillAcceptsV1DB(t *testing.T) {
	path := makeV1DB(t)
	if err := openAsV2(t, path); err != nil {
		t.Fatalf("v2 打开 v1 库不应被拒（它本来就该升级 v1）: %v", err)
	}
}

// R6-1.5 全新库：v3 版程序打开空库得到 version=3。
func TestV3OpenEmptyGetsVersion3(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "fresh.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open empty: %v", err)
	}
	defer s.Close()
	if v := mustVersion(t, ctx, s); v != 3 {
		t.Fatalf("空库版本 = %d, want 3", v)
	}
	if s.MigrationBackup() != "" {
		t.Fatalf("空库不该产生迁移前备份，got %q", s.MigrationBackup())
	}
	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if st.SchemaVersion != 3 {
		t.Fatalf("stats.schemaVersion = %d, want 3", st.SchemaVersion)
	}
}

// foreignKeysOf 汇总库内所有外键定义（r3 要求 listing_hints 与资源表之间没有关联）。
func foreignKeysOf(t *testing.T, db *sql.DB) []string {
	t.Helper()
	ctx := context.Background()
	tables := tableNames(t, db)
	var out []string
	for name := range tables {
		if strings.HasPrefix(name, "sqlite_") {
			continue
		}
		rows, err := db.QueryContext(ctx, `PRAGMA foreign_key_list(`+name+`)`)
		if err != nil {
			t.Fatalf("foreign_key_list %s: %v", name, err)
		}
		for rows.Next() {
			var (
				id, seq                             int
				table, from, to, onUpdate, onDelete string
				match                               string
			)
			if err := rows.Scan(&id, &seq, &table, &from, &to, &onUpdate, &onDelete, &match); err != nil {
				rows.Close()
				t.Fatalf("scan fk: %v", err)
			}
			out = append(out, name+"."+from+" -> "+table+"."+to)
		}
		rows.Close()
	}
	return out
}

func assertNoForeignKeyViolation(t *testing.T, db *sql.DB) {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatalf("foreign_key_check: %v", err)
	}
	defer rows.Close()
	if rows.Next() {
		var (
			table  string
			rowid  int
			parent string
			fkid   int
		)
		_ = rows.Scan(&table, &rowid, &parent, &fkid)
		t.Fatalf("foreign_key_check 有异常行: %s rowid=%d parent=%s fk=%d", table, rowid, parent, fkid)
	}
}
