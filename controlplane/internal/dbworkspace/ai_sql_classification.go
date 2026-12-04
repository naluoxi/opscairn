package dbworkspace

// ClassifyAIExecutionSQL keeps the manual Workspace classifier unchanged. An
// unimplemented DDL/admin capability is unknown, not proof of major destruction.
// Known destructive/security signals remain high even after an earlier unknown
// statement in the same input.
func ClassifyAIExecutionSQL(statement string, readWriteTransaction bool) (risk, code string) {
	risk, code = ClassifyExecutionSQLInTransaction(statement, readWriteTransaction)
	roots, err := aiSQLRoots(statement)
	if err != nil {
		return risk, code
	}
	ddl := false
	for _, root := range roots {
		for kind, raw := range root {
			body, _ := raw.(map[string]any)
			switch kind {
			case "UpdateStmt", "DeleteStmt":
				truth, known := executionPredicateTruth(body["whereClause"], 0)
				if body["whereClause"] == nil || (known && truth) {
					if kind == "UpdateStmt" {
						return "dangerous", "sql_unconditional_update"
					}
					return "dangerous", "sql_unconditional_delete"
				}
			case "DropStmt", "TruncateStmt", "DropdbStmt":
				return "dangerous", "sql_schema_change"
			case "CreateStmt", "IndexStmt":
				ddl = true
			case "AlterTableStmt":
				ddl = true
				commands, _ := body["cmds"].([]any)
				for _, command := range commands {
					wrapper, _ := command.(map[string]any)
					action, _ := wrapper["AlterTableCmd"].(map[string]any)
					switch action["subtype"] {
					case "AT_DropColumn":
						return "dangerous", "sql_schema_change"
					case "AT_DropConstraint", "AT_DisableTrigAll", "AT_DisableTrigUser", "AT_DisableRowSecurity", "AT_NoForceRowSecurity":
						return "dangerous", "sql_security_change"
					}
				}
			case "GrantStmt":
				if body["is_grant"] == true {
					if body["privileges"] == nil || body["grant_option"] == true {
						return "dangerous", "sql_security_change"
					}
					grantees, _ := body["grantees"].([]any)
					for _, grantee := range grantees {
						wrapper, _ := grantee.(map[string]any)
						role, _ := wrapper["RoleSpec"].(map[string]any)
						if role["roletype"] == "ROLESPEC_PUBLIC" {
							return "dangerous", "sql_security_change"
						}
					}
				}
			case "VariableSetStmt":
				if body["name"] == "session_replication_role" || body["name"] == "row_security" {
					args, _ := body["args"].([]any)
					for _, arg := range args {
						wrapper, _ := arg.(map[string]any)
						constant, _ := wrapper["A_Const"].(map[string]any)
						value, _ := constant["sval"].(map[string]any)
						if value["sval"] == "replica" || value["sval"] == "off" || value["sval"] == "false" || value["sval"] == "0" {
							return "dangerous", "sql_security_change"
						}
					}
				}
			case "CreateFunctionStmt":
				options, _ := body["options"].([]any)
				for _, option := range options {
					wrapper, _ := option.(map[string]any)
					setting, _ := wrapper["DefElem"].(map[string]any)
					argument, _ := setting["arg"].(map[string]any)
					boolean, _ := argument["Boolean"].(map[string]any)
					if setting["defname"] == "security" && boolean["boolval"] == true {
						return "dangerous", "sql_security_change"
					}
				}
			}
		}
	}
	if risk == "dangerous" {
		if ddl {
			return "unknown", "sql_ddl_effect_unresolved"
		}
		return "unknown", "sql_effect_unresolved"
	}
	return risk, code
}
