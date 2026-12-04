package dbworkspace

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/antlr4-go/antlr/v4"
	"github.com/bytebase/parser/plsql"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

var (
	ErrGridReadonly = errors.New("此结果无法可靠定位可编辑的基表行")
	ErrGridConflict = errors.New("数据或事务已变化，本次修改未保存。请重新查询后核对")
	ErrGridStale    = errors.New("结果页版本已变化，请核实数据后重新查询")
	ErrGridUnknown  = errors.New("保存结果未确认，请核实数据库状态；不会自动重试")
	ErrGridRejected = errors.New("数据库拒绝本次修改，本批已撤销。请检查字段类型和约束")
)

// MySQL deadlocks and MariaDB snapshot write conflicts may end the
// entire transaction. A missing savepoint alone does not prove rollback.
var errGridEngineRollback = errors.New("database reported transaction rollback")
var ErrGridTxnRolledBack = errors.New("数据库已因并发冲突回滚整个事务，包括此前未提交的修改")

func gridWriteError(engine string, err error) error {
	if isMySQL(engine) {
		var vendor int
		var native *mysqldriver.MySQLError
		var worker *jdbcworker.Failure
		if errors.As(err, &native) {
			vendor = int(native.Number)
		}
		if errors.As(err, &worker) && worker.Result.Known && worker.Result.Code == "jdbc_sql_error" {
			vendor = int(worker.Result.VendorCode)
		}
		if vendor == 1213 || engine == "mariadb" && vendor == 1020 {
			return errGridEngineRollback
		}
	}
	return ErrGridRejected
}

// This is an optional capability of an already executed result. The SQL
// parser and driver origins used by InsertTarget have already verified one
// direct projection. Apply the stricter update rules independently.
func gridSelect(engine, statement string, manual bool) bool {
	switch engine {
	case "postgres":
		roots, err := aiSQLRoots(statement)
		if err != nil || len(roots) != 1 {
			return false
		}
		node, ok := roots[0]["SelectStmt"].(map[string]any)
		return ok && node["distinctClause"] == nil && node["groupClause"] == nil &&
			node["havingClause"] == nil && node["windowClause"] == nil && (manual || node["lockingClause"] == nil)
	case "mysql", "mariadb":
		nodes, err := mysqlStatements(statement)
		if err != nil || len(nodes) != 1 {
			return false
		}
		n, ok := nodes[0].(*ast.SelectStmt)
		return ok && !n.Distinct && n.GroupBy == nil && n.Having == nil && len(n.WindowSpecs) == 0 &&
			n.SelectIntoOpt == nil && n.With == nil && (manual || n.LockInfo == nil || n.LockInfo.LockType == ast.SelectLockNone)
	case "oracle":
		nodes, err := oracleStatements(statement)
		if err != nil || len(nodes) != 1 || !nodes[0].Query {
			return false
		}
		simple := true
		walkOracle(nodes[0].node, func(tree antlr.Tree) {
			switch n := tree.(type) {
			case *plsql.Query_blockContext:
				if n.DISTINCT() != nil || n.UNIQUE() != nil || n.Group_by_clause() != nil || n.Hierarchical_query_clause() != nil || n.Model_clause() != nil {
					simple = false
				}
			case *plsql.For_update_clauseContext:
				if !manual {
					simple = false
				}
			}
		})
		return simple
	}
	return false
}

type gridColumn struct {
	name, kind    string
	key, writable bool
}

type gridLayout struct {
	object  string
	columns []gridColumn
}

type gridNative interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

type gridDB struct {
	postgresWireText bool
	engine           string
	native           gridNative
	jdbc             *jdbcworker.Session
}

func (g gridDB) marker(index int) string {
	if g.jdbc != nil {
		return "?"
	}
	if g.engine == "postgres" {
		return fmt.Sprintf("$%d", index)
	}
	return "?"
}

func gridParameters(args []any) []jdbcworker.Parameter {
	params := make([]jdbcworker.Parameter, len(args))
	for i, v := range args {
		if v == nil {
			params[i].Kind = jdbcworker.Null
			continue
		}
		params[i] = jdbcworker.Parameter{Kind: jdbcworker.Text, Data: []byte(v.(string))}
	}
	return params
}

func (g gridDB) query(ctx context.Context, query string, args ...any) (Result, error) {
	var r Result
	var err error
	if g.jdbc != nil {
		var native jdbcworker.Result
		native, err = g.jdbc.Execute(ctx, query, gridParameters(args), jdbcworker.Limits{Rows: MaxRows, CellBytes: MaxCellBytes, ResultBytes: MaxBytes})
		if err == nil {
			r, err = collectJDBC(native, &resultBudget{rows: MaxRows, bytes: MaxBytes})
		}
	} else {
		var rows *sql.Rows
		rows, err = g.native.QueryContext(ctx, query, args...)
		if err == nil {
			r, err = collect(rows)
		}
	}
	if err == nil && r.Truncated {
		err = ErrGridReadonly
	}
	return r, err
}

func (g gridDB) exec(ctx context.Context, query string, args ...any) (int64, error) {
	if g.jdbc != nil {
		result, err := g.jdbc.Execute(ctx, query, gridParameters(args), jdbcworker.Limits{})
		return result.Affected, err
	}
	r, err := g.native.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

func gridIdentifier(engine, name string) string {
	if isMySQL(engine) {
		return mysqlQuoteIdentifier(name)
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func gridTable(engine string, target *InsertTarget) string {
	return gridIdentifier(engine, target.Schema) + "." + gridIdentifier(engine, target.Table)
}

// Read key membership from the catalog, including every composite key column,
// rather than trusting client names, a unique-looking alias or result order.
func (g gridDB) layout(ctx context.Context, target *InsertTarget) (gridLayout, error) {
	var layout gridLayout
	var query string
	a, b := g.marker(1), g.marker(2)
	switch g.engine {
	case "postgres":
		query = `SELECT t.oid::text,a.attname,CASE WHEN y.typnamespace='pg_catalog'::regnamespace THEN y.typname ELSE 'unsupported' END,
            CASE WHEN a.attnum = ANY(k.conkey) THEN '1' ELSE '0' END,
            CASE WHEN a.attgenerated='' AND a.attidentity='' THEN '1' ELSE '0' END
            FROM pg_catalog.pg_class t JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
            JOIN pg_catalog.pg_constraint k ON k.conrelid=t.oid AND k.contype='p' AND NOT k.condeferrable
            JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attnum>0 AND NOT a.attisdropped
            JOIN pg_catalog.pg_type y ON y.oid=a.atttypid
            WHERE t.relkind='r' AND t.relpersistence='p' AND n.nspname=` + a + ` AND t.relname=` + b + `
            AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i WHERE i.inhparent=t.oid)
            ORDER BY a.attnum`
	case "mysql", "mariadb":
		query = `SELECT t.TABLE_NAME,c.COLUMN_NAME,c.DATA_TYPE,
            CASE WHEN EXISTS (SELECT 1 FROM information_schema.STATISTICS k WHERE k.TABLE_SCHEMA=t.TABLE_SCHEMA AND k.TABLE_NAME=t.TABLE_NAME AND k.INDEX_NAME='PRIMARY' AND k.COLUMN_NAME=c.COLUMN_NAME) THEN '1' ELSE '0' END,
            CASE WHEN c.EXTRA LIKE '%VIRTUAL GENERATED%' OR c.EXTRA LIKE '%STORED GENERATED%' OR c.EXTRA LIKE '%PERSISTENT GENERATED%' OR c.EXTRA LIKE '%auto_increment%' THEN '0' ELSE '1' END
            FROM information_schema.TABLES t JOIN information_schema.COLUMNS c
            ON c.TABLE_SCHEMA=t.TABLE_SCHEMA AND c.TABLE_NAME=t.TABLE_NAME
            WHERE t.TABLE_TYPE='BASE TABLE' AND t.ENGINE='InnoDB' AND t.TABLE_SCHEMA=` + a + ` AND t.TABLE_NAME=` + b + `
            ORDER BY c.ORDINAL_POSITION`
	case "oracle":
		query = `SELECT TO_CHAR(o.OBJECT_ID),c.COLUMN_NAME,c.DATA_TYPE,
            CASE WHEN p.COLUMN_NAME IS NULL THEN '0' ELSE '1' END,
            CASE WHEN c.VIRTUAL_COLUMN='YES' THEN '0' ELSE '1' END
            FROM SYS.ALL_TAB_COLS c JOIN SYS.ALL_TABLES t ON t.OWNER=c.OWNER AND t.TABLE_NAME=c.TABLE_NAME
            JOIN SYS.ALL_OBJECTS o ON o.OWNER=t.OWNER AND o.OBJECT_NAME=t.TABLE_NAME AND o.OBJECT_TYPE='TABLE'
            LEFT JOIN (SELECT k.OWNER,k.TABLE_NAME,f.COLUMN_NAME FROM SYS.ALL_CONSTRAINTS k
              JOIN SYS.ALL_CONS_COLUMNS f ON f.OWNER=k.OWNER AND f.CONSTRAINT_NAME=k.CONSTRAINT_NAME
              WHERE k.CONSTRAINT_TYPE='P' AND k.STATUS='ENABLED' AND k.VALIDATED='VALIDATED' AND k.DEFERRABLE='NOT DEFERRABLE') p
              ON p.OWNER=c.OWNER AND p.TABLE_NAME=c.TABLE_NAME AND p.COLUMN_NAME=c.COLUMN_NAME
            WHERE t.TEMPORARY='N' AND t.OWNER=? AND t.TABLE_NAME=? ORDER BY c.COLUMN_ID`
	default:
		return layout, ErrGridReadonly
	}
	result, err := g.query(ctx, query, target.Schema, target.Table)
	if err != nil {
		return layout, err
	}
	byName := map[string]gridColumn{}
	keys := 0
	for _, row := range result.Rows {
		if len(row) != 5 || row[0] == nil || row[1] == nil || row[2] == nil || row[3] == nil || row[4] == nil {
			return layout, ErrGridReadonly
		}
		layout.object = *row[0]
		c := gridColumn{name: *row[1], kind: strings.ToLower(*row[2]), key: *row[3] == "1", writable: *row[4] == "1"}
		if c.key {
			keys++
			c.writable = false
		}
		byName[c.name] = c
	}
	if keys == 0 {
		return layout, ErrGridReadonly
	}
	writable := false
	for _, field := range target.Columns {
		c, ok := byName[field.Name]
		if !ok {
			return layout, ErrGridReadonly
		}
		switch c.kind {
		case "bool", "int2", "int4", "int8", "numeric", "decimal", "text", "varchar", "bpchar", "uuid", "smallint", "mediumint", "int", "integer", "bigint", "tinyint", "char", "tinytext", "mediumtext", "longtext", "number", "varchar2", "nvarchar2", "nchar":
		default:
			// Preserve these columns for display and conflict detection. Only
			// types with reliable parameter binding may identify or change rows.
			if c.key {
				return layout, ErrGridReadonly
			}
			c.writable = false
		}
		if c.key {
			keys--
		}
		writable = writable || c.writable
		layout.columns = append(layout.columns, c)
	}
	if keys != 0 || !writable {
		return layout, ErrGridReadonly
	}
	return layout, nil
}
