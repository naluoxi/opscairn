package dbworkspace

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// Metadata executes only fixed catalog reads, never user SQL.
func (s *Service) Metadata(ctx context.Context, actor *auth.User, id idgen.ID, kind, schema, table string) (Result, error) {
	return s.MetadataForSession(ctx, actor, "", id, kind, schema, table)
}

func (s *Service) MetadataForSession(ctx context.Context, actor *auth.User, token string, id idgen.ID, kind, schema, table string) (Result, error) {
	return s.metadata(ctx, actor, token, nil, id, kind, schema, table)
}

func (s *Service) MetadataDirect(ctx context.Context, actor *auth.User, check func(context.Context) error, id idgen.ID, kind, schema, table string) (Result, error) {
	return s.metadata(ctx, actor, "", &directGrant{check}, id, kind, schema, table)
}

func (s *Service) metadata(ctx context.Context, actor *auth.User, token string, grant *directGrant, id idgen.ID, kind, schema, table string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	c, err := s.connection(ctx, actor, id, false)
	if err != nil {
		return Result{}, err
	}
	if c.JDBCDriverID != "" && c.Engine != "postgres" && !isMySQL(c.Engine) && !(c.Engine == "oracle" && c.OracleMode == "thin") {
		return Result{}, ErrJDBCAdmission
	}
	c.bindExecution(token, grant, false)
	if (grant != nil || c.JDBCDriverID != "") && !s.validConnection(ctx, actor, c) {
		return Result{}, ErrConflict
	}
	query := ""
	var args []any

	switch kind {
	case "schemas":
		query = `SELECT schema_name AS name FROM information_schema.schemata
            WHERE schema_name NOT IN ('pg_catalog','information_schema') AND schema_name NOT LIKE 'pg_toast%'
            ORDER BY schema_name LIMIT 501`
	case "tables":
		query = `SELECT table_schema AS schema,table_name AS name,table_type AS type FROM information_schema.tables
                WHERE table_schema NOT IN ('pg_catalog','information_schema') ORDER BY table_schema,table_name LIMIT 501`
	case "columns":
		query = `SELECT c.column_name AS name,c.data_type AS type,c.is_nullable AS nullable,c.column_default AS default,
                pg_catalog.col_description(t.oid,a.attnum) AS comment
                FROM information_schema.columns c
                LEFT JOIN pg_catalog.pg_namespace n ON n.nspname=c.table_schema
                LEFT JOIN pg_catalog.pg_class t ON t.relnamespace=n.oid AND t.relname=c.table_name
                LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attname=c.column_name AND a.attnum>0 AND NOT a.attisdropped
                WHERE c.table_schema=$1 AND c.table_name=$2 ORDER BY c.ordinal_position`
		args = []any{schema, table}
	case "indexes":
		query = `SELECT indexname AS name,indexdef AS definition FROM pg_catalog.pg_indexes
                WHERE schemaname=$1 AND tablename=$2 AND EXISTS (SELECT 1 FROM information_schema.tables
                WHERE table_schema=$1 AND table_name=$2) ORDER BY indexname`
		args = []any{schema, table}
	}
	if isMySQL(c.Engine) {
		query, args = mysqlMetadata(kind, schema, table)
	}
	if c.Engine == "oracle" {
		query, args = oracleMetadata(kind, schema, table)
	}
	ddl := kind == "ddl"
	if (query == "" && !ddl) || len(schema) > 128 || len(table) > 128 || (ddl && (schema == "" || table == "" || !validDDLName(schema) || !validDDLName(table))) {
		return Result{}, ErrInvalid
	}
	read := func(run metadataQuery) (Result, error) {
		if ddl {
			return objectDDL(c.Engine, schema, table, run)
		}
		return run(query, args...)
	}
	release, err := s.slot(ctx)
	if err != nil {
		return Result{}, err
	}
	defer release()
	detail := connectionAudit(actor, c, "requested")
	detail.OperationID = auth.AuditOperation(ctx)
	if err := s.audit.AuditEvent(ctx, actor.Username, "database.metadata."+kind, fmt.Sprint(id), detail); err != nil {
		return Result{}, err
	}
	if c.JDBCDriverID != "" {
		result, err := s.jdbcMetadataRead(ctx, c, read, false)
		if err != nil {
			return Result{}, err
		}
		if !s.validConnection(ctx, actor, c) {
			return Result{}, ErrConflict
		}
		return result, nil
	}
	db, err := s.open(ctx, c)
	if err != nil {
		return Result{}, remoteError(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Result{}, remoteError(err)
	}
	defer tx.Rollback()
	serverVersion := ""
	if isMySQL(c.Engine) {
		if err := tx.QueryRowContext(ctx, "SELECT VERSION()").Scan(&serverVersion); err != nil || serverVersion == "" || len(serverVersion) > 128 {
			return Result{}, ErrRemote
		}
	}

	result, err := read(func(query string, args ...any) (Result, error) {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return Result{}, ErrRemote
		}
		result, err := collect(rows)
		if err != nil {
			return Result{}, ErrRemote
		}
		return result, nil
	})
	if err != nil {
		return Result{}, err
	}
	result.ServerVersion = serverVersion
	// Never return sensitive metadata after access was revoked during loading.
	latest, err := s.connection(ctx, actor, id, false)
	if err != nil {
		return Result{}, err
	}
	if latest.Version != c.Version || grant != nil && !s.validConnection(ctx, actor, c) {
		return Result{}, ErrConflict
	}
	return result, nil
}
