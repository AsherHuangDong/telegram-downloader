package searchindex

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ErrSchemaTooNew 表示库的结构版本**高于**当前程序支持的上限。
//
// 方向是单向的：新库可以被更老的库结构拒绝，但绝不允许程序「猜着」打开一个
// 更未来的库。遇到这个错误只能用更新的程序，或从备份恢复（见 BackupsDir 说明）。
var ErrSchemaTooNew = errors.New("searchindex: schema version newer than supported")

// PreV2BackupPrefix 是 v1 → v2 迁移前自动备份的文件名前缀（与库同目录）。
//
// v3 起备份前缀按**目标版本**命名：一次 v1 → v3 的 Open 只会留一份 pre-v3 备份
// （它同时是 v1 与 v2 的落点），不会同时留 pre-v2 与 pre-v3 两份。
const PreV2BackupPrefix = "search_index.pre-v2."

// PreV3BackupPrefix 是迁到 v3 之前的自动备份前缀。
const PreV3BackupPrefix = "search_index.pre-v3."

// PreV4BackupPrefix 是迁到 v4 之前的自动备份前缀（D1）。
const PreV4BackupPrefix = "search_index.pre-v4."

// backupPrefixFor 返回「升到 target 版本」这次迁移该用的备份前缀。
func backupPrefixFor(target int) string {
	switch {
	case target >= 4:
		return PreV4BackupPrefix
	case target >= 3:
		return PreV3BackupPrefix
	default:
		return PreV2BackupPrefix
	}
}

// migrate 幂等地把库升到 schemaVersion，返回本次「迁移前备份」的路径（没有备份时为空）
// 与回填摘要（v4 才有，其它版本为空串）。
//
// 步骤与顺序都是刻意的：
//  1. 版本门禁：库版本 > schemaVersion 直接拒绝，不尝试降级、不写任何东西；
//  2. 已有库（v1/v2/v3）先做一次一致性备份（VACUUM INTO + 独立打开校验），失败则放弃迁移；
//  3. 全部 DDL 在**一个事务**里执行：v1 DDL（幂等）→ v2 追加 → v2 索引 → v3 重建表 → v3 索引
//     → v4 新表 + 索引 + 全量回填；
//  4. 任何一步失败整体回滚，库保持迁移前状态（SQLite 的 DDL 也是事务性的）。
func (s *Store) migrate(ctx context.Context) (string, string, error) {
	cur, err := SchemaVersion(ctx, s.db)
	if err != nil {
		// 迁移表还不存在（全新文件）——当作版本 0 处理。
		if !tableExists(ctx, s.db, "schema_migrations") {
			cur = 0
		} else {
			return "", "", fmt.Errorf("searchindex: read schema version: %w", err)
		}
	}
	if cur > schemaVersion {
		return "", "", fmt.Errorf("%w: 库结构版本 %d，程序支持到 %d（请升级程序或用迁移前备份恢复）",
			ErrSchemaTooNew, cur, schemaVersion)
	}

	backup := ""
	if cur >= 1 && cur < schemaVersion {
		// 只在「已有旧库」时备份：全新文件没什么可备份的。
		backup, err = s.backupBefore(ctx, backupPrefixFor(schemaVersion))
		if err != nil {
			return "", "", err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", fmt.Errorf("searchindex: begin migrate: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, ddlV1); err != nil {
		return "", "", fmt.Errorf("searchindex: apply ddl v1: %w", err)
	}

	// v1 的版本行（迁移表仍是 applied_at 形状时先记上，重建时随表一起搬到 migrated_at）。
	if has, err := columnExistsIn(ctx, tx, "schema_migrations", "applied_at"); err != nil {
		return "", "", err
	} else if has {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations (version, applied_at) VALUES (1, ?)`,
			nowUTC(),
		); err != nil {
			return "", "", fmt.Errorf("searchindex: record v1: %w", err)
		}
	}

	if cur < 2 {
		if err := migrateV2(ctx, tx); err != nil {
			return "", "", err
		}
	}

	if _, err := tx.ExecContext(ctx, ddlV2Indexes); err != nil {
		return "", "", fmt.Errorf("searchindex: apply ddl v2 indexes: %w", err)
	}

	if cur < 3 {
		if err := migrateV3(ctx, tx); err != nil {
			return "", "", err
		}
	}

	backfill := ""
	if cur < 4 {
		backfill, err = migrateV4(ctx, tx)
		if err != nil {
			return "", "", err
		}
	}

	if err := tx.Commit(); err != nil {
		return "", "", fmt.Errorf("searchindex: commit migrate: %w", err)
	}
	return backup, backfill, nil
}

// migrateV3 重建三张表把 CHECK 枚举补齐（在调用方的事务里）。
//
// 顺序：先重建表（DROP 会带走索引），再统一重建索引，最后记版本行。
// 这样一旦任何一步失败，整事务回滚，库仍是「v2 + 原索引」的完整形状。
func migrateV3(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, ddlV3Rebuild); err != nil {
		return fmt.Errorf("searchindex: rebuild tables for v3: %w", err)
	}
	if _, err := tx.ExecContext(ctx, ddlV3Indexes); err != nil {
		return fmt.Errorf("searchindex: apply ddl v3 indexes: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations (version, migrated_at, note) VALUES (3, ?, ?)`,
		nowUTC(), "Phase C R6：access_status/parse_status/ref_kind 三类枚举补齐（表重建）",
	); err != nil {
		return fmt.Errorf("searchindex: record v3: %w", err)
	}
	return nil
}

// migrateV4 建 series / series_resources、索引，并把已有资源**全量回填**（在调用方的事务里）。
//
// 回填不需要用户跑任何命令：Open 一次就把老库补齐。回填本身走 txUpsertSeries，
// 与采集路径是同一段代码 —— 两处口径分叉是这类功能最常见的 bug 来源。
//
// 顺序：先建表（回填要用）→ 建索引 → 按 (source_id, message_id) 升序回填 → 记版本行。
// 升序回填是为了让「无明确集号」的连续段在同一段内编号接续（见 series.go 的 guessSequence）。
func migrateV4(ctx context.Context, tx *sql.Tx) (string, error) {
	start := time.Now()
	if _, err := tx.ExecContext(ctx, ddlV4Tables); err != nil {
		return "", fmt.Errorf("searchindex: apply ddl v4 tables: %w", err)
	}
	if _, err := tx.ExecContext(ctx, ddlV4Indexes); err != nil {
		return "", fmt.Errorf("searchindex: apply ddl v4 indexes: %w", err)
	}

	// idx_sources_document：已存在（同名索引，或别的名字但索引的就是 document_id 一列）就不重复建。
	hasDocIndex, err := indexCovers(ctx, tx, "discovered_resources", "document_id")
	if err != nil {
		return "", err
	}
	docIndexNote := "skip:已有等价索引"
	if !hasDocIndex {
		if _, err := tx.ExecContext(ctx, ddlV4SourcesDocumentIndex); err != nil {
			return "", fmt.Errorf("searchindex: create idx_sources_document: %w", err)
		}
		docIndexNote = "created"
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations (version, migrated_at, note) VALUES (4, ?, ?)`,
		nowUTC(), "Phase D D1：series/series_resources（剧集归属与资源身份分开）+ 全量回填",
	); err != nil {
		return "", fmt.Errorf("searchindex: record v4: %w", err)
	}

	rows, err := backfillRows(ctx, tx)
	if err != nil {
		return "", err
	}
	for _, in := range rows {
		if _, err := txUpsertSeries(ctx, tx, in); err != nil {
			return "", err
		}
	}

	seriesCount, err := countRows(ctx, tx, "series")
	if err != nil {
		return "", err
	}
	srCount, err := countRows(ctx, tx, "series_resources")
	if err != nil {
		return "", err
	}
	var guessed int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM series_resources WHERE guessed = 1`).Scan(&guessed); err != nil {
		return "", fmt.Errorf("searchindex: count guessed: %w", err)
	}

	return fmt.Sprintf("v4 回填：discovered_resources %d 行 → series %d 行 / series_resources %d 行（guessed %d），idx_sources_document %s，耗时 %s",
		len(rows), seriesCount, srCount, guessed, docIndexNote,
		time.Since(start).Round(time.Millisecond)), nil
}

// backfillRows 读出全量待回填资源，按 (source_id, message_id) 升序。
func backfillRows(ctx context.Context, tx *sql.Tx) ([]seriesInput, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT r.id,
       COALESCE(r.kind, ''),
       COALESCE((SELECT s.name FROM resource_sources s
                  WHERE s.resource_id = r.id AND s.alive = 1
                  ORDER BY s.message_id ASC, s.source_id ASC LIMIT 1), ''),
       COALESCE((SELECT s.caption FROM resource_sources s
                  WHERE s.resource_id = r.id AND s.alive = 1
                  ORDER BY s.message_id ASC, s.source_id ASC LIMIT 1), ''),
       COALESCE((SELECT s.source_id FROM resource_sources s
                  WHERE s.resource_id = r.id AND s.alive = 1
                  ORDER BY s.message_id ASC, s.source_id ASC LIMIT 1), ''),
       COALESCE((SELECT s.message_id FROM resource_sources s
                  WHERE s.resource_id = r.id AND s.alive = 1
                  ORDER BY s.message_id ASC, s.source_id ASC LIMIT 1), 0),
       COALESCE(r.last_seen_at, '')
  FROM discovered_resources r
 ORDER BY 5 ASC, 6 ASC, 1 ASC`)
	if err != nil {
		return nil, fmt.Errorf("searchindex: read resources for v4 backfill: %w", err)
	}
	defer rows.Close()

	var out []seriesInput
	for rows.Next() {
		var in seriesInput
		var msgID int64
		if err := rows.Scan(&in.ResourceID, &in.Kind, &in.RawName, &in.Caption,
			&in.SourceID, &msgID, &in.SeenAt); err != nil {
			return nil, fmt.Errorf("searchindex: scan backfill row: %w", err)
		}
		in.MessageID = int(msgID)
		out = append(out, in)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("searchindex: read resources for v4 backfill: %w", err)
	}
	return out, nil
}

// countRows 数一张表的行数（只给迁移摘要用）。
func countRows(ctx context.Context, tx *sql.Tx, table string) (int, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
		return 0, fmt.Errorf("searchindex: count %s: %w", table, err)
	}
	return n, nil
}

// indexCovers 判断某表上是否已经存在「只索引这一列」的索引（同义索引名不同时不重复建）。
func indexCovers(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA index_list(`+table+`)`)
	if err != nil {
		return false, fmt.Errorf("searchindex: index_list %s: %w", table, err)
	}
	var names []string
	for rows.Next() {
		var (
			seq     int
			name    string
			unique  int
			origin  string
			partial int
		)
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			_ = rows.Close()
			return false, fmt.Errorf("searchindex: scan index_list %s: %w", table, err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, fmt.Errorf("searchindex: index_list %s: %w", table, err)
	}
	if err := rows.Close(); err != nil {
		return false, fmt.Errorf("searchindex: index_list %s: %w", table, err)
	}

	for _, name := range names {
		cols, err := indexColumns(ctx, tx, name)
		if err != nil {
			return false, err
		}
		if len(cols) == 1 && cols[0] == column {
			return true, nil
		}
	}
	return false, nil
}

// indexColumns 返回一个索引的列名（按序号）。
func indexColumns(ctx context.Context, tx *sql.Tx, index string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA index_info(`+index+`)`)
	if err != nil {
		return nil, fmt.Errorf("searchindex: index_info %s: %w", index, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var seqno, cid int
		var name sql.NullString
		if err := rows.Scan(&seqno, &cid, &name); err != nil {
			return nil, fmt.Errorf("searchindex: scan index_info %s: %w", index, err)
		}
		cols = append(cols, name.String)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("searchindex: index_info %s: %w", index, err)
	}
	return cols, nil
}

// migrateV2 执行 v1 → v2 的追加式变更（在调用方的事务里）。
func migrateV2(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, ddlV2Tables); err != nil {
		return fmt.Errorf("searchindex: apply ddl v2 tables: %w", err)
	}

	for _, col := range v2SourceColumns {
		ok, err := columnExistsIn(ctx, tx, "source_channels", col.Name)
		if err != nil {
			return err
		}
		if ok {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`ALTER TABLE source_channels ADD COLUMN `+col.Name+` `+col.DDL); err != nil {
			return fmt.Errorf("searchindex: alter source_channels add %s: %w", col.Name, err)
		}
	}

	// 迁移表重建：applied_at → migrated_at。旧二进制在这里之后就无法打开本库了。
	if has, err := columnExistsIn(ctx, tx, "schema_migrations", "migrated_at"); err != nil {
		return err
	} else if !has {
		if _, err := tx.ExecContext(ctx, ddlV2SchemaMigrations); err != nil {
			return fmt.Errorf("searchindex: rebuild schema_migrations: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations (version, migrated_at, note) VALUES (2, ?, ?)`,
		nowUTC(), "Phase C C1：candidate_channels/listing_hints/maintenance_log + source_channels 8 列",
	); err != nil {
		return fmt.Errorf("searchindex: record v2: %w", err)
	}
	return nil
}

// backupBefore 用 VACUUM INTO 生成迁移前一致性快照，并用独立连接校验可打开。
//
// 文件名带时间戳，与库同目录；prefix 由目标版本决定（见 backupPrefixFor）。
func (s *Store) backupBefore(ctx context.Context, prefix string) (string, error) {
	dir := filepath.Dir(s.path)
	dest := filepath.Join(dir, prefix+time.Now().Format("20060102-150405")+".db")
	if err := s.Backup(ctx, dest); err != nil {
		return "", fmt.Errorf("searchindex: pre-migration backup: %w", err)
	}
	if err := VerifyFile(ctx, dest); err != nil {
		return "", fmt.Errorf("searchindex: pre-migration backup not usable (%s): %w", dest, err)
	}
	if _, err := os.Stat(dest); err != nil {
		return "", fmt.Errorf("searchindex: pre-migration backup missing (%s): %w", dest, err)
	}
	return dest, nil
}

// backupBeforeV2 保留旧名字做兼容包装（v1 → v2 的备份前缀）。
func (s *Store) backupBeforeV2(ctx context.Context) (string, error) {
	return s.backupBefore(ctx, PreV2BackupPrefix)
}

// MigrationReport 是一次显式迁移（GUI 的「升级索引」按钮）的结果。
type MigrationReport struct {
	// FromVersion 是迁移前的库结构版本（全新空文件为 0）。
	FromVersion int
	// ToVersion 是迁移后的目标版本（= 当前 schemaVersion）。
	ToVersion int
	// BackupPath 是迁移前的自动备份路径（search_index.pre-v4.<时间戳>.db）。
	BackupPath string
	// Backfill 是 v4 全量回填的摘要（一行文本）。
	Backfill string
	// AlreadyCurrent 为 true 表示库本来就是当前版本，这次什么都没写。
	AlreadyCurrent bool
}

// Migrate 以「写锁先行」的方式把一个已有库升到当前结构版本。
//
// 与 Open 的区别（GUI 只读侧要的就是这两点）：
//   - DSN 带 `_txlock=immediate`：迁移事务以 BEGIN IMMEDIATE 起步，先抢写锁再读版本。
//     实测（modernc.org/sqlite v1.44.3）：另一个连接持有 RESERVED 锁时 Begin() 直接
//     返回 `database is locked (5) (SQLITE_BUSY)`，不带该参数的 Begin() 则是 <nil>。
//     这样就避免了「两个进程同时从 v3 迁到 v4」。
//   - busy_timeout(5000)：抢不到锁等 5s 再报错，不立刻失败。
//
// 失败时事务整体回滚，库版本保持不变；成功时库里会留下 pre-v4 备份与回填摘要。
// **只有显式调用才会走到这里**：Open（GUI 只读、tgsearch 采集）的既有行为不变。
func Migrate(ctx context.Context, path string) (MigrationReport, error) {
	if path == "" {
		return MigrationReport{}, fmt.Errorf("%w: empty path", ErrInvalid)
	}
	dsn := "file:" + filepath.ToSlash(path) +
		"?_txlock=immediate" +
		"&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)" +
		"&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return MigrationReport{}, fmt.Errorf("searchindex: migrate open: %w", err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()

	if err := db.PingContext(ctx); err != nil {
		return MigrationReport{}, fmt.Errorf("searchindex: migrate ping: %w", err)
	}

	cur, err := SchemaVersion(ctx, db)
	if err != nil {
		if !tableExists(ctx, db, "schema_migrations") {
			cur = 0
		} else {
			return MigrationReport{}, fmt.Errorf("searchindex: migrate read version: %w", err)
		}
	}
	if cur > schemaVersion {
		return MigrationReport{}, fmt.Errorf("%w: 库结构版本 %d，程序支持到 %d（请升级程序或用迁移前备份恢复）",
			ErrSchemaTooNew, cur, schemaVersion)
	}
	if cur == schemaVersion {
		return MigrationReport{
			FromVersion: cur, ToVersion: cur, AlreadyCurrent: true,
		}, nil
	}

	s := &Store{db: db, path: path}
	backup, backfill, err := s.migrate(ctx)
	if err != nil {
		return MigrationReport{FromVersion: cur, ToVersion: cur}, err
	}
	return MigrationReport{
		FromVersion: cur,
		ToVersion:   schemaVersion,
		BackupPath:  backup,
		Backfill:    backfill,
	}, nil
}

// tableExists 判断库内是否有同名表。
func tableExists(ctx context.Context, db *sql.DB, name string) bool {
	var n int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM sqlite_master WHERE type='table' AND name = ?`, name).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// columnExistsIn 判断表里是否已有某列（SQLite 的 ALTER TABLE 没有 IF NOT EXISTS）。
func columnExistsIn(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return false, fmt.Errorf("searchindex: table_info %s: %w", table, err)
	}
	defer rows.Close()
	have := false
	for rows.Next() {
		var (
			cid       int
			name      string
			ctype     string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dfltValue, &pk); err != nil {
			return false, err
		}
		if name == column {
			have = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return have, nil
}
