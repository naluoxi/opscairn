// Package store maintains the migration ledger and the manually maintained
// empty-database baseline. SQL files must not contain transaction control or
// operations that cannot run inside a PostgreSQL transaction.
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io/fs"
	"log"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MigrateOptions controls migration logging.
type MigrateOptions struct {
	MigrateLibrary func(context.Context, *sql.Tx) error
	Logf           func(format string, args ...any)
}

// MigrateResult includes the original migration names covered by a baseline.
type MigrateResult struct {
	Applied  []string
	Baseline bool
}

var migrationNameRe = regexp.MustCompile(`^(\d+)_(.+)\.sql$`)

// A database-wide lock also serializes startup and CLI migration entrypoints.
const migrationLockID int64 = 5715157261208676178

type migration struct {
	version     int
	name        string
	sql         string
	checksum    string
	ignoreError string
}

// Migrate initializes an empty target schema from schema/schema.sql when a
// verified baseline is present. Managed databases apply only the remaining
// migrations. Every SQL change and its ledger entry commit together.
//
// The current schema is resolved once; transactions use only that search path.
// Other schemas are neither adopted nor modified. A dedicated connection holds
// the advisory lock across inspection, initialization, and all upgrade steps.
func Migrate(ctx context.Context, db *sql.DB, fsys fs.FS, opt MigrateOptions) (*MigrateResult, error) {
	logf := opt.Logf
	if logf == nil {
		logf = log.Printf
	}
	all, err := loadMigrations(fsys, logf)
	if err != nil {
		return nil, err
	}
	base, err := loadBaseline(fsys, all)
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("no database migrations are available")
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire migration connection: %w", err)
	}
	defer conn.Close()
	// Even an interrupted lock request may have acquired its session lock. Use
	// an independent cleanup context and discard the session if unlock fails.
	defer releaseMigrationLock(conn, logf)
	lockCtx, cancel := context.WithTimeout(ctx, time.Minute)
	_, err = conn.ExecContext(lockCtx, "SELECT pg_catalog.pg_advisory_lock($1)", migrationLockID)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("wait for database migration lock: %w", err)
	}
	var schema sql.NullString
	if err := conn.QueryRowContext(ctx, "SELECT pg_catalog.current_schema()").Scan(&schema); err != nil {
		return nil, err
	}
	if !schema.Valid || schema.String == "pg_catalog" || schema.String == "information_schema" || strings.HasPrefix(schema.String, "pg_") {
		return nil, fmt.Errorf("migrations require an explicit, non-system target schema")
	}

	res := &MigrateResult{}
	applied, initialized, err := prepareMigrationSchema(ctx, conn, schema.String, all, base, logf)
	if err != nil {
		return res, err
	}
	if initialized {
		res.Baseline = true
		for _, m := range all {
			res.Applied = append(res.Applied, m.name)
		}
		logf("Initialized the database from the complete schema, covering %d migrations", len(all))
		return res, nil
	}
	for _, m := range all[applied:] {
		if err := applyOne(ctx, conn, schema.String, m, logf, opt); err != nil {
			return res, err
		}
		res.Applied = append(res.Applied, m.name)
	}
	return res, nil
}

func releaseMigrationLock(conn *sql.Conn, logf func(string, ...any)) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := conn.ExecContext(ctx, "SELECT pg_catalog.pg_advisory_unlock($1)", migrationLockID); err != nil {
		// Returning a session with an uncertain lock state to the pool can block
		// later migrations indefinitely. ErrBadConn closes the underlying session.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		logf("Failed to release migration lock. Discarded the connection: %v", err)
	}
}

func beginMigrationTx(ctx context.Context, conn *sql.Conn, schema string) (*sql.Tx, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO "+quoteIdentifier(schema)+", pg_temp"); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func quoteIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func applyOne(ctx context.Context, conn *sql.Conn, schema string, m migration, logf func(string, ...any), opt MigrateOptions) error {
	tx, err := beginMigrationTx(ctx, conn, schema)
	if err != nil {
		return fmt.Errorf("begin transaction for migration %s: %w", m.name, err)
	}
	defer tx.Rollback()
	// A savepoint preserves the explicit historical ignore-error contract:
	// discard every SQL effect of that file, then record the declared no-op.
	if _, err := tx.ExecContext(ctx, "SAVEPOINT migration_body"); err != nil {
		return err
	}
	body, err := migrationBody(ctx, tx, m)
	if err != nil {
		return fmt.Errorf("prepare migration %s: %w", m.name, err)
	}
	if m.name == "026_ai_library" {
		ddl, drop, ok := strings.Cut(body, "-- migrate encrypted AI files before dropping legacy storage")
		if !ok {
			return fmt.Errorf("missing library migration boundary")
		}
		if _, err = tx.ExecContext(ctx, ddl); err != nil {
			return err
		}
		if opt.MigrateLibrary != nil {
			if err = opt.MigrateLibrary(ctx, tx); err != nil {
				return fmt.Errorf("migrate AI library: %w", err)
			}
		} else {
			var populated bool
			if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM ai_images) OR EXISTS(SELECT FROM ai_workspace_files)").Scan(&populated); err != nil {
				return err
			}
			if populated {
				return fmt.Errorf("AI library migrator required")
			}
		}
		body = drop
	}
	if _, err := tx.ExecContext(ctx, body); err != nil {
		if m.ignoreError == "" || !strings.Contains(err.Error(), m.ignoreError) {
			return fmt.Errorf("apply migration %s (transaction rolled back): %w", m.name, err)
		}
		if _, rollbackErr := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT migration_body"); rollbackErr != nil {
			return fmt.Errorf("roll back migration %s after a declared tolerated error: %w", m.name, rollbackErr)
		}
		logf("Migration %s encountered its declared tolerated error (%q). Recording it as a no-op.", m.name, m.ignoreError)
	}
	if _, err := tx.ExecContext(ctx, "RELEASE SAVEPOINT migration_body"); err != nil {
		return err
	}
	if err := recordMigration(ctx, tx, schema, m, "migration"); err != nil {
		return fmt.Errorf("record migration %s (SQL and ledger changes rolled back): %w", m.name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration %s (check the ledger before retrying): %w", m.name, err)
	}
	logf("Applied migration %s", m.name)
	return nil
}

func migrationBody(ctx context.Context, tx *sql.Tx, m migration) (string, error) {
	if m.name != "047_database_execution_history" {
		return m.sql, nil
	}
	var supported bool
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.to_regprocedure('pg_input_is_valid(text,text)') IS NOT NULL").Scan(&supported); err != nil {
		return "", err
	}
	if supported {
		return m.sql, nil
	}
	// PostgreSQL 16 added pg_input_is_valid. Supply the one cast used by
	// the published migration for the duration of this transaction only.
	const before = `
CREATE FUNCTION pg_input_is_valid(value text, type_name text) RETURNS boolean
LANGUAGE plpgsql STRICT AS $migration_047$
BEGIN
    IF type_name <> 'timestamptz' THEN
        RAISE EXCEPTION 'unsupported migration 047 type: %', type_name;
    END IF;
    PERFORM value::timestamptz;
    RETURN true;
EXCEPTION WHEN data_exception THEN
    RETURN false;
END;
$migration_047$;
`
	return before + m.sql + "\nDROP FUNCTION pg_input_is_valid(text,text);", nil
}

func recordMigration(ctx context.Context, tx *sql.Tx, schema string, m migration, source string) error {
	var recorded migrationRecord
	err := tx.QueryRowContext(ctx, `
INSERT INTO `+quoteIdentifier(schema)+`.schema_migrations (version, name, applied_at, checksum, source)
VALUES ($1, $2, CURRENT_TIMESTAMP, $3, $4)
RETURNING version, name, checksum, source`, m.version, m.name, m.checksum, source).
		Scan(&recorded.version, &recorded.name, &recorded.checksum, &recorded.source)
	if err != nil {
		return err
	}
	if recorded.version != m.version || recorded.name != m.name || recorded.checksum != m.checksum || recorded.source != source {
		return fmt.Errorf("migration ledger write result does not match the request")
	}
	return nil
}

// loadMigrations 读取 fsys 里 migrations/ 下的全部迁移，按版本号升序排序。
//
// 命名不合规的 .sql 会告警而不是静默跳过：`004-drop.sql` 这种写法等于
// 「永不执行且没人知道」，比直接报错更危险。版本号重复直接报错 ——
// 两个文件共用一个版本号时顺序未定义，账本也会塌成一行。
func loadMigrations(fsys fs.FS, logf func(string, ...any)) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	var out []migration
	seen := map[int]string{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := migrationNameRe.FindStringSubmatch(e.Name())
		if m == nil {
			if strings.HasSuffix(e.Name(), ".sql") {
				logf("Skipping %s. Migration filenames must match <number>_<name>.sql to be applied.", e.Name())
			}
			continue
		}
		version, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		if prev, ok := seen[version]; ok {
			return nil, fmt.Errorf("duplicate migration version: %s and %s both use %d; assign distinct version numbers", prev, e.Name(), version)
		}
		seen[version] = e.Name()
		raw, err := fs.ReadFile(fsys, path.Join("migrations", e.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, migration{
			version:     version,
			name:        strings.TrimSuffix(e.Name(), ".sql"),
			sql:         string(raw),
			checksum:    checksumSQL(raw),
			ignoreError: parseIgnoreError(string(raw)),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

// parseIgnoreError 读迁移注释区里声明的 `-- ignore-error: <子串>`。
//
// 只认文件开头的连续注释块：一旦遇到第一条非注释语句就停止扫描，
// 免得把 SQL 正文里的注释当成声明。
func parseIgnoreError(sqlText string) string {
	for _, line := range strings.Split(sqlText, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "--") {
			break
		}
		body := strings.TrimSpace(strings.TrimPrefix(line, "--"))
		if v, ok := strings.CutPrefix(body, "ignore-error:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
