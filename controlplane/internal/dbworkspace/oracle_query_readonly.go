package dbworkspace

import (
	"context"
	"database/sql"
	"strings"

	"github.com/antlr4-go/antlr/v4"
	"github.com/bytebase/parser/plsql"
)

// SYS catalog projections retain their original restricted columns. Business
// SELECTs use native READ ONLY as an AS IS boundary, not a no-effects proof.
var oracleQueryCatalogColumns = map[string]string{
	"DUAL":            "DUMMY",
	"ALL_OBJECTS":     "OWNER OBJECT_NAME OBJECT_TYPE OBJECT_ID STATUS",
	"ALL_TABLES":      "OWNER TABLE_NAME NUM_ROWS LAST_ANALYZED TABLESPACE_NAME TEMPORARY PARTITIONED",
	"ALL_TAB_COLUMNS": "OWNER TABLE_NAME COLUMN_NAME DATA_TYPE NULLABLE COLUMN_ID DATA_LENGTH DATA_PRECISION DATA_SCALE CHAR_LENGTH",
	"ALL_INDEXES":     "OWNER INDEX_NAME TABLE_OWNER TABLE_NAME UNIQUENESS INDEX_TYPE STATUS",
	"ALL_IND_COLUMNS": "INDEX_OWNER INDEX_NAME TABLE_OWNER TABLE_NAME COLUMN_NAME COLUMN_POSITION",
}

func oracleQueryPlan(statement string) (oracleStatement, string) {
	parts, err := oracleStatements(statement)
	if err != nil || len(parts) != 1 || !parts[0].Query || parts[0].Denied || parts[0].Control != "" {
		return oracleStatement{}, "sql_query_capability_unavailable"
	}
	part := parts[0]
	if code := oracleAIAdmission(statement, false); code != "" {
		return part, code
	}
	business, catalog, locked := false, false, false
	walkOracle(part.node, func(node antlr.Tree) {
		switch value := node.(type) {
		case *plsql.Tableview_nameContext:
			if value.Identifier() != nil && value.Id_expression() != nil && oracleIdentifier(value.Identifier().GetText()) == "SYS" {
				catalog = catalog || oracleIdentifier(value.Id_expression().GetText()) != "DUAL"
			} else {
				business = true
			}
		case *plsql.For_update_clauseContext:
			locked = true
		}
	})
	if locked {
		return part, "sql_query_capability_unavailable"
	}
	if business && !catalog {
		// VPD, views and functions may commit autonomous effects despite the
		// outer READ ONLY transaction. The user explicitly accepts this risk;
		// do not require object/effect proofs or silently switch to execute.
		return part, ""
	}
	tables, blocks := 0, 0
	name := ""
	unsupported, secret := false, false
	walkOracle(part.node, func(node antlr.Tree) {
		switch value := node.(type) {
		case *plsql.Tableview_nameContext:
			tables++
			if value.Identifier() == nil || value.Id_expression() == nil || oracleIdentifier(value.Identifier().GetText()) != "SYS" || value.AT_SIGN() != nil || value.Partition_extension_clause() != nil || value.Xmltable() != nil {
				unsupported = true
				return
			}
			name = oracleIdentifier(value.Id_expression().GetText())
			unsupported = unsupported || oracleQueryCatalogColumns[name] == ""
		case *plsql.Query_blockContext:
			blocks++
		case *plsql.For_update_clauseContext, *plsql.Standard_functionContext, *plsql.Other_functionContext:
			unsupported = true
		case *plsql.IdentifierContext:
			secret = secret || sqlSecretIdentifier(oracleIdentifier(value.GetText()))
		case antlr.TerminalNode:
			if value.GetSymbol().GetTokenType() == plsql.PlSqlLexerAT_SIGN {
				unsupported = true
			}
		}
	})
	if secret {
		return part, "sql_secret_channel_required"
	}
	if unsupported || tables != 1 || blocks != 1 {
		return part, "sql_query_capability_unavailable"
	}
	columns := strings.Fields(oracleQueryCatalogColumns[name])
	walkOracle(part.node, func(node antlr.Tree) {
		switch value := node.(type) {
		case *plsql.General_elementContext:
			// Reject routines without parentheses too: a bare unknown name can
			// resolve to a zero-argument function rather than a column in Oracle.
			field := oracleIdentifier(value.GetText())
			found := false
			for _, column := range columns {
				found = found || field == column
			}
			unsupported = unsupported || !found
		case *plsql.Selected_listContext:
			unsupported = unsupported || value.ASTERISK() != nil
		case *plsql.Select_list_elementsContext:
			unsupported = unsupported || value.Table_wild() != nil
		}
	})
	if unsupported {
		return part, "sql_query_capability_unavailable"
	}
	return part, ""
}

func guardedOracleQuery(ctx context.Context, db *sql.DB, statement string, check func(context.Context) error) (result Result, err error) {
	part, code := oracleQueryPlan(statement)
	if code != "" {
		if code == "sql_secret_channel_required" {
			return result, ErrSQLSecret
		}
		return result, ErrQueryCapability
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return result, err
	}
	defer conn.Close()
	read, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer read.Rollback()
	var isDBA string
	if err := conn.QueryRowContext(ctx, "SELECT SYS_CONTEXT('USERENV','ISDBA') FROM SYS.DUAL").Scan(&isDBA); err != nil || isDBA != "FALSE" {
		return result, ErrQueryCapability
	}
	if check != nil {
		if err := check(ctx); err != nil {
			return result, err
		}
	}
	err = conn.Raw(func(raw any) error {
		original, ok := raw.(*jdbcOracleConn)
		if !ok {
			return ErrJDBCAdmission
		}
		budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
		var runErr error
		result, runErr = oracleJDBCResult(ctx, original.session, part, &budget)
		return runErr
	})
	if rollbackErr := read.Rollback(); rollbackErr != nil {
		return result, ErrRemote
	}
	result.TransactionState = "rollback_acknowledged"
	return result, err
}
