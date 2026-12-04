package operation

import (
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
)

func TestSQLModesRequireActualCapabilityFacts(t *testing.T) {
	known := &dbworkspace.ExecutionSQLFacts{Automatic: true}
	for _, mode := range []Mode{RequestApproval, ApproveForMe} {
		ordinary := executionSQLRisk(mode, "execute_sql", ExecutionRequest{SQL: "UPDATE items SET value=2 WHERE id=1"}, executionBinding{}, known)
		if ordinary.Denied || ordinary.Mandatory || ordinary.Approval != (mode != FullAccess) || ordinary.Review != (mode == ApproveForMe) || ordinary.Level != "medium" {
			t.Errorf("ordinary DML mode=%s risk=%+v", mode, ordinary)
		}
		unknown := executionSQLRisk(mode, "execute_sql", ExecutionRequest{SQL: "UPDATE items SET value=2 WHERE id=1 AND value IS NOT NULL"}, executionBinding{}, known)
		if unknown.Denied || unknown.Mandatory || !unknown.Approval || unknown.Review != (mode != RequestApproval) || unknown.Level != "unknown" {
			t.Errorf("supported unknown semantics mode=%s risk=%+v", mode, unknown)
		}
		unsupported := executionSQLRisk(mode, "execute_sql", ExecutionRequest{SQL: "SELECT custom_effect()"}, executionBinding{}, &dbworkspace.ExecutionSQLFacts{Code: "sql_callable_untrusted"})
		if unsupported.Denied || !unsupported.Approval || !unsupported.Mandatory || unsupported.Review != (mode != RequestApproval) {
			t.Errorf("unknown capability mode=%s risk=%+v", mode, unsupported)
		}
		high := executionSQLRisk(mode, "execute_sql", ExecutionRequest{SQL: "DROP TABLE items"}, executionBinding{}, known)
		if high.Denied || !high.Approval || !high.Mandatory || !high.Review || high.Level != "high" {
			t.Errorf("high-risk human final decision mode=%s risk=%+v", mode, high)
		}
		ddl := executionSQLRisk(mode, "execute_sql", ExecutionRequest{SQL: "CREATE TEMP TABLE example(value integer)"}, executionBinding{}, &dbworkspace.ExecutionSQLFacts{Code: "sql_capability_unavailable"})
		if ddl.Denied || !ddl.Mandatory || !ddl.Approval || ddl.Level != "unknown" || ddl.Review != (mode != RequestApproval) {
			t.Errorf("unimplemented DDL capability was mislabeled high or opened mode=%s risk=%+v", mode, ddl)
		}
	}
}

func TestSQLToolRejectionCannotBecomeApproval(t *testing.T) {
	for _, mode := range []Mode{RequestApproval, ApproveForMe, FullAccess} {
		for _, statement := range []string{"UPDATE items SET value=2 WHERE id=1", "SELECT 1; SELECT 2", "COMMIT"} {
			risk := executionSQLRisk(mode, "query_sql", ExecutionRequest{SQL: statement}, executionBinding{}, nil)
			if !risk.Denied || risk.Approval || risk.Review {
				t.Errorf("query capability rejection became approval mode=%s sql=%s risk=%+v", mode, statement, risk)
			}
		}
		risk := executionSQLRisk(mode, "execute_sql", ExecutionRequest{SQL: "COMMIT"}, executionBinding{}, &dbworkspace.ExecutionSQLFacts{Automatic: true})
		if !risk.Denied || risk.Approval || risk.Review {
			t.Errorf("execute_sql bypassed the dedicated transaction tool mode=%s risk=%+v", mode, risk)
		}
	}
	for _, mode := range []Mode{RequestApproval, ApproveForMe} {
		for _, statement := range []string{"CREATE ROLE sample PASSWORD $$not-a-real-secret$$", "SELECT * FROM pg_catalog.pg_authid", "SELECT pg_read_file('/etc/shadow')", "SELECT pg_terminate_backend(123)"} {
			risk := executionSQLRisk(mode, "execute_sql", ExecutionRequest{SQL: statement}, executionBinding{}, &dbworkspace.ExecutionSQLFacts{Automatic: true})
			if !risk.Denied || risk.Approval || risk.Review {
				t.Errorf("assisted execution prerequisite bypass mode=%s sql=%s risk=%+v", mode, statement, risk)
			}
		}
	}
}

func TestQuerySideEffectsDeniedInEveryMode(t *testing.T) {
	for _, mode := range []Mode{RequestApproval, ApproveForMe, FullAccess} {
		for engine, statement := range map[string]string{
			"postgres": "SELECT pg_catalog.pg_advisory_unlock_all()",
			"mysql":    "SELECT RELEASE_ALL_LOCKS()", "mariadb": "SELECT RELEASE_ALL_LOCKS()",
		} {
			binding := executionBinding{DatabaseEngine: engine}
			risk := executionSQLRisk(mode, "query_sql", ExecutionRequest{SQL: statement}, binding, nil)
			if !risk.Denied || risk.Code != "sql_read_only_side_effect" || risk.Approval || risk.Review {
				t.Fatal(engine, mode, risk)
			}
			if engine != "postgres" {
				for _, q := range []string{"SELECT IS_FREE_LOCK('sample')", "SELECT IS_USED_LOCK('sample')"} {
					if r := executionSQLRisk(mode, "query_sql", ExecutionRequest{SQL: q}, binding, nil); r != (Risk{}) {
						t.Fatal(engine, mode, r)
					}
				}
				if r := executionSQLRisk(mode, "query_sql", ExecutionRequest{SQL: "KILL QUERY 0"}, binding, nil); !r.Denied {
					t.Fatal(engine, mode, r)
				}
			}
		}
	}
}

func TestNativeExecutionRejectsReturningInEveryMode(t *testing.T) {
	for _, mode := range []Mode{RequestApproval, ApproveForMe, FullAccess} {
		risk := executionSQLRisk(mode, "execute_sql", ExecutionRequest{SQL: "WITH changed AS (UPDATE items SET value=2 RETURNING *) SELECT * FROM changed"}, executionBinding{}, &dbworkspace.ExecutionSQLFacts{Automatic: true})
		if !risk.Denied || risk.Code != "sql_returning_unsupported" || risk.Approval || risk.Review || reviewEligible(mode, risk) {
			t.Errorf("RETURNING could reach approval or execution mode=%s risk=%+v", mode, risk)
		}
	}
}

func TestJDBCReturningRetainsSQLModeAndQueryBoundaries(t *testing.T) {
	binding := executionBinding{DatabaseEngine: "postgres", DatabaseJDBCDriverID: "postgresql-42.7.14"}
	for _, mode := range []Mode{RequestApproval, ApproveForMe, FullAccess} {
		statement := "UPDATE items SET value=2 WHERE id=1 RETURNING id,value"
		risk := executionSQLRisk(mode, "execute_sql", ExecutionRequest{SQL: statement}, binding, &dbworkspace.ExecutionSQLFacts{Automatic: true})
		if risk.Denied || risk.Approval != (mode != FullAccess) || risk.Review != (mode == ApproveForMe) {
			t.Fatal("JDBC RETURNING changed approval mode", mode, risk)
		}
		query := executionSQLRisk(mode, "query_sql", ExecutionRequest{SQL: statement}, binding, nil)
		if !query.Denied || query.Approval || query.Review {
			t.Fatal("RETURNING opened independent query writes", mode, query)
		}
	}
}

func TestMySQLExecutionRiskRetainsUnknownCapabilityHumanBoundary(t *testing.T) {
	binding := executionBinding{DatabaseEngine: "mysql"}
	statement := "UPDATE items SET value=value+1 WHERE id=1"
	for _, mode := range []Mode{RequestApproval, ApproveForMe} {
		risk := executionSQLRisk(mode, "execute_sql", ExecutionRequest{SQL: statement}, binding, &dbworkspace.ExecutionSQLFacts{Automatic: false, Code: "sql_capability_unavailable"})
		if risk.Denied || !risk.Approval || !risk.Mandatory || risk.Level != "unknown" {
			t.Fatal("unimplemented MySQL effect evidence became automatic approval", mode, risk)
		}
	}
	risk := executionSQLRisk(FullAccess, "execute_sql", ExecutionRequest{SQL: statement}, binding, nil)
	if risk.Denied || risk.Approval || risk.Review {
		t.Fatal("Full MySQL execution acquired a risk-derived approval gate", risk)
	}
}

func TestFullExecutionSQLDoesNotAddRiskApproval(t *testing.T) {
	for _, statement := range []string{
		"UPDATE items SET value=2 WHERE id=1", "DROP TABLE items", "SELECT custom_effect()",
		"CREATE TEMP TABLE example(value integer)",
		"CREATE ROLE sample PASSWORD $$not-a-real-secret$$", "SELECT * FROM pg_catalog.pg_authid",
		"SELECT pg_read_file('/etc/shadow')", "SELECT pg_terminate_backend(123)",
	} {
		for _, facts := range []*dbworkspace.ExecutionSQLFacts{nil, {Automatic: true}, {Code: "sql_capability_unavailable"}} {
			risk := executionSQLRisk(FullAccess, "execute_sql", ExecutionRequest{SQL: statement}, executionBinding{}, facts)
			if risk.Denied || risk.Approval || risk.Mandatory || risk.Review || reviewEligible(FullAccess, risk) {
				t.Errorf("Full SQL acquired a risk-derived approval gate: %s %+v", statement, risk)
			}
		}
	}
}
