package operation

import (
	"encoding/json"
	"regexp"
	"strings"

	pgquery "github.com/wasilibs/go-pgquery"
	"github.com/wasilibs/go-pgquery/parser"

	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
)

// This checks the material being sent, not permission to execute it. A field or
// path named password is not a password value. Credential writes need both an
// actual SQL target and a supplied value; ambiguous structured SQL fails closed.
func reviewMaterialSecret(node any, depth int, engine, checkedSQL string) bool {
	if depth > 128 {
		return true
	}
	switch value := node.(type) {
	case map[string]any:
		for key, child := range value {
			if text, ok := child.(string); ok && (key == "sql" || key == "bound_sql") {
				if strings.TrimSpace(text) != "" {
					secret, parsed := reviewSQLSecretForEngine(engine, text)
					if !parsed || secret {
						return true
					}
				}
				continue
			}
			if secretExecutionField(key) && child != nil && child != "" {
				return true
			}
			if reviewMaterialSecret(child, depth+1, engine, checkedSQL) {
				return true
			}
		}
	case []any:
		for _, child := range value {
			if reviewMaterialSecret(child, depth+1, engine, checkedSQL) {
				return true
			}
		}
	case string:
		if checkedSQL != "" {
			value = strings.ReplaceAll(value, checkedSQL, "[SQL]")
		}
		if secret, parsed := reviewSQLSecretForEngine(engine, value); parsed {
			return secret
		}
		if reviewSQLWritePrefix.MatchString(value) {
			return true
		}
		if reviewPlainTextSecret(value) {
			return true
		}
		for _, match := range reviewInlineSQL.FindAllStringSubmatch(value, -1) {
			secret, parsed := reviewSQLSecretForEngine(engine, match[1])
			if secret || !parsed && reviewSQLWritePrefix.MatchString(match[1]) {
				return true
			}
		}
		// Original options and user instructions may contain fenced SQL. Do not
		// treat the surrounding prose or a harmless identifier as SQL by itself.
		var block []string
		inSQL := false
		for _, line := range strings.Split(value, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "```") {
				if inSQL {
					secret, parsed := reviewSQLSecretForEngine(engine, strings.Join(block, "\n"))
					if !parsed || secret {
						return true
					}
					inSQL, block = false, nil
				} else {
					language := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "```")))
					inSQL = language == "sql" || language == "pgsql" || language == "postgresql"
				}
				continue
			}
			if inSQL {
				block = append(block, line)
			}
		}
		if inSQL {
			secret, parsed := reviewSQLSecretForEngine(engine, strings.Join(block, "\n"))
			if !parsed || secret {
				return true
			}
		}
	}
	return false
}

var reviewQuotedAttribute = regexp.MustCompile(`['"]([A-Za-z_][A-Za-z0-9_.-]*)['"]\s*:\s*['"][^'"]+['"]`)
var reviewInlineSQL = regexp.MustCompile("`([^`]+)`")
var reviewSQLWritePrefix = regexp.MustCompile(`(?is)^\s*(?:INSERT\s+INTO\s|UPDATE\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_.]*)\s+SET\s|(?:ALTER|CREATE)\s+(?:ROLE|USER)\s)`)

func reviewPlainTextSecret(text string) bool {
	encoded, err := json.Marshal(map[string]string{"value": text})
	if err != nil || reviewURLCredentials.Match(encoded) {
		return true
	}
	_, redacted := redactExecutionData(encoded)
	if redacted {
		return true
	}
	// Non-JSON snippets (for example Python dictionaries) still contain an
	// actual key/value pair. Matching a name without its value never suffices.
	for _, match := range reviewQuotedAttribute.FindAllStringSubmatch(text, -1) {
		if reviewSecretSQLName(match[1]) {
			return true
		}
	}
	return false
}

func reviewSQLSecretForEngine(engine, statement string) (secret, parsed bool) {
	if engine == "mysql" || engine == "mariadb" {
		normalized, comments, ok := dbworkspace.MySQLCredentialReviewSQL(statement)
		if !ok {
			return false, false
		}
		for _, comment := range comments {
			if reviewSQLCommentSecret(comment) {
				return true, true
			}
		}
		statement = normalized
	}
	return reviewSQLSecret(statement)
}

func reviewSQLCommentSecret(comment string) bool {
	if reviewPlainTextSecret(comment) {
		return true
	}
	encoded, err := parser.ParseToJSON(comment)
	var tree any
	return err == nil && json.Unmarshal([]byte(encoded), &tree) == nil && reviewSQLSecretNode(tree)
}

func reviewSQLSecret(statement string) (secret, parsed bool) {
	if strings.TrimSpace(statement) == "" {
		return false, false
	}
	encoded, err := parser.ParseToJSON(statement)
	if err != nil {
		return false, false
	}
	var tree any
	if json.Unmarshal([]byte(encoded), &tree) != nil {
		return false, false
	}
	if reviewSQLSecretNode(tree) {
		return true, true
	}
	// Parsing intentionally drops comments; the transmitted request does not.
	// Use the PostgreSQL scanner so comment markers inside strings are data.
	scan, err := pgquery.Scan(statement)
	if err != nil {
		return false, false
	}
	for _, token := range scan.Tokens {
		kind := token.GetToken().String()
		if kind != "SQL_COMMENT" && kind != "C_COMMENT" {
			continue
		}
		start, end := int(token.GetStart()), int(token.GetEnd())
		if start < 0 || end < start || end > len(statement) {
			return false, false
		}
		comment := strings.TrimSpace(statement[start:end])
		comment = strings.TrimPrefix(comment, "--")
		comment = strings.TrimSuffix(strings.TrimPrefix(comment, "/*"), "*/")
		if reviewSQLCommentSecret(comment) {
			return true, true
		}
	}
	return false, true
}

func reviewSQLSecretNode(node any) bool {
	switch value := node.(type) {
	case []any:
		for _, child := range value {
			if reviewSQLSecretNode(child) {
				return true
			}
		}
	case map[string]any:
		if text, ok := value["sval"].(string); ok && reviewPlainTextSecret(text) {
			return true
		}
		for kind, child := range value {
			body, _ := child.(map[string]any)
			switch kind {
			case "DefElem":
				name, _ := body["defname"].(string)
				if reviewSecretSQLName(name) && reviewSQLSuppliedValue(body["arg"]) {
					return true
				}
			case "UpdateStmt", "OnConflictClause", "onConflictClause", "MergeWhenClause":
				targets, _ := body["targetList"].([]any)
				for _, target := range targets {
					wrapper, _ := target.(map[string]any)
					assignment, _ := wrapper["ResTarget"].(map[string]any)
					name, _ := assignment["name"].(string)
					if reviewSecretSQLName(name) && reviewSQLSuppliedValue(assignment["val"]) {
						return true
					}
				}
			case "InsertStmt":
				if reviewSQLSecretInsert(body) {
					return true
				}
			case "ColumnDef":
				name, _ := body["colname"].(string)
				if reviewSecretSQLName(name) {
					if reviewSQLSuppliedValue(body["raw_default"]) {
						return true
					}
					constraints, _ := body["constraints"].([]any)
					for _, item := range constraints {
						wrapper, _ := item.(map[string]any)
						constraint, _ := wrapper["Constraint"].(map[string]any)
						if constraint["contype"] == "CONSTR_DEFAULT" && reviewSQLSuppliedValue(constraint["raw_expr"]) {
							return true
						}
					}
				}
			case "VariableSetStmt":
				name, _ := body["name"].(string)
				if reviewSecretSQLName(name) && reviewSQLSuppliedValue(body["args"]) {
					return true
				}
			case "FuncCall":
				names, _ := body["funcname"].([]any)
				if len(names) != 0 {
					last, _ := names[len(names)-1].(map[string]any)
					name, _ := last["String"].(map[string]any)
					function, _ := name["sval"].(string)
					args, _ := body["args"].([]any)
					if strings.EqualFold(function, "set_config") && len(args) >= 2 && reviewSQLSuppliedValue(args[1]) {
						setting := reviewSQLStringConstant(args[0])
						if setting == "" || reviewSecretSQLName(setting) {
							return true
						}
					}
					if reviewSecretSQLName(function) && reviewSQLSuppliedValue(args) {
						return true
					}
				}
			case "A_Expr":
				if reviewSQLSecretColumn(body["lexpr"]) && reviewSQLSuppliedValue(body["rexpr"]) ||
					reviewSQLSecretColumn(body["rexpr"]) && reviewSQLSuppliedValue(body["lexpr"]) {
					return true
				}
			}
			if reviewSQLSecretNode(child) {
				return true
			}
		}
	}
	return false
}

func reviewSQLSecretInsert(body map[string]any) bool {
	columns, _ := body["cols"].([]any)
	for index, column := range columns {
		wrapper, _ := column.(map[string]any)
		target, _ := wrapper["ResTarget"].(map[string]any)
		name, _ := target["name"].(string)
		if !reviewSecretSQLName(name) {
			continue
		}
		source, _ := body["selectStmt"].(map[string]any)
		selectBody, _ := source["SelectStmt"].(map[string]any)
		rows, _ := selectBody["valuesLists"].([]any)
		if len(rows) == 0 {
			// A SELECT can supply another database column without putting
			// credential material in the SQL text. Unresolved projections
			// still require the controlled channel.
			if body["selectStmt"] == nil {
				continue
			}
			targets, _ := selectBody["targetList"].([]any)
			if index >= len(targets) || selectBody["op"] != "SETOP_NONE" {
				return true
			}
			wrapper, _ := targets[index].(map[string]any)
			target, _ := wrapper["ResTarget"].(map[string]any)
			if target["val"] == nil || reviewSQLSuppliedValue(target["val"]) {
				return true
			}
			continue
		}
		for _, row := range rows {
			listWrapper, _ := row.(map[string]any)
			list, _ := listWrapper["List"].(map[string]any)
			items, _ := list["items"].([]any)
			if index >= len(items) || reviewSQLSuppliedValue(items[index]) {
				return true
			}
		}
	}
	return false
}

func reviewSecretSQLName(name string) bool {
	parts := strings.Split(name, ".")
	return secretExecutionField(parts[len(parts)-1])
}

func reviewSQLStringConstant(node any) string {
	object, _ := node.(map[string]any)
	constant, _ := object["A_Const"].(map[string]any)
	value, _ := constant["sval"].(map[string]any)
	text, _ := value["sval"].(string)
	return text
}

func reviewSQLSecretColumn(node any) bool {
	object, _ := node.(map[string]any)
	column, _ := object["ColumnRef"].(map[string]any)
	fields, _ := column["fields"].([]any)
	if len(fields) == 0 {
		return false
	}
	last, _ := fields[len(fields)-1].(map[string]any)
	name, _ := last["String"].(map[string]any)
	text, _ := name["sval"].(string)
	return reviewSecretSQLName(text)
}

func reviewSQLSuppliedValue(node any) bool {
	if node == nil {
		return false
	}
	if values, ok := node.([]any); ok {
		for _, value := range values {
			if reviewSQLSuppliedValue(value) {
				return true
			}
		}
		return false
	}
	object, ok := node.(map[string]any)
	if !ok {
		return true
	}
	if object["Null"] != nil || object["SetToDefault"] != nil || object["ColumnRef"] != nil || object["SQLValueFunction"] != nil {
		return false
	}
	// A transformation of database values can still be reviewed without
	// transmitting those values. Inspect its inputs for supplied material.
	for _, kind := range []string{"FuncCall", "CoalesceExpr", "MinMaxExpr"} {
		if call, ok := object[kind].(map[string]any); ok {
			return reviewSQLSuppliedValue(call["args"])
		}
	}
	if cast, ok := object["TypeCast"].(map[string]any); ok {
		return reviewSQLSuppliedValue(cast["arg"])
	}
	if expr, ok := object["A_Expr"].(map[string]any); ok {
		return reviewSQLSuppliedValue(expr["lexpr"]) || reviewSQLSuppliedValue(expr["rexpr"])
	}
	if constant, ok := object["A_Const"].(map[string]any); ok {
		if null, _ := constant["isnull"].(bool); null {
			return false
		}
	}
	return true
}
