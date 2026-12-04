package dbworkspace

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"

	"github.com/pingcap/tidb/pkg/parser/ast"
)

type mysqlQueryTable struct {
	schema string
	name   string
	alias  string
}

type mysqlQueryObjects struct {
	tables      []mysqlQueryTable
	lockEffect  bool
	secret      bool
	unsupported bool
}

func (v *mysqlQueryObjects) Enter(node ast.Node) (ast.Node, bool) {
	switch n := node.(type) {
	case *ast.WithClause, *ast.MatchAgainst:
		v.unsupported = true
	case *ast.TableSource:
		if table, ok := n.Source.(*ast.TableName); ok {
			v.tables = append(v.tables, mysqlQueryTable{table.Schema.O, table.Name.O, n.AsName.O})
		} else {
			v.unsupported = true
		}
	case *ast.FuncCallExpr:
		if n.Schema.O == "" {
			switch n.FnName.L {
			case "get_lock", "release_lock", "release_all_locks",
				"service_get_read_locks", "service_get_write_locks", "service_release_locks":
				v.lockEffect = true
			}
		}
	case *ast.VariableExpr:
		v.secret = v.secret || mysqlSecretVariable(n.Name)
	case *ast.TableName:
		if mysqlSystemDatabase(n.Schema.L) {
			v.secret = true
		}
	}
	return node, v.lockEffect
}

func (v *mysqlQueryObjects) Leave(node ast.Node) (ast.Node, bool) { return node, true }

func mysqlSystemDatabase(name string) bool {
	switch strings.ToLower(name) {
	case "mysql", "sys", "information_schema", "performance_schema":
		return true
	}
	return false
}

func mysqlSecretVariable(name string) bool {
	return sqlSecretIdentifier(name) || strings.EqualFold(name, "wsrep_sst_auth")
}

func mysqlQueryObjectPlan(statement string, allowLockStatus bool) (ast.StmtNode, mysqlQueryObjects, string) {
	var objects mysqlQueryObjects
	parts, err := mysqlStatements(statement)
	if err != nil || len(parts) != 1 {
		return nil, objects, "sql_query_capability_unavailable"
	}
	switch parts[0].(type) {
	case *ast.SelectStmt, *ast.SetOprStmt:
	default:
		return nil, objects, "sql_query_capability_unavailable"
	}
	parts[0].Accept(&objects)
	if objects.lockEffect {
		return nil, objects, "sql_read_only_side_effect"
	}
	if objects.secret {
		return nil, objects, "sql_secret_channel_required"
	}
	if !mysqlReadOnly(parts[0], allowLockStatus) || objects.unsupported || len(objects.tables) > 8 {
		return nil, objects, "sql_query_capability_unavailable"
	}
	return parts[0], objects, ""
}

func mysqlQuoteIdentifier(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

func validateIndependentMySQLQuery(database, statement string) error {
	_, objects, code := mysqlQueryObjectPlan(statement, true)
	switch {
	case code == "sql_secret_channel_required" || mysqlSystemDatabase(database):
		return ErrSQLSecret
	case code != "":
		return independentQueryError(code)
	}
	for _, table := range objects.tables {
		if table.schema != "" && table.schema != database {
			return ErrSQLResourceScope
		}
	}
	return nil
}

// guardedMySQLQuery owns a fresh physical connection. Its explicit READ locks
// pin the checked names/definitions through execution, while the session's
// native READ ONLY default survives LOCK TABLES' implicit transaction boundary.
// Never use this path on an existing execution/manual transaction.
func guardedMySQLQuery(ctx context.Context, db *sql.DB, database, statement string, check func(context.Context) error) (result Result, err error) {
	return guardedMySQLQueryWithBudget(ctx, db, database, statement, check, &resultBudget{rows: MaxRows, bytes: MaxBytes})
}

func guardedMySQLQueryWithBudget(ctx context.Context, db *sql.DB, database, statement string, check func(context.Context) error, budget *resultBudget) (result Result, err error) {
	node, objects, code := mysqlQueryObjectPlan(statement, true)
	if code != "" || mysqlSystemDatabase(database) {
		if code == "sql_secret_channel_required" || mysqlSystemDatabase(database) {
			return result, ErrSQLSecret
		}
		return result, independentQueryError(code)
	}
	if len(objects.tables) == 0 {
		_, err = executeMySQLAutomaticWithBudget(ctx, db, "", preparedSQL{SQL: statement, ReadOnly: true}, &result, budget, check)
		return result, err
	}
	locks := make([]string, 0, len(objects.tables))
	seen := make(map[mysqlQueryTable]bool)
	for index := range objects.tables {
		table := &objects.tables[index]
		if table.schema == "" {
			table.schema = database
		}
		if table.schema != database {
			return result, ErrSQLResourceScope
		}
		if seen[*table] {
			continue
		}
		seen[*table] = true
		lock := mysqlQuoteIdentifier(table.schema) + "." + mysqlQuoteIdentifier(table.name)
		if table.alias != "" {
			lock += " AS " + mysqlQuoteIdentifier(table.alias)
		}
		locks = append(locks, lock+" READ")
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return result, err
	}
	defer conn.Close()
	// Closing this dedicated connection releases both read locks and any
	// transaction after cancellation. No pool reuse or SQL cleanup replay.
	defer conn.Raw(func(any) error { return driver.ErrBadConn })
	for _, fixed := range []string{"SET SESSION TRANSACTION READ ONLY", "SET autocommit=0", "LOCK TABLES " + strings.Join(locks, ", ")} {
		if _, err = conn.ExecContext(ctx, fixed); err != nil {
			return result, ErrQueryCapability
		}
	}
	for table := range seen {
		if _, err = mysqlReadTableFacts(ctx, conn, table); err != nil {
			if errors.Is(err, ErrSQLSecret) {
				return result, err
			}
			return result, ErrQueryCapability
		}
	}
	if check != nil {
		if err = check(ctx); err != nil {
			return result, err
		}
	}
	// Observe the server's session defaults, not an invented IN_TRANS state.
	// The native READ ONLY default applies to the following implicit storage
	// transaction; requested SQL cannot change it or release these read locks.
	before, stateErr := mysqlSessionSettings(ctx, conn)
	if stateErr != nil || !before.DefaultReadOnly || before.Automatic {
		return result, ErrQueryCapability
	}
	if check != nil {
		if err = check(ctx); err != nil {
			return result, err
		}
	}
	result, err = mysqlResultOnConn(ctx, conn, conn, node, budget)
	result.StatementCount = 1
	result.ServerVersion = before.ServerVersion
	state, stateErr := mysqlSessionSettings(ctx, conn)
	if stateErr != nil || !state.DefaultReadOnly || state.Automatic {
		return Result{}, ErrRemote
	}
	if err != nil {
		return result, err
	}
	if err = rollbackReadOnly(conn); err == nil {
		result.TransactionState = "rollback_acknowledged"
	}
	return result, err
}
