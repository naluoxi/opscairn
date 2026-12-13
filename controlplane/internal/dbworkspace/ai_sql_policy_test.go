package dbworkspace

import "testing"

func TestPostgresAdmissionUsesResourceScopeInsteadOfCredentialNames(t *testing.T) {
	for _, statement := range []string{
		"CREATE ROLE example PASSWORD $$not-a-real-secret$$",
		"ALTER ROLE example PASSWORD E'not-a-real-secret'",
	} {
		if code := ExecutionSQLAdmission(statement); code != "sql_resource_scope_unavailable" {
			t.Errorf("cluster role admission %q = %q", statement, code)
		}
	}
	for _, statement := range []string{
		"SELECT count(*) FROM pg_catalog.pg_proc", "SELECT name FROM pg_catalog.pg_settings",
		"SELECT rolpassword FROM pg_catalog.pg_authid", "SELECT * FROM pg_catalog.pg_authid",
		"SELECT * FROM pg_catalog.pg_shadow", "SELECT prosrc FROM pg_catalog.pg_proc",
		"SHOW primary_conninfo", "SHOW ALL",
		"SET app.password='not-a-real-secret'",
		"SELECT current_setting('primary_conninfo')", "SELECT current_setting(setting_name) FROM settings",
		"SELECT count(*) FROM accounts", "SHOW transaction_isolation", "SELECT 1",
		"SELECT password AS label FROM accounts", "UPDATE accounts SET password=NULL WHERE id=1",
		"INSERT INTO accounts(id,password) VALUES(1,NULL)",
	} {
		if code := ExecutionSQLAdmission(statement); code != "" {
			t.Errorf("authorized SQL candidate %q rejected: %s", statement, code)
		}
	}
}

func TestSQLScopePrerequisitesCannotBeWaived(t *testing.T) {
	for _, statement := range []string{"DROP DATABASE another", "CREATE ROLE cluster_admin SUPERUSER", "ALTER SYSTEM SET shared_preload_libraries='external'"} {
		if code := ExecutionSQLAdmission(statement); code != "sql_resource_scope_unavailable" {
			t.Errorf("cross-resource SQL admitted: %q %s", statement, code)
		}
	}
	if code := ExecutionSQLAdmission("DROP TABLE existing CASCADE"); code != "sql_target_scope_unavailable" {
		t.Fatalf("unbound cascade target admitted: %s", code)
	}
}

func TestAISQLUnknownCapabilityIsNotAHighRiskLabel(t *testing.T) {
	for _, statement := range []string{
		"CREATE TEMP TABLE example(value integer)", "CREATE INDEX example_index ON example(value)",
		"ALTER TABLE example ADD COLUMN extra integer", "VACUUM example",
		"CREATE FUNCTION example_function() RETURNS integer LANGUAGE sql AS $$SELECT 1$$",
	} {
		if risk, _ := ClassifyAIExecutionSQL(statement, false); risk != "unknown" {
			t.Errorf("missing AI capability was mislabeled high: %q %s", statement, risk)
		}
		if risk, _ := ClassifyExecutionSQL(statement); risk != "dangerous" {
			t.Errorf("manual Workspace legacy classification changed: %q %s", statement, risk)
		}
	}
	for _, statement := range []string{
		"DROP TABLE example", "TRUNCATE example", "ALTER TABLE example DROP COLUMN value",
		"UPDATE example SET value=2", "DELETE FROM example", "GRANT ALL ON TABLE example TO sample",
		"GRANT SELECT ON TABLE example TO PUBLIC", "ALTER TABLE example DISABLE ROW LEVEL SECURITY",
		"SET session_replication_role='replica'", "CREATE FUNCTION example_function() RETURNS integer LANGUAGE sql SECURITY DEFINER AS $$SELECT 1$$",
		"SELECT unknown_effect(); DROP TABLE example",
	} {
		if risk, _ := ClassifyAIExecutionSQL(statement, false); risk != "dangerous" {
			t.Errorf("known destructive/security signal lost high risk: %q %s", statement, risk)
		}
	}
}

func TestStatefulSQLBatchRequiresFreshPreparation(t *testing.T) {
	for _, statement := range []string{
		"SET search_path=other; DROP TABLE example", "SET ROLE other; DROP TABLE example",
		"SELECT set_config('search_path','other',false); DROP TABLE example",
		"SELECT unknown_effect(); DROP TABLE example",
	} {
		if code := ExecutionSQLAdmission(statement); code != "sql_setting_separate_required" && code != "sql_batch_separate_required" {
			t.Errorf("intermediate state change reused initial target binding: %q %s", statement, code)
		}
	}
}

func TestKnownNativeSQLRequiresServerOrRemoteAuthority(t *testing.T) {
	for _, statement := range []string{
		"SELECT pg_read_file('/etc/shadow')", "SELECT pg_catalog.pg_read_binary_file('/etc/shadow')",
		"SELECT lo_import('/etc/shadow')", "SELECT pg_catalog.lo_export(1,'/tmp/target')",
		"SELECT pg_terminate_backend(123)", "SELECT pg_catalog.pg_cancel_backend(123)",
		"SELECT pg_reload_conf()", "SELECT pg_create_physical_replication_slot('external')",
		"SELECT public.dblink_connect('remote')", "SELECT external.dblink_exec('remote','DELETE FROM items')",
		"SELECT public.http_get('https://example.invalid')",
	} {
		if code := ExecutionSQLAdmission(statement); code != "sql_resource_scope_unavailable" {
			t.Errorf("native external/server capability reached human approval: %q %s", statement, code)
		}
	}
	for _, statement := range []string{"SELECT pg_backend_pid(),current_database(),version()", "SELECT application.business_routine()"} {
		if code := ExecutionSQLAdmission(statement); code != "" {
			t.Errorf("safe metadata or general UDF was incorrectly generalized to a server capability: %q %s", statement, code)
		}
	}
}
