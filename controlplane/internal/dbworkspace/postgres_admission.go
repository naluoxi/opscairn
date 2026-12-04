package dbworkspace

import (
	"database/sql"
	"errors"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"github.com/wasilibs/go-pgquery/parser"
	"google.golang.org/protobuf/proto"
)

var ErrSQLReturningUnsupported = errors.New("RETURNING 暂不支持，SQL 未执行。")

// This temporary product gate leaves the existing result/cursor implementation
// intact. PostgreSQL's lexer excludes quoted identifiers, strings and comments.
func postgresExecutionAdmission(statement string) error {
	returning, err := postgresReturning(statement)
	if err != nil {
		return err
	}
	if returning {
		return ErrSQLReturningUnsupported
	}
	return nil
}

func postgresWorkspaceAdmission(c Connection, statement string) error {
	return postgresStatementAdmission(statement, c.JDBCDriverID != "")
}

func postgresStatementAdmission(statement string, jdbc bool) error {
	if !jdbc {
		return postgresExecutionAdmission(statement)
	}
	_, err := postgresReturning(statement)
	return err
}

// Only the original application-owned JDBC adapter has the bounded RETURNING
// collector. A result shape or an engine name cannot enable another transport.
func postgresPinnedAdmission(conn *sql.Conn, statement string) error {
	err := postgresExecutionAdmission(statement)
	if !errors.Is(err, ErrSQLReturningUnsupported) || conn == nil {
		return err
	}
	jdbc := false
	if err := conn.Raw(func(raw any) error {
		_, jdbc = raw.(*jdbcPostgresConn)
		return nil
	}); err != nil {
		return err
	}
	return postgresStatementAdmission(statement, jdbc)
}

func postgresReturning(statement string) (bool, error) {
	encoded, err := parser.ScanToProtobuf(statement)
	if err != nil {
		return false, ErrInvalid
	}
	var scan pgquery.ScanResult
	if err := proto.Unmarshal(encoded, &scan); err != nil {
		return false, ErrInvalid
	}
	for _, token := range scan.Tokens {
		if token.Token == pgquery.Token_RETURNING {
			return true, nil
		}
	}
	return false, nil
}
