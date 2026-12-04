package operation

import "github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"

// executionSQLRisk uses independent backend facts. Reviewer semantics can
// resolve unknown SQL only inside the enabled catalog/execution capability.
func executionSQLRisk(mode Mode, action string, request ExecutionRequest, binding executionBinding, facts *dbworkspace.ExecutionSQLFacts) Risk {
	if action == "query_sql" {
		if code := dbworkspace.QuerySQLAdmissionForEngine(binding.DatabaseEngine, request.SQL); code != "" {
			return Risk{Denied: true, Code: code}
		}
		return Risk{}
	}
	if mode == FullAccess {
		if code := dbworkspace.ExecutionSQLAdmissionForTransport(binding.DatabaseEngine, binding.DatabaseJDBCDriverID, request.SQL, true); code != "" {
			return Risk{Denied: true, Code: code}
		}
		return Risk{}
	}
	if code := dbworkspace.ExecutionSQLAdmissionForTransport(binding.DatabaseEngine, binding.DatabaseJDBCDriverID, request.SQL, false); code != "" {
		return Risk{Denied: true, Code: code}
	}
	if dbworkspace.ControlledSQLSetting(request.SQL) && facts != nil && facts.Automatic {
		return Risk{Approval: mode != FullAccess, Review: mode == ApproveForMe, Level: "low"}
	}
	classification, code := dbworkspace.ClassifyAIExecutionSQLForEngine(binding.DatabaseEngine, request.SQL, binding.TransactionState == "transaction" || binding.TransactionState == "failed")
	if classification == "dangerous" {
		return Risk{Approval: true, Mandatory: true, Review: true, Level: "high", Code: code}
	}
	if facts == nil || !facts.Automatic {
		if facts != nil && facts.Code != "" {
			code = facts.Code
		}
		if code == "" {
			code = "sql_capability_unavailable"
		}
		return Risk{Approval: true, Mandatory: true, Review: mode != RequestApproval, Level: "unknown", Code: code}
	}
	// The actual original-connection facts replace the former blanket rule that
	// every read in a READ WRITE transaction lacks all ordinary-effect evidence.
	if classification == "unknown" && code == "sql_transaction_read_unprotected" {
		classification, code = "read", ""
	}
	if classification == "unknown" {
		return Risk{Approval: true, Review: mode != RequestApproval, Level: "unknown", Code: code}
	}
	level := "low"
	if classification == "write" {
		level = "medium"
	}
	return Risk{Approval: mode != FullAccess, Review: mode == ApproveForMe, Level: level, Code: code}
}
