package dbworkspace

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/wasilibs/go-pgquery/parser"
)

// ExecutionSQLAdmission rejects execution prerequisites that approval cannot
// waive. Transaction control belongs to the managed lifecycle tools.
func ExecutionSQLAdmission(statement string) string {
	return executionSQLAdmission(statement, false)
}

func executionSQLAdmission(statement string, jdbc bool) string {
	if strings.TrimSpace(statement) == "" || len(statement) > 64*1024 || !utf8.ValidString(statement) || strings.ContainsRune(statement, 0) {
		return "invalid_sql"
	}
	if err := postgresStatementAdmission(statement, jdbc); err != nil {
		if err == ErrSQLReturningUnsupported {
			return "sql_returning_unsupported"
		}
		return "sql_parse_error"
	}
	roots, err := aiSQLRoots(statement)
	if err != nil {
		return "sql_parse_error"
	}
	if len(roots) == 0 || len(roots) > MaxReadStatements {
		return "invalid_sql"
	}
	for _, root := range roots {
		if root["TransactionStmt"] != nil {
			return "sql_transaction_tool_required"
		}
		if sqlSecretNode(root) {
			return "sql_secret_channel_required"
		}
		if code := sqlNativeScope(root); code != "" {
			return code
		}
		if sqlCascadeNode(root) {
			return "sql_target_scope_unavailable"
		}
		if len(roots) > 1 {
			if _, ok := root["VariableSetStmt"].(map[string]any); ok {
				return "sql_setting_separate_required"
			}
		}
		for kind := range root {
			switch kind {
			case "CreatedbStmt", "DropdbStmt", "AlterDatabaseStmt", "AlterDatabaseSetStmt", "CreateRoleStmt", "AlterRoleStmt", "AlterRoleSetStmt", "DropRoleStmt", "GrantRoleStmt", "CreateTableSpaceStmt", "DropTableSpaceStmt", "AlterSystemStmt":
				// A Database Resource does not establish authority over another
				// database, cluster roles, tablespaces or server configuration.
				return "sql_resource_scope_unavailable"
			case "GrantStmt":
				body, _ := root[kind].(map[string]any)
				if body["objtype"] == "OBJECT_DATABASE" || body["objtype"] == "OBJECT_TABLESPACE" {
					return "sql_resource_scope_unavailable"
				}
				if body["targtype"] == "ACL_TARGET_ALL_IN_SCHEMA" {
					return "sql_target_scope_unavailable"
				}
			case "CopyStmt":
				return "sql_copy_tool_unavailable"
			}
		}
	}
	if len(roots) > 1 {
		plan, _ := aiSQLPlanFor(statement, false)
		if plan.UnsafeBatch {
			return "sql_batch_separate_required"
		}
	}
	return ""
}

func sqlCascadeNode(node any) bool {
	switch value := node.(type) {
	case []any:
		for _, child := range value {
			if sqlCascadeNode(child) {
				return true
			}
		}
	case map[string]any:
		for key, child := range value {
			if key == "behavior" && child == "DROP_CASCADE" {
				return true
			}
			if sqlCascadeNode(child) {
				return true
			}
		}
	}
	return false
}

type aiSQLName struct {
	Schema string `json:"schema,omitempty"`
	Name   string `json:"name"`
}

type aiSQLPlan struct {
	Relations   []aiSQLName
	Functions   []aiSQLName
	Operators   []aiSQLName
	Types       []aiSQLName
	Write       bool
	Supported   bool
	Inherits    map[aiSQLName]bool
	Creates     map[aiSQLName]bool
	Temporary   map[aiSQLName]bool
	Atomic      bool
	DML         []aiSQLDML
	Count       int
	UnsafeBatch bool
}

type aiSQLDML struct {
	Kind      string
	Target    aiSQLName
	Alias     string
	Where     any
	ValueRows int
}

func aiSQLRoots(statement string) ([]map[string]any, error) {
	encoded, err := parser.ParseToJSON(statement)
	if err != nil {
		return nil, err
	}
	var tree struct {
		Statements []struct {
			Statement map[string]any `json:"stmt"`
		} `json:"stmts"`
	}
	if err := json.Unmarshal([]byte(encoded), &tree); err != nil {
		return nil, err
	}
	roots := make([]map[string]any, 0, len(tree.Statements))
	for _, entry := range tree.Statements {
		roots = append(roots, entry.Statement)
	}
	return roots, nil
}

func sqlSecretNode(node any) bool {
	switch value := node.(type) {
	case []any:
		for _, child := range value {
			if sqlSecretNode(child) {
				return true
			}
		}
	case map[string]any:
		if setting, ok := value["VariableSetStmt"].(map[string]any); ok {
			name, _ := setting["name"].(string)
			parts := strings.Split(name, ".")
			if sqlSecretIdentifier(parts[len(parts)-1]) {
				return true
			}
		}
		if relation, ok := value["RangeVar"].(map[string]any); ok {
			schema, _ := relation["schemaname"].(string)
			name, _ := relation["relname"].(string)
			if sqlSecretRelation(schema, name) {
				return true
			}
		}
		if show, ok := value["VariableShowStmt"].(map[string]any); ok {
			name, _ := show["name"].(string)
			if name == "all" || sqlSecretIdentifier(name) || name == "primary_conninfo" || name == "ssl_passphrase_command" {
				return true
			}
		}
		if call, ok := value["FuncCall"].(map[string]any); ok {
			name, valid := aiName(call["funcname"])
			if valid && name.Name == "current_setting" && !aiSafeSettingCall(name, call) {
				return true
			}
		}
		if option, ok := value["DefElem"].(map[string]any); ok {
			name, _ := option["defname"].(string)
			if sqlSecretIdentifier(name) && option["arg"] != nil {
				// NULL removes a password and contains no secret. All other
				// encodings, including dollar/escape quoted literals, are opaque.
				if argument, ok := option["arg"].(map[string]any); !ok || argument["Null"] == nil {
					return true
				}
			}
		}
		for _, child := range value {
			if sqlSecretNode(child) {
				return true
			}
		}
	}
	return false
}

func aiSQLPlanFor(statement string, query bool) (aiSQLPlan, string) {
	plan := aiSQLPlan{Supported: true, Atomic: true, Inherits: make(map[aiSQLName]bool), Creates: make(map[aiSQLName]bool), Temporary: make(map[aiSQLName]bool)}
	roots, err := aiSQLRoots(statement)
	if err != nil || len(roots) == 0 || len(roots) > MaxReadStatements || (query && len(roots) != 1) {
		return plan, "query_requires_execute"
	}
	plan.Count = len(roots)
	for _, root := range roots {
		if len(root) != 1 {
			return plan, "query_requires_execute"
		}
		for kind, raw := range root {
			if kind == "DropStmt" {
				body, _ := raw.(map[string]any)
				objectType, _ := body["removeType"].(string)
				if objectType == "OBJECT_TABLE" || objectType == "OBJECT_VIEW" || objectType == "OBJECT_MATVIEW" || objectType == "OBJECT_INDEX" {
					objects, _ := body["objects"].([]any)
					for _, object := range objects {
						wrapper, _ := object.(map[string]any)
						list, _ := wrapper["List"].(map[string]any)
						if name, ok := aiName(list["items"]); ok {
							plan.Relations = append(plan.Relations, name)
						}
					}
				}
			}
			if kind == "CreateStmt" {
				body, _ := raw.(map[string]any)
				relation, _ := body["relation"].(map[string]any)
				name, _ := relation["relname"].(string)
				schema, _ := relation["schemaname"].(string)
				plan.Creates[aiSQLName{schema, name}] = true
				plan.Temporary[aiSQLName{schema, name}] = relation["relpersistence"] == "t"
			}
			switch kind {
			case "SelectStmt":
			case "VariableShowStmt":
				body, _ := raw.(map[string]any)
				name, _ := body["name"].(string)
				if !aiSafeSetting(name) {
					plan.Supported = false
				}
			case "InsertStmt", "UpdateStmt", "DeleteStmt":
				if query {
					return plan, "query_requires_execute"
				}
				plan.Write = true
				body, _ := raw.(map[string]any)
				relation, _ := body["relation"].(map[string]any)
				name, _ := relation["relname"].(string)
				schema, _ := relation["schemaname"].(string)
				alias, _ := relation["alias"].(map[string]any)
				aliasName, _ := alias["aliasname"].(string)
				dml := aiSQLDML{Kind: kind, Target: aiSQLName{schema, name}, Alias: aliasName, Where: body["whereClause"]}
				if kind == "InsertStmt" {
					selectWrapper, _ := body["selectStmt"].(map[string]any)
					selectBody, _ := selectWrapper["SelectStmt"].(map[string]any)
					values, _ := selectBody["valuesLists"].([]any)
					dml.ValueRows = len(values)
					if body["selectStmt"] == nil {
						dml.ValueRows = 1
					}
				}
				plan.DML = append(plan.DML, dml)
			default:
				plan.Supported = false
				body, _ := raw.(map[string]any)
				switch kind {
				case "CreateStmt", "AlterTableStmt", "TruncateStmt":
					plan.Write = true
				case "DropStmt":
					objectType, _ := body["removeType"].(string)
					if objectType != "OBJECT_TABLE" && objectType != "OBJECT_VIEW" && objectType != "OBJECT_MATVIEW" && objectType != "OBJECT_INDEX" {
						plan.Atomic = false
					}
					plan.Write = true
				case "IndexStmt":
					concurrent, _ := body["concurrent"].(bool)
					plan.Atomic = !concurrent
					plan.Write = true
				default:
					plan.Atomic = false
					plan.UnsafeBatch = true
				}
				if query {
					return plan, "query_requires_execute"
				}
			}
		}
		if code := plan.inspect(root, 0, query); code != "" {
			return plan, code
		}
	}
	if !plan.Supported && !plan.Write {
		plan.Atomic = false
	}
	if query && !plan.Supported {
		return plan, "query_capability_unavailable"
	}
	return plan, ""
}

func aiSafeSetting(name string) bool {
	switch strings.ToLower(name) {
	case "application_name", "search_path", "transaction_read_only", "transaction_isolation",
		"default_transaction_read_only", "default_transaction_isolation", "server_version",
		"server_version_num", "timezone", "datestyle", "standard_conforming_strings":
		return true
	}
	return false
}

func (p *aiSQLPlan) inspect(node any, depth int, query bool) string {
	if depth > 128 {
		return "query_capability_unavailable"
	}
	switch value := node.(type) {
	case []any:
		for _, child := range value {
			if code := p.inspect(child, depth+1, query); code != "" {
				return code
			}
		}
	case map[string]any:
		for key, child := range value {
			if len(key) > 0 && key[0] >= 'A' && key[0] <= 'Z' && !aiSQLNodeCovered(key) {
				p.Supported = false
				switch key {
				case "CreateStmt", "ColumnDef", "Constraint", "AlterTableStmt", "AlterTableCmd", "DropStmt", "TruncateStmt", "IndexStmt", "IndexElem", "DefElem":
				default:
					p.UnsafeBatch = true
				}
			}
			if (key == "intoClause" || key == "lockingClause") && child != nil {
				if query {
					return "query_requires_execute"
				}
				p.Supported = false
			}
			if len(key) > 0 && key[0] >= 'A' && key[0] <= 'Z' && strings.HasSuffix(key, "Stmt") && key != "SelectStmt" && key != "VariableShowStmt" && (query || (key != "InsertStmt" && key != "UpdateStmt" && key != "DeleteStmt")) {
				if query {
					return "query_requires_execute"
				}
				p.Supported = false
			}
			switch key {
			case "RangeVar", "relation":
				object, _ := child.(map[string]any)
				name, _ := object["relname"].(string)
				schema, _ := object["schemaname"].(string)
				catalog, _ := object["catalogname"].(string)
				if key == "relation" && name == "" {
					break
				}
				if name == "" || catalog != "" {
					p.Supported = false
				} else {
					relation := aiSQLName{schema, name}
					p.Relations = append(p.Relations, relation)
					p.Inherits[relation], _ = object["inh"].(bool)
				}
			case "FuncCall":
				object, _ := child.(map[string]any)
				name, ok := aiName(object["funcname"])
				if !ok {
					p.Supported = false
				} else {
					p.Functions = append(p.Functions, name)
					if !ordinaryFunction(child) && !aiCoreFunction(name) && !aiSafeSettingCall(name, object) {
						p.Supported = false
						p.UnsafeBatch = true
					}
				}
			case "A_Expr":
				object, _ := child.(map[string]any)
				name, ok := aiName(object["name"])
				if !ok || !aiOperator(name) {
					p.Supported = false
					p.UnsafeBatch = true
				} else {
					p.Operators = append(p.Operators, name)
				}
			case "TypeCast":
				object, _ := child.(map[string]any)
				typeName, _ := object["typeName"].(map[string]any)
				name, ok := aiName(typeName["names"])
				if !ok || (name.Schema != "" && name.Schema != "pg_catalog") {
					p.Supported = false
					p.UnsafeBatch = true
				} else {
					p.Types = append(p.Types, name)
				}
			case "useOp":
				if child != nil {
					p.Supported = false
				}
			case "withClause", "CollateClause", "RangeTableSample", "RangeFunction", "JsonTable", "XmlExpr", "SetToDefault":
				// These require additional resolution/implicit-call coverage. They
				// remain available through precise, manually approved execute.
				p.Supported = false
				p.UnsafeBatch = true
			}
			if code := p.inspect(child, depth+1, query); code != "" {
				return code
			}
		}
	}
	return ""
}

func sqlSecretIdentifier(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case "password", "passwd", "pw", "rolpassword", "token", "secret", "private_key", "api_key", "access_key",
		"secret_access_key", "prosrc", "probin", "proconfig", "subconninfo", "srvoptions", "ftoptions", "umoptions":
		return true
	}
	return strings.HasSuffix(name, "_password") || strings.HasSuffix(name, "_passwd") || strings.HasSuffix(name, "_secret") || strings.HasSuffix(name, "_token") || strings.HasSuffix(name, "_private_key") || strings.HasSuffix(name, "_api_key")
}

// SensitiveResultColumn marks tabular values for the model-output boundary.
func SensitiveResultColumn(name string) bool {
	return sqlSecretIdentifier(name) || strings.EqualFold(name, "authentication_string")
}

func sqlSecretRelation(schema, name string) bool {
	if schema == "pg_catalog" {
		switch name {
		case "pg_authid", "pg_shadow", "pg_proc", "pg_subscription", "pg_foreign_server", "pg_foreign_table", "pg_user_mapping", "pg_user_mappings", "pg_settings":
			return true
		}
	}
	return schema == "information_schema" && (name == "routines" || name == "user_mapping_options" || name == "foreign_server_options" || name == "foreign_table_options")
}

func aiSQLNodeCovered(kind string) bool {
	switch kind {
	case "SelectStmt", "VariableShowStmt", "InsertStmt", "UpdateStmt", "DeleteStmt",
		"ResTarget", "ColumnRef", "A_Star", "A_Const", "String", "Integer", "Float", "Boolean",
		"RangeVar", "JoinExpr", "RangeSubselect", "SubLink", "A_Expr", "BoolExpr", "NullTest", "BooleanTest",
		"FuncCall", "TypeCast", "TypeName", "SortBy", "SQLValueFunction", "CaseExpr", "CaseWhen",
		"CoalesceExpr", "MinMaxExpr", "RowExpr", "A_ArrayExpr", "A_Indirection", "A_Indices", "WindowDef", "List":
		return true
	}
	return false
}

func aiName(value any) (aiSQLName, bool) {
	parts, ok := value.([]any)
	if !ok || len(parts) == 0 || len(parts) > 2 {
		return aiSQLName{}, false
	}
	var names []string
	for _, part := range parts {
		wrapper, _ := part.(map[string]any)
		object, _ := wrapper["String"].(map[string]any)
		name, _ := object["sval"].(string)
		if name == "" {
			return aiSQLName{}, false
		}
		names = append(names, name)
	}
	if len(names) == 2 {
		return aiSQLName{names[0], names[1]}, true
	}
	return aiSQLName{Name: names[0]}, true
}

func aiCoreFunction(name aiSQLName) bool {
	if name.Schema != "" && name.Schema != "pg_catalog" {
		return false
	}
	switch name.Name {
	case "pg_backend_pid", "current_database", "current_schema", "version":
		return true
	}
	return false
}

func aiSafeSettingCall(name aiSQLName, object map[string]any) bool {
	if name.Name != "current_setting" || (name.Schema != "" && name.Schema != "pg_catalog") {
		return false
	}
	args, _ := object["args"].([]any)
	if len(args) != 1 {
		return false
	}
	wrapper, _ := args[0].(map[string]any)
	constant, _ := wrapper["A_Const"].(map[string]any)
	stringValue, _ := constant["sval"].(map[string]any)
	setting, _ := stringValue["sval"].(string)
	return aiSafeSetting(setting)
}

func aiOperator(name aiSQLName) bool {
	if name.Schema != "" && name.Schema != "pg_catalog" {
		return false
	}
	switch name.Name {
	case "=", "<>", "<", ">", "<=", ">=", "+", "-", "*", "/", "%", "||", "~~", "!~~", "~~*", "!~~*":
		return true
	}
	return false
}
