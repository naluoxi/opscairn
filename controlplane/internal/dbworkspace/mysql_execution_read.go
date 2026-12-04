package dbworkspace

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

// mysqlReadGuard pins source MDL on the original connection. Empty temporary
// LIKE copies do not evaluate user rows and do not implicitly commit. Their
// source locks last through this connection's transaction; no second session
// can lose protection independently before the requested SQL resolves.
// This needs CREATE TEMPORARY TABLES and supports permanent InnoDB tables only.
type mysqlReadGuard struct {
	session *executionDatabaseSession
	tables  []string
}

func (g *mysqlReadGuard) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	failed := false
	if len(g.tables) > 0 {
		_, err := g.session.conn.ExecContext(ctx, "DROP TEMPORARY TABLE "+strings.Join(g.tables, ","))
		failed = err != nil
	}
	if !failed {
		_, err := g.session.mySQLFacts(ctx, "")
		failed = err != nil
	}
	if failed {
		g.session.invalidate()
		return ErrRemote
	}
	return nil
}

func (s *executionDatabaseSession) mysqlReadError(err error) error {
	if errors.Is(err, ErrQueryCapability) || errors.Is(err, ErrSQLSecret) || errors.Is(err, ErrSQLResourceScope) {
		return err
	}
	var native *jdbcworker.Failure
	if errors.As(err, &native) && native.Result.Known && native.Result.Code == "jdbc_sql_error" && native.Result.VendorCode != 1205 && native.Result.VendorCode != 1213 {
		return ErrQueryCapability
	}
	s.invalidate()
	return ErrRemote
}

func (s *executionDatabaseSession) mySQLReadFacts(ctx context.Context, statement string, facts ExecutionSQLFacts) (ExecutionSQLFacts, *mysqlReadGuard, error) {
	_, objects, code := mysqlQueryObjectPlan(statement, false)
	if code != "" || len(objects.tables) == 0 {
		return facts, nil, nil
	}
	if mysqlSystemDatabase(facts.Database) {
		return facts, nil, ErrSQLSecret
	}
	// Do not introduce an automatic RW transaction or change native autocommit
	// for object protection. Standalone reads keep their existing query path.
	if !s.mysql.manual {
		return facts, nil, ErrQueryCapability
	}
	for _, table := range objects.tables {
		if table.schema != "" && table.schema != facts.Database {
			return facts, nil, ErrSQLResourceScope
		}
		if err := mysqlPermanentReadName(ctx, s.conn, facts.Database, table.name); err != nil {
			return facts, nil, s.mysqlReadError(err)
		}
	}
	guard := &mysqlReadGuard{session: s}
	fail := func(err error) (ExecutionSQLFacts, *mysqlReadGuard, error) {
		if guard.close() != nil {
			return facts, nil, ErrRemote
		}
		return facts, nil, s.mysqlReadError(err)
	}
	seen := make(map[mysqlQueryTable]bool)
	var proof []any
	for _, table := range objects.tables {
		table.schema, table.alias = facts.Database, ""
		if seen[table] {
			continue
		}
		seen[table] = true
		nonce := make([]byte, 16)
		if _, err := rand.Read(nonce); err != nil {
			return fail(err)
		}
		temporary := mysqlQuoteIdentifier(facts.Database) + "." + mysqlQuoteIdentifier("__opscairn_read_"+hex.EncodeToString(nonce))
		fixed := "CREATE TEMPORARY TABLE " + temporary + " LIKE " + mysqlQuoteIdentifier(facts.Database) + "." + mysqlQuoteIdentifier(table.name)
		if _, err := s.conn.ExecContext(ctx, fixed); err != nil {
			return fail(err)
		}
		guard.tables = append(guard.tables, temporary)
		// LIKE accepts base tables only. Check the actual pinned source, excluding
		// generated expressions and secrets, before the requested read executes.
		var part []any
		var err error
		if strings.Contains(strings.ToLower(s.mysql.version), "mariadb") {
			// MariaDB11.8 catalog reads preserve the read view and its native
			// collation names need not be accepted by the MySQL DDL parser.
			part, err = mysqlReadTableFacts(ctx, s.conn, table)
		} else {
			var definition string
			_, definition, err = mysqlReadDefinition(ctx, s.conn, table.schema, table.name)
			if err == nil {
				part, err = mysqlDDLReadFacts(definition, table)
			}
		}
		if err != nil {
			return fail(err)
		}
		proof = append(proof, part)
	}
	encoded, _ := json.Marshal([]any{facts.Fingerprint, proof})
	digest := sha256.Sum256(encoded)
	facts.Fingerprint = hex.EncodeToString(digest[:])
	facts.Automatic, facts.Code = true, ""
	return facts, guard, nil
}

func mysqlPermanentReadName(ctx context.Context, conn *sql.Conn, database, table string) error {
	_, _, err := mysqlReadDefinition(ctx, conn, database, table)
	return err
}

// SHOW CREATE and the fixed LIKE operation do not open an InnoDB consistent
// read view. INFORMATION_SCHEMA table/column SELECTs do on MySQL8.4, so its
// original execution connection uses this descriptor instead of catalog reads.
func mysqlReadDefinition(ctx context.Context, conn *sql.Conn, database, table string) (string, string, error) {
	rows, err := conn.QueryContext(ctx, "SHOW CREATE TABLE "+mysqlQuoteIdentifier(database)+"."+mysqlQuoteIdentifier(table))
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil || len(columns) != 2 || !rows.Next() {
		return "", "", ErrQueryCapability
	}
	var name, definition string
	if err := rows.Scan(&name, &definition); err != nil || !strings.HasPrefix(strings.ToUpper(definition), "CREATE TABLE ") || rows.Next() || rows.Err() != nil {
		return "", "", ErrQueryCapability
	}
	return name, definition, nil
}

// Parse the pinned server descriptor without executing it. Unknown/versioned
// syntax fails closed. The proof excludes volatile AUTO_INCREMENT counters and
// raw defaults/comments; no descriptor text is sent to the model.
func mysqlDDLReadFacts(definition string, table mysqlQueryTable) ([]any, error) {
	parts, err := mysqlStatements(definition)
	if err != nil || len(parts) != 1 {
		return nil, ErrQueryCapability
	}
	create, ok := parts[0].(*ast.CreateTableStmt)
	if !ok || create.Table == nil || create.Table.Name.O != table.name || create.Table.Schema.O != "" && create.Table.Schema.O != table.schema || create.TemporaryKeyword != ast.TemporaryNone || create.Select != nil || create.ReferTable != nil || create.Partition != nil || len(create.Cols) == 0 || len(create.Cols) > 4096 {
		return nil, ErrQueryCapability
	}
	engine := ""
	var options []string
	for _, option := range create.Options {
		switch option.Tp {
		case ast.TableOptionEngine:
			engine = strings.ToUpper(option.StrValue)
		case ast.TableOptionCharset, ast.TableOptionCollate:
			options = append(options, option.StrValue)
		}
	}
	if engine != "INNODB" {
		return nil, ErrQueryCapability
	}
	var columns [][3]string
	for _, column := range create.Cols {
		var attributes []string
		for _, option := range column.Options {
			if option.Tp == ast.ColumnOptionGenerated {
				return nil, ErrQueryCapability
			}
			if option.Tp == ast.ColumnOptionDefaultValue {
				if _, literal := option.Expr.(ast.ValueExpr); !literal {
					return nil, ErrQueryCapability
				}
			}
			switch option.Tp {
			case ast.ColumnOptionDefaultValue, ast.ColumnOptionComment, ast.ColumnOptionOnUpdate:
			case ast.ColumnOptionCollate:
				attributes = append(attributes, "collate:"+option.StrValue)
			default:
				attributes = append(attributes, fmt.Sprint(option.Tp))
			}
		}
		name := column.Name.Name.O
		columns = append(columns, [3]string{name, column.Tp.String(), strings.Join(attributes, ",")})
	}
	return []any{table.schema, table.name, engine, options, columns}, nil
}

func mysqlReadTableFacts(ctx context.Context, conn *sql.Conn, table mysqlQueryTable) ([]any, error) {
	var kind, engine string
	if err := conn.QueryRowContext(ctx, "SELECT TABLE_TYPE,COALESCE(ENGINE,'') FROM information_schema.TABLES WHERE BINARY TABLE_SCHEMA=BINARY ? AND BINARY TABLE_NAME=BINARY ?", table.schema, table.name).Scan(&kind, &engine); err != nil {
		return nil, err
	}
	if kind != "BASE TABLE" || engine != "InnoDB" {
		return nil, ErrQueryCapability
	}
	rows, err := conn.QueryContext(ctx, "SELECT COLUMN_NAME,EXTRA FROM information_schema.COLUMNS WHERE BINARY TABLE_SCHEMA=BINARY ? AND BINARY TABLE_NAME=BINARY ? ORDER BY ORDINAL_POSITION", table.schema, table.name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var columns [][2]string
	for rows.Next() {
		var name, extra string
		if err := rows.Scan(&name, &extra); err != nil {
			return nil, err
		}
		columns = append(columns, [2]string{name, extra})
		if len(columns) > 4096 || strings.Contains(strings.ToUpper(extra), "GENERATED") {
			return nil, ErrQueryCapability
		}
	}
	if rows.Err() != nil {
		return nil, rows.Err()
	}
	if len(columns) == 0 {
		return nil, ErrQueryCapability
	}
	return []any{table.schema, table.name, kind, engine, columns}, nil
}
