package dbworkspace

import (
	"context"
	"database/sql/driver"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

// Metadata uses the existing fixed catalog statements on a separate authorized
// connection. It never borrows the user's manual or AI transaction.
func (s *Service) jdbcMetadata(ctx context.Context, resource Connection, statement string, args []any, testConnection bool) (Result, error) {
	return s.jdbcMetadataRead(ctx, resource, func(run metadataQuery) (Result, error) {
		return run(statement, args...)
	}, testConnection)
}

func (s *Service) jdbcMetadataRead(ctx context.Context, resource Connection, read func(metadataQuery) (Result, error), testConnection bool) (result Result, err error) {
	session, err := s.openJDBCManual(ctx, ctx, resource)
	if err != nil {
		return result, err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		rollback, rollbackErr := session.Rollback(cleanup)
		closeErr := session.Close(cleanup)
		idle := rollback.Known && !rollback.Manual
		if resource.Engine == "postgres" {
			idle = idle && rollback.TransactionState == "IDLE"
		}
		if err == nil && (rollbackErr != nil || closeErr != nil || !idle) {
			err = ErrRemote
		}
	}()
	if _, err = session.Begin(ctx); err != nil {
		return result, ErrRemote
	}
	readOnly := "SET TRANSACTION READ ONLY"
	if isMySQL(resource.Engine) {
		readOnly = "START TRANSACTION READ ONLY"
	}
	if _, err = session.Execute(ctx, readOnly, nil, jdbcworker.Limits{}); err != nil {
		return result, ErrRemote
	}
	serverVersion := ""
	if isMySQL(resource.Engine) {
		version, versionErr := session.Execute(ctx, "SELECT VERSION()", nil, jdbcworker.Limits{Rows: 1, CellBytes: 128, ResultBytes: 2048})
		if versionErr != nil || version.MoreRows || len(version.Rows) != 1 || len(version.Rows[0]) != 1 {
			return result, ErrRemote
		}
		cell := version.Rows[0][0]
		if cell.Kind != jdbcworker.Text || cell.ReadError || cell.Truncated || len(cell.Data) == 0 {
			return result, ErrRemote
		}
		serverVersion = string(cell.Data)
	}
	result, err = read(func(statement string, args ...any) (Result, error) {
		return jdbcMetadataQuery(ctx, session, resource.Engine, statement, args)
	})
	if testConnection && err == nil && !isMySQL(resource.Engine) {
		serverVersion = jdbcTestVersion(ctx, session, resource.Engine)
	}
	result.ServerVersion = serverVersion
	return result, err
}

func jdbcMetadataQuery(ctx context.Context, session *jdbcworker.Session, engine, statement string, args []any) (Result, error) {
	query := statement
	var parameters []jdbcworker.Parameter
	if engine == "postgres" {
		values := make([]driver.NamedValue, len(args))
		for i, value := range args {
			values[i] = driver.NamedValue{Ordinal: i + 1, Value: value}
		}
		var err error
		query, parameters, err = jdbcPostgresParameters(statement, values, false)
		if err != nil {
			return Result{}, err
		}
	} else {
		for _, value := range args {
			text, ok := value.(string)
			if !ok {
				return Result{}, ErrInvalid
			}
			parameters = append(parameters, jdbcworker.Parameter{Kind: jdbcworker.Text, Data: []byte(text)})
		}
	}
	native, err := session.Execute(ctx, query, parameters, jdbcworker.Limits{})
	if err != nil {
		return Result{}, ErrRemote
	}
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	return collectJDBC(native, &budget)
}

// Version details are optional after the original connectivity probe succeeds.
// Oracle's public catalog exposes VERSION_FULL on newer releases and VERSION
// on older ones. Both are read on the same already-authorized connection.
func jdbcTestVersion(ctx context.Context, session *jdbcworker.Session, engine string) string {
	query := "SELECT pg_catalog.current_setting('server_version') AS version"
	if engine == "oracle" {
		query = `SELECT * FROM SYS.PRODUCT_COMPONENT_VERSION
            WHERE (PRODUCT LIKE 'Oracle Database%' OR PRODUCT LIKE 'Oracle AI Database%') AND ROWNUM = 1`
	}
	result, err := session.Execute(ctx, query, nil, jdbcworker.Limits{Rows: 1, CellBytes: 128, ResultBytes: 2048})
	if err != nil {
		return ""
	}
	return jdbcVersionColumn(result)
}

func jdbcVersionColumn(result jdbcworker.Result) string {
	if result.MoreRows || len(result.Rows) != 1 || len(result.Columns) != len(result.Rows[0]) {
		return ""
	}
	for _, name := range []string{"VERSION_FULL", "VERSION"} {
		for i, column := range result.Columns {
			cell := result.Rows[0][i]
			if strings.EqualFold(column.Name, name) && cell.Kind == jdbcworker.Text && !cell.Truncated && !cell.ReadError && len(cell.Data) > 0 {
				return string(cell.Data)
			}
		}
	}
	return ""
}
