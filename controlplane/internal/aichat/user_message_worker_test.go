package aichat

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

type messageReadFailureConnector struct {
	driver.Connector
	fail *atomic.Bool
}

func (c messageReadFailureConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return messageReadFailureConn{Conn: conn.(*stdlib.Conn), fail: c.fail}, nil
}

type messageReadFailureConn struct {
	*stdlib.Conn
	fail *atomic.Bool
}

func (c messageReadFailureConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "mode='queue' AND status='pending' ORDER BY id LIMIT 1") && c.fail.CompareAndSwap(true, false) {
		return nil, errors.New("controlled temporary queue observation failure")
	}
	return c.Conn.QueryContext(ctx, query, args)
}

func TestQueueWorkerRecoversFromTemporaryObservationFailure(t *testing.T) {
	f := newBackgroundFixture(t)
	cfg, err := pgx.ParseConfig(os.Getenv("OPSCAIRN_TEST_DSN"))
	if err != nil {
		t.Fatal("invalid isolated database configuration")
	}
	var schema string
	if err := f.db.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	cfg.RuntimeParams["search_path"] = schema
	fail := &atomic.Bool{}
	fail.Store(true)
	db := sql.OpenDB(messageReadFailureConnector{Connector: stdlib.GetConnector(*cfg), fail: fail})
	t.Cleanup(func() { db.Close() })
	f.service.db = db
	run, done, first := startMessageRun(t, f)
	message := submitMessage(t, f, run.turn.ID, "queue", "queue-after-observation-error")
	close(first.release)
	if turn := messageTurn(t, done); turn.Status != "completed" {
		t.Fatal("original turn failed", turn.Error)
	}
	request := f.next(t)
	if fail.Load() || !strings.Contains(string(request.body), message.Content) {
		t.Fatal("queue observation did not recover")
	}
	close(request.release)
	waitMessages(t, f, 2)
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM ai_turns WHERE input=$1", message.Content).Scan(&count); err != nil || count != 1 {
		t.Fatal("read retry duplicated queued admission", count, err)
	}
}

func TestQueueInvalidSourceDoesNotInterruptFollowingValidSession(t *testing.T) {
	for _, failure := range []string{"missing-runtime", "revoked-session", "expired-session"} {
		t.Run(failure, func(t *testing.T) {
			f := newBackgroundFixture(t)
			run, done, first := startMessageRun(t, f)
			// This independent persisted login belongs to the same real user;
			// original execution and the following input retain f.token.
			sourceToken := "isolated-second-login-" + fmt.Sprint(f.service.ids.NewID())
			if _, err := f.db.Exec("INSERT INTO sessions(id,user_id,expires_at) VALUES($1,$2,clock_timestamp()+interval '1 hour')", secrets.Hash(sourceToken), f.actor.ID); err != nil {
				t.Fatal(err)
			}
			message, err := f.service.SubmitMessage(context.Background(), f.actor, sourceToken, f.conversation,
				MessageInput{RequestID: "invalid-source-" + failure, TargetTurnID: run.turn.ID, Mode: "queue", Content: "invalid-source-input"})
			if err != nil {
				t.Fatal(err)
			}
			following := submitMessage(t, f, run.turn.ID, "queue", "valid-following-input")
			switch failure {
			case "missing-runtime":
				f.service.mu.Lock()
				delete(f.service.messageSessions, message.ID)
				f.service.mu.Unlock()
			case "revoked-session":
				if err := f.audit.RevokeSession(context.Background(), sourceToken); err != nil {
					t.Fatal(err)
				}
			case "expired-session":
				if _, err := f.db.Exec("UPDATE sessions SET expires_at=clock_timestamp()-interval '1 minute' WHERE id=$1", secrets.Hash(sourceToken)); err != nil {
					t.Fatal(err)
				}
			}
			close(first.release)
			if turn := messageTurn(t, done); turn.Status != "completed" {
				t.Fatal("source A invalidated unrelated current execution", turn.Error)
			}
			request := f.next(t)
			if !strings.Contains(string(request.body), following.Content) || strings.Contains(string(request.body), message.Content) {
				t.Fatal("invalid source A changed source B input")
			}
			close(request.release)
			waitMessages(t, f, 2)
			messages, err := f.service.Messages(context.Background(), f.actor, f.conversation)
			if err != nil || len(messages) != 2 || messages[0].Status != "interrupted" || messages[1].Status != "included" {
				t.Fatal("single source failure interrupted another valid login", messages, err)
			}
		})
	}
}
