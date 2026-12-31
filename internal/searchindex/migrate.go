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
const PreV2BackupPrefix = "search_index.pre-v2."

// migrate 幂等地把库升到 schemaVersion，返回本次「迁移前备份」的路径（没有备份时为空）。
//
// 步骤与顺序都是刻意的：
//  1. 版本门禁：库版本 > schemaVersion 直接拒绝，不尝试降级、不写任何东西；
//  2. v1 → v2 之前先做一次一致性备份（VACUUM INTO + 独立打开校验），失败则放弃迁移；
//  3. 全部 DDL 在**一个事务**里执行：v1 DDL（幂等）→ 追加列 → 重建迁移表 → 索引；
//  4. 任何一步失败整体回滚，库保持迁移前状态。
func (s *Store) migrate(ctx context.Context) (string, error) {
	cur, err := SchemaVersion(ctx, s.db)
	if err != nil {
		// 迁移表还不存在（全新文件）——当作版本 0 处理。
		if !tableExists(ctx, s.db, "schema_migrations") {
			cur = 0
		} else {
			return "", fmt.Errorf("searchindex: read schema version: %w", err)
		}
	}
	if cur > schemaVersion {
		return "", fmt.Errorf("%w: 库结构版本 %d，程序支持到 %d（请升级程序或用迁移前备份恢复）",
			ErrSchemaTooNew, cur, schemaVersion)
	}

	backup := ""
	if cur == 1 {
		// 只在「已有 v1 库」时备份：全新文件没什么可备份的。
		backup, err = s.backupBeforeV2(ctx)
		if err != nil {
			return "", err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("searchindex: begin migrate: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, ddlV1); err != nil {
		return "", fmt.Errorf("searchindex: apply ddl v1: %w", err)
	}

	// v1 的版本行（迁移表仍是 applied_at 形状时先记上，重建时随表一起搬到 migrated_at）。
	if has, err := columnExistsIn(ctx, tx, "schema_migrations", "applied_at"); err != nil {
		return "", err
	} else if has {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations (version, applied_at) VALUES (1, ?)`,
			nowUTC(),
		); err != nil {
			return "", fmt.Errorf("searchindex: record v1: %w", err)
		}
	}

	if cur < 2 {
		if err := migrateV2(ctx, tx); err != nil {
			return "", err
		}
	}

	if _, err := tx.ExecContext(ctx, ddlV2Indexes); err != nil {
		return "", fmt.Errorf("searchindex: apply ddl v2 indexes: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("searchindex: commit migrate: %w", err)
	}
	return backup, nil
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

// backupBeforeV2 用 VACUUM INTO 生成迁移前一致性快照，并用独立连接校验可打开。
//
// 文件名带时间戳，与库同目录；已存在的同名文件会被覆盖（同一秒内重复迁移的极端情况）。
func (s *Store) backupBeforeV2(ctx context.Context) (string, error) {
	dir := filepath.Dir(s.path)
	dest := filepath.Join(dir, PreV2BackupPrefix+time.Now().Format("20060102-150405")+".db")
	if err := s.Backup(ctx, dest); err != nil {
		return "", fmt.Errorf("searchindex: pre-v2 backup: %w", err)
	}
	if err := VerifyFile(ctx, dest); err != nil {
		return "", fmt.Errorf("searchindex: pre-v2 backup not usable (%s): %w", dest, err)
	}
	if _, err := os.Stat(dest); err != nil {
		return "", fmt.Errorf("searchindex: pre-v2 backup missing (%s): %w", dest, err)
	}
	return dest, nil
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
