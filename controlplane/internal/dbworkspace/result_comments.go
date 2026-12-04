package dbworkspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

type resultQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Describe obtains source relation/attribute IDs from PostgreSQL, rather than
// guessing from column labels, aliases or user SQL. It does not execute SQL.
func queryResult(ctx context.Context, conn *sql.Conn, queryer resultQueryer, statement string, budget *resultBudget) (result Result, err error) {
	return queryResultWithBinding(ctx, conn, queryer, statement, budget, false)
}

func queryResultWithBinding(ctx context.Context, conn *sql.Conn, queryer resultQueryer, statement string, budget *resultBudget, bound bool) (result Result, err error) {
	started := time.Now()
	defer func() {
		finished := time.Now()
		result.StartedAt = started.UTC().Format(time.RFC3339Nano)
		result.FinishedAt = finished.UTC().Format(time.RFC3339Nano)
		result.ElapsedMS = int(finished.Sub(started).Milliseconds())
	}()
	jdbc := false
	err = conn.Raw(func(raw any) error {
		if original, ok := raw.(*jdbcPostgresConn); ok {
			jdbc = true
			result, err = original.userResult(ctx, statement, budget, bound)
			return err
		}
		return nil
	})
	if jdbc || err != nil {
		return result, err
	}
	var fields []pgconn.FieldDescription
	err = conn.Raw(func(raw any) error {
		driver, ok := raw.(*stdlib.Conn)
		if !ok {
			return ErrInvalid
		}
		_, err := driver.Conn().PgConn().Prepare(ctx, "", statement, nil)
		return err
	})
	if err != nil {
		return Result{StatementSQL: statement, StatementLabel: statementLabel(statement)}, err
	}
	err = conn.Raw(func(raw any) error {
		driver, ok := raw.(*stdlib.Conn)
		if !ok {
			return ErrInvalid
		}
		// Extended protocol accepts exactly one statement. CommandComplete supplies
		// the affected count even for RETURNING or a truncated result grid.
		var reader *pgconn.ResultReader
		if bound {
			// Consume the exact analyzed statement while relation locks remain
			// held. Re-parsing here could resolve a newly shadowing relation.
			reader = driver.Conn().PgConn().ExecPrepared(ctx, "", nil, nil, nil)
		} else {
			reader = driver.Conn().PgConn().ExecParams(ctx, statement, nil, nil, nil, nil)
		}
		// The driver reuses the RowDescription buffer for the catalog lookup.
		fields = append([]pgconn.FieldDescription(nil), reader.FieldDescriptions()...)
		rows := &postgresResultRows{reader: reader}
		var collectErr error
		result, collectErr = collectBounded(rows, budget)
		result.StatementSQL = statement
		result.StatementLabel = statementLabel(statement)
		result.CommandTag = rows.tag.String()
		result.Affected = idgen.Long(rows.tag.RowsAffected())
		if collectErr == nil && driver.Conn().PgConn().TxStatus() == 'I' {
			result.TransactionState = "committed"
		}
		return collectErr
	})
	if err != nil || len(result.Columns) == 0 {
		return result, err
	}
	addColumnComments(ctx, queryer, fields, &result, budget)
	return result, nil
}

func addColumnComments(ctx context.Context, queryer resultQueryer, fields []pgconn.FieldDescription, result *Result, budget *resultBudget) {
	var tables []uint32
	var attributes []int32
	for _, field := range fields {
		if field.TableOID != 0 && field.TableAttributeNumber != 0 {
			tables = append(tables, field.TableOID)
			attributes = append(attributes, int32(field.TableAttributeNumber))
		}
	}
	if len(tables) == 0 {
		return
	}
	rows, err := queryer.QueryContext(ctx, `SELECT object_id, sub_id, pg_catalog.col_description(object_id, sub_id),
        COALESCE(n.nspname,''), COALESCE(c.relname,''), COALESCE(a.attname,''), COALESCE(t.typname,'')
        FROM ROWS FROM (pg_catalog.unnest($1::pg_catalog.oid[]), pg_catalog.unnest($2::pg_catalog.int4[])) AS source(object_id, sub_id)
        LEFT JOIN pg_catalog.pg_class c ON c.oid=object_id
        LEFT JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
        LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid=object_id AND a.attnum=sub_id
        LEFT JOIN pg_catalog.pg_type t ON t.oid=a.atttypid AND t.typnamespace='pg_catalog'::pg_catalog.regnamespace`, tables, attributes)
	if err != nil {
		// Comments are optional decoration. The executed query's result remains
		// valid if catalog lookup is unavailable; never repeat the user's SQL.
		return
	}
	defer rows.Close()
	type columnKey struct {
		table uint32
		attr  int32
	}
	comments := map[columnKey]string{}
	origins := map[columnKey]jdbcworker.Column{}
	for rows.Next() {
		var key columnKey
		var comment sql.NullString
		var origin jdbcworker.Column
		if err := rows.Scan(&key.table, &key.attr, &comment, &origin.SourceSchema, &origin.SourceTable, &origin.SourceColumn, &origin.Type); err != nil {
			return
		}
		comments[key] = comment.String
		origins[key] = origin
	}
	if rows.Err() != nil {
		return
	}
	result.ColumnComments = make([]string, len(result.Columns))
	result.nativeOrigins = make([]jdbcworker.Column, len(result.Columns))
	for index, field := range fields {
		if index >= len(result.ColumnComments) {
			break
		}
		key := columnKey{field.TableOID, int32(field.TableAttributeNumber)}
		result.nativeOrigins[index] = origins[key]
		comment := comments[key]
		bounded := boundedDiagnostic(comment)
		if bounded != comment {
			result.Truncated = true
		}
		encoded, _ := json.Marshal(bounded)
		if len(encoded) > budget.bytes {
			result.Truncated = true
			continue
		}
		budget.bytes -= len(encoded)
		result.ColumnComments[index] = bounded
	}
}

// postgresResultRows streams text-format cells through the shared result budget.
// Close drains the protocol response without retaining additional rows.
type postgresResultReader interface {
	FieldDescriptions() []pgconn.FieldDescription
	NextRow() bool
	Values() [][]byte
	Close() (pgconn.CommandTag, error)
}

type postgresResultRows struct {
	reader postgresResultReader
	tag    pgconn.CommandTag
	err    error
	closed bool
}

func (r *postgresResultRows) Columns() ([]string, error) {
	fields := r.reader.FieldDescriptions()
	columns := make([]string, len(fields))
	for i, field := range fields {
		columns[i] = field.Name
	}
	return columns, nil
}

func (r *postgresResultRows) Next() bool { return r.reader.NextRow() }

func (r *postgresResultRows) Scan(targets ...any) error {
	for i, value := range r.reader.Values() {
		*targets[i].(*sql.RawBytes) = value
	}
	return nil
}

func (r *postgresResultRows) Err() error { return r.Close() }

func (r *postgresResultRows) Close() error {
	if !r.closed {
		r.tag, r.err = r.reader.Close()
		r.closed = true
	}
	return r.err
}

func transactionWireState(conn *sql.Conn) (byte, error) {
	var state byte
	err := conn.Raw(func(raw any) error {
		if original, ok := raw.(*jdbcPostgresConn); ok {
			if !original.valid() {
				return ErrRemote
			}
			state = original.state
			return nil
		}
		driver, ok := raw.(*stdlib.Conn)
		if !ok || driver.Conn().PgConn().IsClosed() {
			return ErrRemote
		}
		state = driver.Conn().PgConn().TxStatus()
		return nil
	})
	return state, err
}
