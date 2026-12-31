package searchindex

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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

// C1-1 迁移：v1 → v4 成功（一次跨三代），数据逐字段保留，v4 结构齐全。
func TestMigrateV1ToV4PreservesData(t *testing.T) {
	ctx := context.Background()
	path := makeV1DB(t)

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open v1 db: %v", err)
	}
	defer s.Close()

	if v := mustVersion(t, ctx, s); v != 4 {
		t.Fatalf("schema version = %d, want 4", v)
	}
	if s.MigrationBackup() == "" {
		t.Fatalf("v1 -> v4 迁移必须产生迁移前备份")
	}

	// 迁移前备份存在、能独立打开、且仍是 v1；文件名用 pre-v4 前缀（按目标版本命名）。
	backup := s.MigrationBackup()
	if !strings.Contains(filepath.Base(backup), PreV4BackupPrefix) {
		t.Fatalf("备份文件名应带 %s 前缀，实际 %s", PreV4BackupPrefix, filepath.Base(backup))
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
	for _, tn := range []string{"candidate_channels", "listing_hints", "maintenance_log", "series", "series_resources"} {
		if !tables[tn] {
			t.Fatalf("缺少表 %s", tn)
		}
	}
	idx := indexNames(t, s.DB())
	for _, name := range []string{"ix_cand_status", "ix_cand_retry", "ix_listing_source",
		"ix_maint_op_at", "ix_source_retry", "ux_source_kind_ref", "ux_resource_content",
		"idx_series_norm", "idx_series_last", "idx_sr_series", "idx_sr_resource",
		"idx_resources_kind_status", "idx_sources_chat_message"} {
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
	if versions != 4 {
		t.Fatalf("版本行 = %d, want 4（v1 + v2 + v3 + v4）", versions)
	}

	// v4 回填必须自报家门。
	if s.MigrationBackfill() == "" {
		t.Fatalf("v1 -> v4 迁移应打印回填摘要")
	}
	t.Logf("回填摘要: %s", s.MigrationBackfill())
	// 回填行数与资源行数对得上：一条资源最多一行归属。
	var resRows, srRows int
	if err := s.DB().QueryRowContext(ctx, `SELECT COUNT(1) FROM discovered_resources`).Scan(&resRows); err != nil {
		t.Fatalf("count resources: %v", err)
	}
	if err := s.DB().QueryRowContext(ctx, `SELECT COUNT(1) FROM series_resources`).Scan(&srRows); err != nil {
		t.Fatalf("count series_resources: %v", err)
	}
	if srRows > resRows {
		t.Fatalf("series_resources %d 行 > 资源 %d 行", srRows, resRows)
	}
	t.Logf("回填: 资源 %d 行 → series_resources %d 行（本 fixture 的资源叫「第1集.mp4」，只有集号没有剧名，不进 series）",
		resRows, srRows)

	if err := s.Verify(ctx); err != nil {
		t.Fatalf("integrity_check: %v", err)
	}
	assertNoForeignKeyViolation(t, s.DB())
}

// C1-2 幂等：第二次 Open 不再迁移、不再生成备份，版本与数据不变。
func TestMigrateV4IsIdempotent(t *testing.T) {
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
	if v := mustVersion(t, ctx, s2); v != 4 {
		t.Fatalf("version after reopen = %d, want 4", v)
	}
	if s2.MigrationBackup() != "" {
		t.Fatalf("已是 v4 的库不应再生成迁移前备份，got %q", s2.MigrationBackup())
	}
	if s2.MigrationBackfill() != "" {
		t.Fatalf("已是 v4 的库不应再回填，got %q", s2.MigrationBackfill())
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
		if strings.HasPrefix(e.Name(), PreV4BackupPrefix) {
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

// C1-4 旧二进制门禁（第一代）：v1 的迁移语句在 v4 库上必须失败，而不是静默成功。
//
// v1 硬编码 `INSERT ... (version, applied_at)`，而 v2 起该列已改名 migrated_at；
// 库升到 v3 后这条门禁依然成立（列名不存在是结构性的，与版本号无关）。
func TestV1MigrateStatementFailsOnV4(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)

	// 完整复制 v1 二进制的迁移动作：先跑 v1 DDL（IF NOT EXISTS 全部跳过），再记 v1 版本行。
	if _, err := s.DB().ExecContext(ctx, ddlV1); err != nil {
		t.Fatalf("v1 ddl 在 v4 库上不应报错（IF NOT EXISTS）: %v", err)
	}
	_, err := s.DB().ExecContext(ctx, v1SchemaMigrationsInsert)
	if err == nil {
		t.Fatalf("v1 的 INSERT ...(version, applied_at) 在 v4 库上必须失败")
	}
	if !strings.Contains(err.Error(), "applied_at") {
		t.Fatalf("失败原因应指向 applied_at: %v", err)
	}
	t.Logf("v1 迁移语句在 v4 库上的实际错误: %v", err)

	// 库结构没被这次失败改动。
	if v := mustVersion(t, ctx, s); v != 4 {
		t.Fatalf("version = %d, want 4", v)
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

// C1-6 + R6 + D1 v4 结构与约束：列默认值、CHECK 枚举（v3 三类 + v4 的 episode_source）、唯一键、部分索引、级联外键。
func TestV4SchemaShapeAndConstraints(t *testing.T) {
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
	// 表间外键：r3 的「listing_hints / 资源表之间零外键」依然成立；
	// v4 只允许**一条**：series_resources.series_id → series.id（D1 要求的级联删除）。
	fks := foreignKeysOf(t, db)
	for _, fk := range fks {
		if fk != "series_resources.series_id -> series.id" {
			t.Fatalf("出现了不该有的外键 %q（全部：%v）", fk, fks)
		}
	}
	if len(fks) > 1 {
		t.Fatalf("外键数 = %d，只允许 series_resources → series 一条: %v", len(fks), fks)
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

	// D1 / v4 形状：series 唯一键含 season（季单独成条）、episode_source 五个取值、
	// guessed 默认 0、series_resources 主键 (series_id,resource_id)、外键级联。
	if _, err := db.ExecContext(ctx, `
INSERT INTO series (norm_title, title, season, first_seen_at, last_seen_at, updated_at)
VALUES ('疯狂的办公室', '疯狂的办公室', 1, 'x', 'x', 'x')`); err != nil {
		t.Fatalf("insert series: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
INSERT INTO series (norm_title, title, season, first_seen_at, last_seen_at, updated_at)
VALUES ('疯狂的办公室', '疯狂的办公室', 1, 'x', 'x', 'x')`); err == nil {
		t.Fatalf("(norm_title, season, channel_scope) 必须唯一")
	}
	if _, err := db.ExecContext(ctx, `
INSERT INTO series (norm_title, title, season, first_seen_at, last_seen_at, updated_at)
VALUES ('疯狂的办公室', '疯狂的办公室', 2, 'x', 'x', 'x')`); err != nil {
		t.Fatalf("同一部剧的第二季必须是另一行（季单独成条）: %v", err)
	}

	var seriesID int64
	if err := db.QueryRowContext(ctx,
		`SELECT id FROM series WHERE norm_title = '疯狂的办公室' AND season = 1`).Scan(&seriesID); err != nil {
		t.Fatalf("read series id: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
INSERT INTO series_resources (series_id, resource_id, episode_number, episode_source, guessed, confidence)
VALUES (?, 'doc:aaa', 3, 'filename', 0, 0.85)`, seriesID); err != nil {
		t.Fatalf("insert series_resources: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
INSERT INTO series_resources (series_id, resource_id, episode_number, episode_source)
VALUES (?, 'doc:aaa', 4, 'caption')`, seriesID); err == nil {
		t.Fatalf("(series_id, resource_id) 主键必须拒绝重复")
	}
	if _, err := db.ExecContext(ctx, `
INSERT INTO series_resources (series_id, resource_id, episode_number, episode_source)
VALUES (?, 'doc:bbb', 1, 'weird_source')`, seriesID); err == nil {
		t.Fatalf("episode_source 非法值必须被 CHECK 拒绝")
	}
	var guessed int
	if err := db.QueryRowContext(ctx,
		`SELECT guessed FROM series_resources WHERE series_id = ? AND resource_id = 'doc:aaa'`, seriesID).
		Scan(&guessed); err != nil || guessed != 0 {
		t.Fatalf("guessed 默认值 = %d err=%v, want 0", guessed, err)
	}
	// 级联：删 series 带走 series_resources，discovered_resources 一行不动。
	if _, err := s.UpsertResource(ctx, Resource{Title: "被删的剧.mp4", Kind: "video"},
		[]ResourceSource{{SourceID: "joined:111", MessageID: 77, Name: "被删的剧.mp4"}}); err != nil {
		t.Fatalf("seed resource: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM series WHERE id = ?`, seriesID); err != nil {
		t.Fatalf("delete series: %v", err)
	}
	var left int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM series_resources WHERE series_id = ?`, seriesID).Scan(&left); err != nil {
		t.Fatalf("count orphan series_resources: %v", err)
	}
	if left != 0 {
		t.Fatalf("删 series 后 series_resources 还剩 %d 行（应为 0，级联）", left)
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
	t.Logf("v4 迁移前行数: %v", before)

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open v2 db: %v", err)
	}
	defer s.Close()

	if v := mustVersion(t, ctx, s); v != 4 {
		t.Fatalf("version = %d, want 4", v)
	}
	backup := s.MigrationBackup()
	if !strings.Contains(filepath.Base(backup), PreV4BackupPrefix) {
		t.Fatalf("v2 -> v4 必须留 pre-v4 备份，实际 %q", backup)
	}
	bdb := newRawDB(t, backup)
	if v, err := SchemaVersion(ctx, bdb); err != nil || v != 2 {
		t.Fatalf("备份版本 = %d err=%v, want 2", v, err)
	}

	after := tableCounts(t, s.DB())
	t.Logf("v4 迁移后行数: %v", after)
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

// R6-1.5 + D1 旧二进制门禁（第二代）：v2 的 Open 打 v4 库必须失败（版本高于其上限）。
func TestV2BinaryRefusesV4DB(t *testing.T) {
	ctx := context.Background()
	path := makeV2DB(t)

	s, err := Open(path) // 先升到 v4
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if v := mustVersion(t, ctx, s); v != 4 {
		t.Fatalf("version = %d, want 4", v)
	}
	_ = s.Close()

	err = openAsV2(t, path)
	if !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("v2 二进制打 v4 库必须得到 ErrSchemaTooNew，got %v", err)
	}
	t.Logf("v2 门禁的实际错误: %v", err)

	// 库没被这次拒绝改动。
	chk := newRawDB(t, path)
	if v, err := SchemaVersion(ctx, chk); err != nil || v != 4 {
		t.Fatalf("拒绝后版本 = %d err=%v, want 4", v, err)
	}
}

// v3MaxVersion 是 v3 二进制能理解的最高库结构版本。
const v3MaxVersion = 3 // R6-1.5 旧二进制门禁：v2 打 v1 库仍走原路径（不误判、不误拒）。
func TestV2BinaryStillAcceptsV1DB(t *testing.T) {
	path := makeV1DB(t)
	if err := openAsV2(t, path); err != nil {
		t.Fatalf("v2 打开 v1 库不应被拒（它本来就该升级 v1）: %v", err)
	}
}

// mustSeriesID 按归一化剧名取 series id（测试里断言具体剧行时用，避免硬编码自增 id）。
func mustSeriesID(t *testing.T, s *Store, normTitle string) int64 {
	t.Helper()
	var id int64
	if err := s.DB().QueryRowContext(context.Background(),
		`SELECT id FROM series WHERE norm_title = ? ORDER BY id ASC LIMIT 1`, normTitle).Scan(&id); err != nil {
		t.Fatalf("series %q 不存在: %v", normTitle, err)
	}
	return id
}

// makeV3DB 造一个真正的 v3 库：v2 库 + migrateV3（一次真实的一代迁移）。
func makeV3DB(t *testing.T) string {
	t.Helper()
	path := makeV2DB(t)
	ctx := context.Background()
	db := newRawDB(t, path)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin v3: %v", err)
	}
	if err := migrateV3(ctx, tx); err != nil {
		_ = tx.Rollback()
		_ = db.Close()
		t.Fatalf("migrateV3: %v", err)
	}
	if err := tx.Commit(); err != nil {
		_ = db.Close()
		t.Fatalf("commit v3: %v", err)
	}
	if v, err := SchemaVersion(ctx, db); err != nil || v != 3 {
		_ = db.Close()
		t.Fatalf("造出来的库版本 = %d err=%v, want 3", v, err)
	}
	_ = db.Close()
	return path
}

// seedNamedResource 往已有库里补一条「有剧名」的资源（v1/v3 库都能用，只动两张表）。
//
// 用来给回填测试准备真样本：fixture 里原生的资源叫「第1集.mp4」，只有集号没有剧名，
// 按规则本来就不进 series，做不出「回填出剧集」的正向证据。
func seedNamedResource(t *testing.T, path, id, sourceID string, msgID int, name string) {
	t.Helper()
	ctx := context.Background()
	db := newRawDB(t, path)
	stmts := []string{
		`INSERT INTO discovered_resources (id, content_key, suspect_key, episode_key, title, norm_title,
		    season, episode, quality, kind, size, mime, document_id, source_count, parse_status,
		    resource_status, download_status, first_seen_at, last_seen_at)
		  VALUES ('` + id + `','','nm:` + id + `','','` + name + `','` + name + `',0,0,'','video',1048576,
		    'video/mp4',987654,1,'parsed','discovered','none','2026-12-30T00:00:00Z','2026-12-30T00:00:00Z')`,
		`INSERT INTO resource_sources (resource_id, source_id, chat_id, message_id, document_id, size, name,
		    caption, link, seen_at, alive)
		  VALUES ('` + id + `','` + sourceID + `',111,` + strconv.Itoa(msgID) + `,987654,1048576,'` + name + `','',
		    '','2026-12-30T00:00:00Z',1)`,
	}
	for _, q := range stmts {
		if _, err := db.ExecContext(ctx, q); err != nil {
			_ = db.Close()
			t.Fatalf("seed named resource: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close seeded db: %v", err)
	}
}

// D1 v3 → v4：老库 Open 一次就自动补齐 series / series_resources，并给出回填摘要。
//
// 这是「不要让用户手动跑命令」的正面证据：库里原本一个 series 行都没有，Open 之后有了。
func TestMigrateV3ToV4BackfillsSeries(t *testing.T) {
	ctx := context.Background()
	path := makeV3DB(t)
	seedNamedResource(t, path, "doc:seed1", "joined:111", 501, "疯狂的办公室8.mp4")
	seedNamedResource(t, path, "doc:seed2", "joined:111", 502, "疯狂的办公室9.mp4")

	pre := newRawDB(t, path)
	resourcesBefore := 0
	if err := pre.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM discovered_resources`).Scan(&resourcesBefore); err != nil {
		t.Fatalf("count resources: %v", err)
	}
	if tableExists(ctx, pre, "series") {
		t.Fatalf("v3 库里不该有 series 表")
	}
	_ = pre.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open v3 db: %v", err)
	}
	defer s.Close()

	if v := mustVersion(t, ctx, s); v != 4 {
		t.Fatalf("version = %d, want 4", v)
	}
	if !strings.Contains(filepath.Base(s.MigrationBackup()), PreV4BackupPrefix) {
		t.Fatalf("v3 -> v4 必须留 pre-v4 备份，实际 %q", s.MigrationBackup())
	}
	if s.MigrationBackfill() == "" {
		t.Fatalf("v3 -> v4 必须给出回填摘要")
	}
	t.Logf("回填摘要: %s", s.MigrationBackfill())

	stats, err := s.SeriesStats(ctx)
	if err != nil {
		t.Fatalf("series stats: %v", err)
	}
	t.Logf("回填结果: series=%d seriesResources=%d guessed=%d", stats.Series, stats.SeriesResources, stats.Guessed)
	if stats.SeriesResources > resourcesBefore {
		t.Fatalf("series_resources %d 行 > 资源 %d 行（一条资源最多一行归属）",
			stats.SeriesResources, resourcesBefore)
	}
	if resourcesBefore > 0 && stats.Series == 0 {
		t.Fatalf("有 %d 条资源却没有回填出任何 series", resourcesBefore)
	}
	if stats.Series < 1 || stats.SeriesResources < 2 {
		t.Fatalf("两条「疯狂的办公室N.mp4」应回填成 1 部剧 ≥2 条归属，实际 series=%d sr=%d",
			stats.Series, stats.SeriesResources)
	}
	eps, err := s.EstablishedEpisodes(ctx, mustSeriesID(t, s, "疯狂的办公室"))
	if err != nil {
		t.Fatalf("established episodes: %v", err)
	}
	if len(eps) < 2 {
		t.Fatalf("回填应得到真实集号 8、9，实际 %v", eps)
	}

	// 回填幂等：再开一次，行数不变、也不再回填。
	_ = s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	again, err := s2.SeriesStats(ctx)
	if err != nil {
		t.Fatalf("series stats again: %v", err)
	}
	if again.Series != stats.Series || again.SeriesResources != stats.SeriesResources {
		t.Fatalf("重开后剧集行数变化: %+v -> %+v", stats, again)
	}
	if s2.MigrationBackfill() != "" {
		t.Fatalf("已是 v4 的库不应再次回填，got %q", s2.MigrationBackfill())
	}
}

// openAsV3 逐字复刻 v3 二进制的 Open 门禁（与 openAsV2 同一段逻辑，上限换成 3）。
func openAsV3(t *testing.T, path string) error {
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
	if cur > v3MaxVersion {
		return fmt.Errorf("%w: 库结构版本 %d，程序支持到 %d", ErrSchemaTooNew, cur, v3MaxVersion)
	}
	return nil
}

// D1 旧二进制门禁（第三代）：v3 的 Open 打 v4 库必须失败；迁移前备份必须还能被它打开。
func TestV3BinaryRefusesV4DB(t *testing.T) {
	ctx := context.Background()
	path := makeV2DB(t)

	s, err := Open(path) // v2 → v4
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if v := mustVersion(t, ctx, s); v != 4 {
		t.Fatalf("version = %d, want 4", v)
	}
	backup := s.MigrationBackup()
	_ = s.Close()

	err = openAsV3(t, path)
	if !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("v3 二进制打 v4 库必须得到 ErrSchemaTooNew，got %v", err)
	}
	t.Logf("v3 门禁的实际错误: %v", err)

	// 库没被这次拒绝改动。
	chk := newRawDB(t, path)
	if v, err := SchemaVersion(ctx, chk); err != nil || v != 4 {
		t.Fatalf("拒绝后版本 = %d err=%v, want 4", v, err)
	}

	// pre-v4 备份（v2 库）v3 二进制能正常打开 —— 这就是回退路径。
	if backup == "" {
		t.Fatalf("v2 -> v4 必须留 pre-v4 备份")
	}
	if err := openAsV3(t, backup); err != nil {
		t.Fatalf("v3 二进制打 pre-v4 备份不应被拒: %v", err)
	}
	var pv int
	bdb := newRawDB(t, backup)
	if pv, err = SchemaVersion(ctx, bdb); err != nil || pv != 2 {
		t.Fatalf("pre-v4 备份版本 = %d err=%v, want 2", pv, err)
	}
}

// R6-1.5 + D1 全新库：v4 版程序打开空库得到 version=4，且不产生备份/回填。
func TestV4OpenEmptyGetsVersion4(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "fresh.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open empty: %v", err)
	}
	defer s.Close()
	if v := mustVersion(t, ctx, s); v != 4 {
		t.Fatalf("空库版本 = %d, want 4", v)
	}
	if s.MigrationBackup() != "" {
		t.Fatalf("空库不该产生迁移前备份，got %q", s.MigrationBackup())
	}
	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if st.SchemaVersion != 4 {
		t.Fatalf("stats.schemaVersion = %d, want 4", st.SchemaVersion)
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
