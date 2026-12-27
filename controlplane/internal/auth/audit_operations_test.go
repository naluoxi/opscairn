package auth

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestAuditVisibilityAcrossTransactionWrap(t *testing.T) {
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal("cannot connect to test database")
	}
	defer conn.Close(context.Background())

	// The saved snapshot spans a wrap. Transactions 4294967295 and 4
	// were still running, and 5 started after the snapshot was taken.
	const snapshot = "4294967295:4294967301:4294967295,4294967300"
	var visible string
	err = conn.QueryRow(t.Context(), `
 SELECT string_agg(a.xmin::text, ',' ORDER BY a.id)
 FROM (VALUES (1,'4294967294'::xid), (2,'4294967295'), (3,'3'), (4,'4'), (5,'5')) AS a(id,xmin)
 CROSS JOIN (SELECT 4294967302::bigint AS last_xid) AS bound
 WHERE `+auditRowVisible, snapshot).Scan(&visible)
	if err != nil {
		t.Fatal(err)
	}
	if visible != "4294967294,3" {
		t.Fatalf("visible transaction IDs across wrap = %s", visible)
	}
}
