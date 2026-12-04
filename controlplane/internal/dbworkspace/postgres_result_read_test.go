package dbworkspace

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func TestPostgresResultWindowCancelledBeforeDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	_, native, err := postgresJDBCWindow(ctx, nil, "UPDATE items SET value=1 RETURNING id", 0, 100, &budget)
	if !errors.Is(err, context.Canceled) || !native.Known || native.Dispatched || native.Code != "jdbc_not_dispatched" {
		t.Fatal("pre-dispatch cancellation lost its no-execution proof", native, err)
	}
}

func TestPostgresAutomaticUnparsedSQLDoesNotDispatch(t *testing.T) {
	var service *Service
	var result Result
	count := 0
	status := service.executePostgresJDBCAutomatic(context.Background(), Connection{}, 1, preparedSQL{SQL: "SELEC 1"}, &result, &count)
	if status != "expired" || count != 0 || result.ErrorCode != "sql_plan_unsupported" || result.ErrorMessage == "" {
		t.Fatal("unparsed automatic SQL was dispatched or silently dropped", status, result, count)
	}
}

func TestPostgresResultReadConsumesExactSourceOnce(t *testing.T) {
	part := Result{StatementSQL: "UPDATE items SET value=value+1 RETURNING id", Returning: true, RereadAvailable: true}
	makeService := func() *Service {
		return &Service{results: map[idgen.ID]cachedResult{10: {
			status: "succeeded", expires: time.Now().Add(time.Minute),
			result: Result{TransactionID: 20, ResultSets: []Result{part}},
		}}}
	}
	payload := preparedSQL{SQL: part.StatementSQL, TransactionID: 20,
		ResultRead: &preparedResultRead{Execution: 10, Statement: 1, Returning: true}}
	s := makeService()
	if err := s.reserveResultReadLocked(11, payload); err != nil {
		t.Fatal(err)
	}
	for _, duplicate := range []idgen.ID{11, 12} {
		if !errors.Is(s.reserveResultReadLocked(duplicate, payload), ErrConflict) {
			t.Fatal("a replay or separate preparation consumed the same source twice")
		}
	}
	for _, change := range []func(*preparedSQL){
		func(p *preparedSQL) { p.SQL = "UPDATE items SET value=0 RETURNING id" },
		func(p *preparedSQL) { p.TransactionID = 0 },
		func(p *preparedSQL) { p.ResultRead.Statement = 2 },
		func(p *preparedSQL) { p.ResultRead.Returning = false },
		func(p *preparedSQL) { p.ResultRead.RequiresConfirmation = true },
	} {
		changed := payload
		read := *payload.ResultRead
		changed.ResultRead = &read
		change(&changed)
		if !errors.Is(makeService().reserveResultReadLocked(11, changed), ErrConflict) {
			t.Fatal("replacement source parameters were accepted", changed)
		}
	}
	for _, failed := range []bool{false, true} {
		s := makeService()
		source := s.results[10]
		if failed {
			source.status = "unknown"
		} else {
			source.expires = time.Now().Add(-time.Minute)
		}
		s.results[10] = source
		if !errors.Is(s.reserveResultReadLocked(11, payload), ErrConflict) {
			t.Fatal("expired or uncertain source authorized a reexecution")
		}
	}
}

func TestPostgresResultReadUsesExecutionStatementIndex(t *testing.T) {
	result := Result{StatementIndex: 2, RereadAvailable: true,
		ResultSets: []Result{{StatementIndex: 1, RereadAvailable: true}, {StatementIndex: 2, RereadAvailable: true}}}
	attachResultReads(&result, 30, true)
	if result.ReadExecutionID != 30 || result.ReadStatementIndex != 2 {
		t.Fatal("top result did not retain its original server statement")
	}
	for i, part := range result.ResultSets {
		if part.ReadExecutionID != 30 || part.ReadStatementIndex != i+1 {
			t.Fatal("source was replaced by a client/script display index")
		}
	}
	attachResultReads(&result, 30, false)
	if result.RereadAvailable || result.ResultSets[0].RereadAvailable || result.ResultSets[1].RereadAvailable {
		t.Fatal("uncertain result offered reexecution")
	}
}

func TestResultReadRequiresOneSavedStatement(t *testing.T) {
	for _, engine := range []string{"postgres", "oracle", "mysql", "mariadb"} {
		if !resultReadStatementSupported(engine, "SELECT ID FROM APP.ITEMS ORDER BY ID", false) {
			t.Fatal("ordinary single SELECT is not available for result reading", engine)
		}
		if resultReadStatementSupported(engine, "UPDATE APP.ITEMS SET VALUE=VALUE+1; SELECT ID FROM APP.ITEMS", false) {
			t.Fatal("result reading accepted the original mixed batch", engine)
		}
	}
	for _, tc := range []struct {
		sql       string
		returning bool
		allowed   bool
	}{
		{"SELECT ';RETURNING' AS text", false, true},
		{"SELECT nextval('items_seq')", false, true},
		{"SHOW server_version", false, true},
		{"WITH changed AS (UPDATE items SET value=value+1 RETURNING id) SELECT * FROM changed", true, true},
		{"UPDATE items SET value=value+1 RETURNING id", true, true},
		{"UPDATE items SET value=value+1 RETURNING id", false, false},
		{"UPDATE items SET value=value+1", false, false},
		{"DELETE FROM items", false, false},
		{"SELECT id FROM items", true, false},
		{"COMMIT", false, false},
		{"UPDATE items SET value=value+1; UPDATE items SET value=value+1 RETURNING id", true, false},
	} {
		if resultReadStatementSupported("postgres", tc.sql, tc.returning) != tc.allowed {
			t.Fatal("saved statement shape or RETURNING flag was not verified", tc)
		}
	}
}

func TestResultReadSelectedSelectDoesNotReplayEarlierWrite(t *testing.T) {
	write := "UPDATE APP.ITEMS SET VALUE=VALUE+1"
	selectSQL := "SELECT ID,VALUE FROM APP.ITEMS ORDER BY ID"
	makeService := func() *Service {
		return &Service{results: map[idgen.ID]cachedResult{10: {
			status: "succeeded", expires: time.Now().Add(time.Minute),
			result: Result{ResultSets: []Result{
				{StatementSQL: write},
				{StatementSQL: selectSQL, RereadAvailable: true, RereadRequiresConfirmation: true},
			}},
		}}}
	}
	for _, action := range []string{"next", "all", "refresh"} {
		payload := preparedSQL{SQL: selectSQL, ResultRead: &preparedResultRead{
			Execution: 10, Statement: 2, Action: action, RequiresConfirmation: true,
		}}
		if err := makeService().reserveResultReadLocked(11, payload); err != nil {
			t.Fatal("selected SELECT could not reserve its exact source", action, err)
		}
		for _, replacement := range []string{write, write + "; " + selectSQL} {
			changed := payload
			changed.SQL = replacement
			if !errors.Is(makeService().reserveResultReadLocked(11, changed), ErrConflict) {
				t.Fatal("earlier write or original batch substituted for selected SELECT", action)
			}
		}
		changed := payload
		read := *payload.ResultRead
		read.Statement = 1
		changed.SQL, changed.ResultRead = write, &read
		if !errors.Is(makeService().reserveResultReadLocked(11, changed), ErrConflict) {
			t.Fatal("write result acquired SELECT continuation", action)
		}
	}
}

func TestPostgresReturningWorkspaceAndToolBoundaries(t *testing.T) {
	statement := "WITH changed AS (UPDATE items SET value=value+1 RETURNING id) SELECT * FROM changed"
	if err := postgresWorkspaceAdmission(Connection{JDBCDriverID: "postgresql-42.7.14"}, statement); err != nil {
		t.Fatal("JDBC Workspace could not prepare a confirmed reexecution", err)
	}
	if !errors.Is(postgresWorkspaceAdmission(Connection{}, statement), ErrSQLReturningUnsupported) {
		t.Fatal("legacy transport lost its temporary gate")
	}
	for _, admission := range []func(string) string{ExecutionSQLAdmission, FullAccessSQLAdmission} {
		if admission(statement) != "sql_returning_unsupported" {
			t.Fatal("Workspace change expanded an AI tool boundary")
		}
	}
}

func TestPostgresResultReadSummaryDoesNotRetainContinuation(t *testing.T) {
	row := "private row"
	result := Result{RereadAvailable: true, RereadRequiresConfirmation: true, ReadExecutionID: 10,
		ReadStatementIndex: 2, ReadOffset: 100, ReadLimit: 100, StatementSQL: "UPDATE private_table RETURNING value",
		Rows: [][]*string{{&row}}, CanFetchMore: true, ResultSets: []Result{{RereadAvailable: true}}}
	summary := resultSummary(result)
	if summary.RereadAvailable || summary.RereadRequiresConfirmation || summary.ReadExecutionID != 0 || summary.ReadStatementIndex != 0 || summary.ReadOffset != 0 || summary.ReadLimit != 0 || summary.CanFetchMore || summary.StatementSQL != "" || len(summary.Rows) != 0 || len(summary.ResultSets) != 0 {
		t.Fatal("durable summary retained private rows or an unusable continuation", summary)
	}
}
