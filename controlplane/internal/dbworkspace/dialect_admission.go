package dbworkspace

// The transport comes from the saved database configuration, never tool input.
// Legacy bindings keep the native temporary gate; query admission is separate.
func ExecutionSQLAdmissionForTransport(engine, jdbcDriverID, statement string, full bool) string {
	if full {
		return DirectSQLAdmissionForTransport(engine, jdbcDriverID, statement)
	}
	if (engine == "" || engine == "postgres") && jdbcDriverID != "" {
		return executionSQLAdmission(statement, true)
	}
	return ExecutionSQLAdmissionForEngine(engine, statement)
}

// DirectSQLAdmissionForTransport enforces driver capabilities and managed
// transaction boundaries. Authorization is provided by the saved database role.
func DirectSQLAdmissionForTransport(engine, jdbcDriverID, statement string) string {
	if (engine == "" || engine == "postgres") && jdbcDriverID != "" {
		_, code := fullAccessSQLStatementsForJDBC(statement, true)
		return code
	}
	return FullAccessSQLAdmissionForEngine(engine, statement)
}

// An empty engine is the historical PostgreSQL binding stored by older tools.
// New operations seal the saved engine together with the connection version.
func QuerySQLAdmissionForEngine(engine, statement string) string {
	if engine == "oracle" {
		_, code := oracleQueryPlan(statement)
		return code
	}
	if engine == "" || engine == "postgres" {
		return postgresQueryAdmission(statement)
	}
	if !isMySQL(engine) {
		return "sql_capability_unavailable"
	}
	// Independent queries use native READ ONLY. Application tables also
	// require locks and checks on the actual object definitions.
	_, _, code := mysqlQueryObjectPlan(statement, true)
	return code
}

func ExecutionSQLAdmissionForEngine(engine, statement string) string {
	if engine == "oracle" {
		return oracleAIAdmission(statement, false)
	}
	if isMySQL(engine) {
		return mysqlAIAdmission(statement, false)
	}
	if engine == "" || engine == "postgres" {
		return ExecutionSQLAdmission(statement)
	}
	return "sql_capability_unavailable"
}

func FullAccessSQLAdmissionForEngine(engine, statement string) string {
	if engine == "oracle" {
		return oracleAIAdmission(statement, true)
	}
	if isMySQL(engine) {
		return mysqlAIAdmission(statement, true)
	}
	if engine == "" || engine == "postgres" {
		return FullAccessSQLAdmission(statement)
	}
	return "sql_capability_unavailable"
}

func ClassifyAIExecutionSQLForEngine(engine, statement string, readWriteTransaction bool) (string, string) {
	if engine == "oracle" {
		return "unknown", "sql_capability_unavailable"
	}
	if isMySQL(engine) {
		return mysqlAIClassification(statement)
	}
	return ClassifyAIExecutionSQL(statement, readWriteTransaction)
}
