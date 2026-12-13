package dbworkspace

import (
	"strings"

	"github.com/antlr4-go/antlr/v4"
	"github.com/bytebase/parser/plsql"
)

func oracleIdentifier(text string) string {
	if len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"' {
		return strings.ReplaceAll(text[1:len(text)-1], `""`, `"`)
	}
	return strings.ToUpper(text)
}

func walkOracle(node antlr.Tree, visit func(antlr.Tree)) {
	visit(node)
	for i := 0; i < node.GetChildCount(); i++ {
		walkOracle(node.GetChild(i), visit)
	}
}

func oracleAIAdmission(statement string, full bool) string {
	parts, err := oracleStatements(statement)
	if err != nil {
		return "sql_capability_unavailable"
	}
	for _, part := range parts {
		if part.Control != "" {
			return "sql_transaction_tool_required"
		}
		if part.Denied {
			return "sql_capability_unavailable"
		}
		if full {
			continue
		}
		catalog, wildcard := false, false
		code := ""
		walkOracle(part.node, func(node antlr.Tree) {
			switch value := node.(type) {
			case *plsql.Selected_listContext:
				wildcard = wildcard || value.ASTERISK() != nil
			case *plsql.Select_list_elementsContext:
				wildcard = wildcard || value.Table_wild() != nil
			case *plsql.Tableview_nameContext:
				if value.Identifier() != nil && value.Id_expression() != nil {
					schema := oracleIdentifier(value.Identifier().GetText())
					name := oracleIdentifier(value.Id_expression().GetText())
					catalog = catalog || schema == "SYS"
					if schema == "SYSTEM" || schema == "SYS" && oracleQueryCatalogColumns[name] == "" {
						code = "sql_resource_scope_unavailable"
					}
				}
			case antlr.TerminalNode:
				if value.GetSymbol().GetTokenType() == plsql.PlSqlLexerAT_SIGN && code == "" {
					code = "sql_resource_scope_unavailable"
				}
			}
		})
		if code != "" {
			return code
		}
		if catalog && wildcard {
			return "sql_query_capability_unavailable"
		}
	}
	return ""
}
