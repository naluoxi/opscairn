package dbworkspace

import (
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/pingcap/tidb/pkg/parser/ast"
)

var (
	ErrDDLUnavailable = errors.New("object definition unavailable")
	ErrDDLTooLarge    = errors.New("object definition exceeds the metadata limit")
)

type metadataQuery func(statement string, args ...any) (Result, error)

var mysqlDDLCollation = regexp.MustCompile("(?i)\\b(COLLATE(?:[ \\t]*=[ \\t]*|[ \\t]+))(`[a-z0-9_]+`|[a-z0-9_]+)")

func validDDLName(name string) bool {
	return utf8.ValidString(name) && !strings.ContainsRune(name, 0)
}

// objectDDL is called only on the existing authorized metadata transaction.
func objectDDL(engine, schema, table string, read metadataQuery) (Result, error) {
	var result Result
	var err error

	switch engine {
	case "postgres":
		// Deparsers qualify dependencies outside pg_catalog. SQL literals are
		// emitted for the normal PostgreSQL string-literal mode.
		if _, err := read(`SELECT pg_catalog.set_config('search_path','pg_catalog, pg_temp',true),
			pg_catalog.set_config('standard_conforming_strings','on',true)`); err != nil {
			return Result{}, err
		}
		result, err = read(postgresObjectDDL, schema, table)
	case "mysql", "mariadb":
		// The same catalog visibility as the tree applies before the native
		// SHOW CREATE privilege check. Foreign storage engines can embed a
		// remote connection string in their table definitions.
		object, err := read(`SELECT TABLE_TYPE FROM information_schema.TABLES
			WHERE TABLE_SCHEMA=? AND TABLE_NAME=?
			AND TABLE_SCHEMA NOT IN ('information_schema','performance_schema','mysql','sys')
			AND (TABLE_TYPE='VIEW' OR (TABLE_TYPE IN ('BASE TABLE','SYSTEM VERSIONED')
			  AND ENGINE IN ('InnoDB','MyISAM','MEMORY','Aria','CSV','ARCHIVE','BLACKHOLE')))`, schema, table)
		if err != nil {
			return Result{}, err
		}
		if len(object.Rows) != 1 || len(object.Rows[0]) != 1 || object.Rows[0][0] == nil {
			return Result{}, ErrDDLUnavailable
		}
		kind := "TABLE"
		if *object.Rows[0][0] == "VIEW" {
			kind = "VIEW"
		}
		result, err = read("SHOW CREATE " + kind + " " + mysqlQuoteIdentifier(schema) + "." + mysqlQuoteIdentifier(table))
		result, err = completeObjectDDL(result, 1, err)
		if err == nil && kind == "TABLE" && !mysqlLocalTableDDL(*result.Rows[0][0]) {
			return Result{}, ErrDDLUnavailable
		}
		return result, err
	case "oracle":
		result, err = read(`SELECT SYS.DBMS_METADATA.GET_DDL(o.OBJECT_TYPE,o.OBJECT_NAME,o.OWNER) AS "ddl"
			FROM SYS.ALL_OBJECTS o
			WHERE o.OWNER=:1 AND o.OBJECT_NAME=:2 AND o.OBJECT_TYPE IN ('TABLE','VIEW')
			AND o.OWNER NOT IN ('SYS','SYSTEM') AND o.SUBOBJECT_NAME IS NULL
			AND NOT EXISTS (SELECT 1 FROM SYS.ALL_EXTERNAL_TABLES t
			  WHERE t.OWNER=o.OWNER AND t.TABLE_NAME=o.OBJECT_NAME)
			AND ROWNUM=1`, schema, table)
	default:
		return Result{}, ErrDDLUnavailable
	}
	return completeObjectDDL(result, 0, err)
}

// Check the returned definition as well as the earlier catalog row. A
// concurrent replacement must not expose an external engine's connection
// options between the two reads. The SQL returned to the user stays native.
func mysqlLocalTableDDL(definition string) bool {
	// The parser's collation registry does not include every MariaDB variant.
	// Collation names do not affect the storage/connection option check.
	statements, err := mysqlStatements(mysqlDDLCollation.ReplaceAllString(definition, "${1}utf8mb4_bin"))
	if err != nil || len(statements) != 1 {
		return false
	}
	create, ok := statements[0].(*ast.CreateTableStmt)
	if !ok {
		return false
	}
	local := false
	for _, option := range create.Options {
		switch option.Tp {
		case ast.TableOptionConnection, ast.TableOptionPassword:
			return false
		case ast.TableOptionEngine:
			switch strings.ToUpper(option.StrValue) {
			case "INNODB", "MYISAM", "MEMORY", "ARIA", "CSV", "ARCHIVE", "BLACKHOLE":
				local = true
			default:
				return false
			}
		}
	}
	return local
}

func completeObjectDDL(result Result, column int, err error) (Result, error) {
	if err != nil {
		if errors.Is(err, ErrRemote) {
			return Result{}, ErrDDLUnavailable
		}
		return Result{}, err
	}
	if result.Truncated {
		return Result{}, ErrDDLTooLarge
	}
	if len(result.Rows) != 1 || len(result.Rows[0]) <= column || result.Rows[0][column] == nil {
		return Result{}, ErrDDLUnavailable
	}
	definition := result.Rows[0][column]
	if strings.TrimSpace(*definition) == "" {
		return Result{}, ErrDDLUnavailable
	}
	return Result{Columns: []string{"ddl"}, Rows: [][]*string{{definition}}}, nil
}
