package store

import (
	"context"
	"database/sql"
	"fmt"
)

type migrationRecord struct {
	version  int
	name     string
	checksum string
	source   string
}

const migrationLedgerDefinition = `(
    version INTEGER PRIMARY KEY,
    name TEXT NOT NULL,
    applied_at TIMESTAMPTZ NOT NULL,
    checksum TEXT NOT NULL CHECK (checksum ~ '^[0-9a-f]{64}$'),
    source TEXT NOT NULL CHECK (source IN ('migration', 'baseline', 'legacy'))
)`

// Inspection and baseline initialization are one transaction. Legacy ledgers
// are accepted only in the original shape and with an exact known prefix.
// Their newly stored checksums bind future runs to the accepted files; they
// cannot prove which bytes an older binary originally executed.
func prepareMigrationSchema(ctx context.Context, conn *sql.Conn, schema string, all []migration, base *schemaBaseline, logf func(string, ...any)) (int, bool, error) {
	tx, err := beginMigrationTx(ctx, conn, schema)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	var ledgerOID int64
	var kind string
	err = tx.QueryRowContext(ctx, `
SELECT c.oid::bigint, c.relkind::text
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
WHERE n.nspname=$1 AND c.relname='schema_migrations'`, schema).Scan(&ledgerOID, &kind)
	if err != nil && err != sql.ErrNoRows {
		return 0, false, err
	}
	exists := err == nil
	legacy := false
	var records []migrationRecord
	if exists {
		if kind != "r" {
			return 0, false, fmt.Errorf("schema_migrations is not a supported ordinary ledger table")
		}
		legacy, err = inspectLedgerShape(ctx, tx, ledgerOID)
		if err != nil {
			return 0, false, err
		}
		records, err = readMigrationRecords(ctx, tx, schema, legacy)
		if err != nil {
			return 0, false, err
		}
		if err := validateMigrationRecords(records, all, legacy); err != nil {
			return 0, false, err
		}
	}
	if len(records) == 0 {
		nonempty, err := schemaHasObjects(ctx, tx, schema, ledgerOID)
		if err != nil {
			return 0, false, err
		}
		if nonempty {
			return 0, false, fmt.Errorf("target schema %q is nonempty and has no trusted migration records; automatic initialization or ledger repair was refused", schema)
		}
	}
	if !exists {
		if _, err := tx.ExecContext(ctx, "CREATE TABLE "+quoteIdentifier(schema)+".schema_migrations "+migrationLedgerDefinition); err != nil {
			return 0, false, fmt.Errorf("create migration ledger: %w", err)
		}
	} else if legacy {
		if err := adoptLegacyLedger(ctx, tx, schema, records, all); err != nil {
			return 0, false, err
		}
	}
	initialized := len(records) == 0 && base != nil
	if initialized {
		if _, err := tx.ExecContext(ctx, base.sql); err != nil {
			return 0, false, fmt.Errorf("initialize complete schema (transaction rolled back): %w", err)
		}
		for _, m := range all {
			if err := recordMigration(ctx, tx, schema, m, "baseline"); err != nil {
				return 0, false, fmt.Errorf("record baseline migration %s (initialization rolled back): %w", m.name, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, false, fmt.Errorf("commit database initialization or ledger check (verify database state before retrying): %w", err)
	}
	if legacy && len(records) > 0 {
		logf("Adopted %d legacy ledger records (source=legacy). The new checksums do not verify historical SQL or the application schema.", len(records))
	}
	return len(records), initialized, nil
}

func inspectLedgerShape(ctx context.Context, tx *sql.Tx, oid int64) (bool, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT a.attname, pg_catalog.format_type(a.atttypid,a.atttypmod), a.attnotnull
FROM pg_catalog.pg_attribute a
WHERE a.attrelid=$1::oid AND a.attnum>0 AND NOT a.attisdropped
ORDER BY a.attnum`, oid)
	if err != nil {
		return false, err
	}
	type column struct {
		name, dataType string
		notNull        bool
	}
	var columns []column
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.name, &c.dataType, &c.notNull); err != nil {
			rows.Close()
			return false, err
		}
		columns = append(columns, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	expected := []column{{"version", "integer", true}, {"name", "text", true}, {"applied_at", "timestamp with time zone", true}, {"checksum", "text", true}, {"source", "text", true}}
	if len(columns) != 3 && len(columns) != len(expected) {
		return false, fmt.Errorf("incompatible migration ledger: expected the complete legacy ledger or a ledger with checksum and source columns")
	}
	for i, c := range columns {
		if c != expected[i] {
			return false, fmt.Errorf("migration ledger column %q has an incompatible type, position or nullability", c.name)
		}
	}
	var valid bool
	if err := tx.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_constraint
 WHERE conrelid=$1::oid AND contype='p' AND conkey=ARRAY[1]::smallint[])
AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class
 WHERE oid=$1::oid AND (relrowsecurity OR relispartition))
AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_trigger WHERE tgrelid=$1::oid AND NOT tgisinternal)
AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_rewrite WHERE ev_class=$1::oid)`, oid).Scan(&valid); err != nil {
		return false, err
	}
	if !valid {
		return false, fmt.Errorf("incompatible migration ledger primary key or table properties")
	}
	return len(columns) == 3, nil
}

func readMigrationRecords(ctx context.Context, tx *sql.Tx, schema string, legacy bool) ([]migrationRecord, error) {
	ledger := quoteIdentifier(schema) + ".schema_migrations"
	query := "SELECT version, name, checksum, source FROM " + ledger + " ORDER BY version"
	if legacy {
		query = "SELECT version, name, ''::text, 'legacy'::text FROM " + ledger + " ORDER BY version"
	}
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []migrationRecord
	for rows.Next() {
		var r migrationRecord
		if err := rows.Scan(&r.version, &r.name, &r.checksum, &r.source); err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, rows.Err()
}

func validateMigrationRecords(records []migrationRecord, all []migration, legacy bool) error {
	if len(records) > len(all) {
		return fmt.Errorf("migration ledger contains a version this build does not support; downgrade or ledger repair was refused")
	}
	for i, r := range records {
		m := all[i]
		if r.version != m.version || r.name != m.name {
			return fmt.Errorf("migration ledger does not match the known migration sequence: version %d has name %q, expected %s", r.version, r.name, m.name)
		}
		if !legacy && r.checksum != m.checksum {
			return fmt.Errorf("checksum mismatch for migration %s; applied migrations must not be edited", m.name)
		}
		if r.source != "migration" && r.source != "baseline" && r.source != "legacy" {
			return fmt.Errorf("migration %s has unsupported source %q", m.name, r.source)
		}
	}
	return nil
}

func adoptLegacyLedger(ctx context.Context, tx *sql.Tx, schema string, records []migrationRecord, all []migration) error {
	ledger := quoteIdentifier(schema) + ".schema_migrations"
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`
ALTER TABLE %s ADD COLUMN checksum TEXT;
ALTER TABLE %s ADD COLUMN source TEXT;`, ledger, ledger)); err != nil {
		return fmt.Errorf("extend legacy migration ledger: %w", err)
	}
	for i, r := range records {
		if _, err := tx.ExecContext(ctx, `
UPDATE `+ledger+` SET checksum=$1, source='legacy' WHERE version=$2`, all[i].checksum, r.version); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, fmt.Sprintf(`
ALTER TABLE %s ALTER COLUMN checksum SET NOT NULL;
ALTER TABLE %s ALTER COLUMN source SET NOT NULL;
ALTER TABLE %s ADD CONSTRAINT schema_migrations_checksum_check CHECK (checksum ~ '^[0-9a-f]{64}$');
ALTER TABLE %s ADD CONSTRAINT schema_migrations_source_check CHECK (source IN ('migration','baseline','legacy'));`, ledger, ledger, ledger, ledger))
	return err
}

// Look beyond tables: an enum, sequence or function alone is already a user
// object. Exclude only the validated ledger and its automatic indexes/types.
func schemaHasObjects(ctx context.Context, tx *sql.Tx, schema string, ledgerOID int64) (bool, error) {
	var found bool
	err := tx.QueryRowContext(ctx, `
WITH target AS (SELECT oid FROM pg_catalog.pg_namespace WHERE nspname=$1)
SELECT EXISTS (
 SELECT 1 FROM pg_catalog.pg_class c, target n
 WHERE c.relnamespace=n.oid AND c.oid<>$2::oid
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_index i WHERE i.indexrelid=c.oid AND i.indrelid=$2::oid)
) OR EXISTS (
 SELECT 1 FROM pg_catalog.pg_proc p, target n WHERE p.pronamespace=n.oid
) OR EXISTS (
 SELECT 1 FROM pg_catalog.pg_type t, target n
 WHERE t.typnamespace=n.oid AND (t.typrelid=0 OR t.typrelid<>$2::oid)
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.oid=$2::oid AND t.typelem=c.reltype)
) OR EXISTS (SELECT 1 FROM pg_catalog.pg_operator o, target n WHERE o.oprnamespace=n.oid)
  OR EXISTS (SELECT 1 FROM pg_catalog.pg_collation c, target n WHERE c.collnamespace=n.oid)
  OR EXISTS (SELECT 1 FROM pg_catalog.pg_conversion c, target n WHERE c.connamespace=n.oid)
  OR EXISTS (SELECT 1 FROM pg_catalog.pg_ts_config c, target n WHERE c.cfgnamespace=n.oid)
  OR EXISTS (SELECT 1 FROM pg_catalog.pg_ts_dict d, target n WHERE d.dictnamespace=n.oid)
  OR EXISTS (SELECT 1 FROM pg_catalog.pg_ts_parser p, target n WHERE p.prsnamespace=n.oid)
  OR EXISTS (SELECT 1 FROM pg_catalog.pg_ts_template t, target n WHERE t.tmplnamespace=n.oid)
  OR EXISTS (SELECT 1 FROM pg_catalog.pg_opfamily f, target n WHERE f.opfnamespace=n.oid)
  OR EXISTS (SELECT 1 FROM pg_catalog.pg_opclass c, target n WHERE c.opcnamespace=n.oid)
  OR EXISTS (SELECT 1 FROM pg_catalog.pg_statistic_ext s, target n WHERE s.stxnamespace=n.oid)`, schema, ledgerOID).Scan(&found)
	return found, err
}
