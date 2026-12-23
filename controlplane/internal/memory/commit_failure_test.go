package memory

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"os"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// This connector still commits to the real isolated PostgreSQL database. It
// injects only the loss of the successful COMMIT reply seen by database/sql.
type lostCommitConnector struct {
	driver.Connector
	lose *atomic.Bool
}

func (c lostCommitConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return lostCommitConn{Conn: conn, lose: c.lose}, nil
}

type lostCommitConn struct {
	driver.Conn
	lose *atomic.Bool
}

func (c lostCommitConn) BeginTx(ctx context.Context, opt driver.TxOptions) (driver.Tx, error) {
	conn, ok := c.Conn.(driver.ConnBeginTx)
	if !ok {
		return nil, errors.New("PostgreSQL driver lacks BeginTx")
	}
	tx, err := conn.BeginTx(ctx, opt)
	if err != nil {
		return nil, err
	}
	return lostCommitTx{Tx: tx, lose: c.lose}, nil
}

type lostCommitTx struct {
	driver.Tx
	lose *atomic.Bool
}

func (t lostCommitTx) Commit() error {
	if err := t.Tx.Commit(); err != nil {
		return err
	}
	if t.lose.CompareAndSwap(true, false) {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func TestUnknownCommitUsesOriginalReceipt(t *testing.T) {
	testUnknownCommitUsesOriginalReceipt(t, Source{Kind: "manual", RequestID: "original-unknown-commit"})
}

func TestScopedMemoryUnknownCommitUsesOriginalReceipt(t *testing.T) {
	testUnknownCommitUsesOriginalReceipt(t, MCPSource("123", testHosts{}, func(context.Context) error { return nil }))
}

func testUnknownCommitUsesOriginalReceipt(t *testing.T, source Source) {
	t.Helper()
	f := newFixture(t)
	cfg, err := pgx.ParseConfig(os.Getenv("OPSCAIRN_TEST_DSN"))
	if err != nil {
		t.Fatal("invalid isolated PostgreSQL configuration")
	}
	if err := f.db.QueryRow("SELECT current_database()").Scan(&cfg.Database); err != nil {
		t.Fatal(err)
	}
	lose := &atomic.Bool{}
	lose.Store(true)
	db := sql.OpenDB(lostCommitConnector{Connector: stdlib.GetConnector(*cfg), lose: lose})
	t.Cleanup(func() { db.Close() })
	service := New(db, f.service.ids, f.service.audit)
	input := SaveInput{Kind: Personal, Content: "committed despite lost reply\nprotected content"}
	if _, err := service.Save(f.ctx, f.alice, input, source); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("unknown COMMIT was not preserved: %v", err)
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM memory_entries").Scan(&count); err != nil || count != 1 {
		t.Fatalf("real committed fact missing: %d %v", count, err)
	}
	result, err := f.service.Save(f.ctx, f.alice, input, source)
	if err != nil || !result.Replayed || result.Entry.Version != 1 || !result.Changed {
		t.Fatalf("original receipt was not recovered: %#v %v", result, err)
	}
	for _, table := range []string{"memory_entries", "memory_entry_versions", "memory_mutations"} {
		if err := f.db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 1 {
			t.Fatalf("receipt lookup repeated %s: %d %v", table, count, err)
		}
	}
}
