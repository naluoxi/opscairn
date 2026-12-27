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

	// Rows 1 and 5 have identical xmin values a full epoch apart.
	// Rows 2 and 4 were in flight. Rows 6–8 predate migration or restore.
	const snapshot = "4294967295:4294967301:4294967295,4294967300"
	var visible string
	err = conn.QueryRow(t.Context(), `
 SELECT string_agg(id::text, ',' ORDER BY id)
 FROM (VALUES (1,'5'::xid,'5'::xid8), (2,'4294967295','4294967295'),
              (3,'3','4294967299'), (4,'4','4294967300'), (5,'5','4294967301'),
              (6,'5',NULL), (7,'6','4294967300'), (8,'5','8589934597')) AS a(id,xmin,insert_xid)
 CROSS JOIN (SELECT '4294967303'::xid8 AS current_xmax) AS bound
 WHERE `+auditRowVisible, snapshot).Scan(&visible)
	if err != nil {
		t.Fatal(err)
	}
	if visible != "1,3,6,7,8" {
		t.Fatalf("visible row IDs across wrap = %s", visible)
	}
}
