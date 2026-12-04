package dbworkspace

import (
	"context"
	"errors"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

func TestJDBCSelectAdmissionDoesNotPromoteRowProducingWrites(t *testing.T) {
	for _, engine := range []string{"mysql", "mariadb", "oracle"} {
		for _, sql := range []string{"UPDATE items SET value=1", "DELETE FROM items", "EXPLAIN SELECT 1", "SELECT 1; DELETE FROM items"} {
			if jdbcSelectSQL(engine, sql) {
				t.Fatal("non-SELECT became eligible for result reexecution", engine, sql)
			}
		}
	}
	for _, test := range []struct{ engine, sql string }{
		{"mysql", "SELECT 'UPDATE items SET value=1'"},
		{"mariadb", "SELECT 1 UNION ALL SELECT 2"},
		{"oracle", "SELECT 'DELETE FROM items' FROM dual"},
	} {
		if !jdbcSelectSQL(test.engine, test.sql) {
			t.Fatal("ordinary SELECT lost paging capability", test)
		}
	}
}

func TestJDBCSelectWindowCancelledBeforeDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	budget := resultBudget{rows: MaxRows, bytes: MaxBytes}
	_, native, err := jdbcResultWindow(ctx, nil, "mysql", "SELECT 1", 0, 100, &budget)
	if !errors.Is(err, context.Canceled) || !native.Known || native.Dispatched {
		t.Fatal("cancelled window lost its no-dispatch proof", native, err)
	}
}

func TestMySQLSelectCancelledBeforeDispatchKeepsManualTransaction(t *testing.T) {
	for _, statement := range []string{"SELECT 1", "SELECT 1; SELECT 2"} {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		item := &transactionSession{jdbc: &jdbcworker.Session{}, connection: Connection{Engine: "mysql"},
			view: Transaction{State: "active", Revision: 7}}
		var service *Service
		var result Result
		count := 0
		status := service.executeMySQLInTransaction(ctx, item, 1, preparedSQL{SQL: statement}, &result, &count)
		if status != "expired" || count != 0 || item.view.State != "active" || item.view.Revision != 7 {
			t.Fatal("pre-dispatch cancellation changed the original transaction", status, count, item.view)
		}
	}
}
