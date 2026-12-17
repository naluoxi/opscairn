package dbworkspace

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type updatingGateway struct {
	*gateway.Service
	updating            atomic.Bool
	startAfterAdmission atomic.Bool
}

func (g *updatingGateway) CheckDatabaseAdmission(context.Context, *auth.User, idgen.ID) error {
	if g.updating.Load() {
		return agentapi.ErrAgentUpdating
	}
	if g.startAfterAdmission.Swap(false) {
		g.updating.Store(true)
	}
	return nil
}

func (g *updatingGateway) Dial(ctx context.Context, actor *auth.User, kind string, id idgen.ID, address string, port int) (net.Conn, error) {
	if g.updating.Load() {
		return nil, fmt.Errorf("driver details: %w", agentapi.ErrAgentUpdating)
	}
	return g.Service.Dial(ctx, actor, kind, id, address, port)
}

func TestDatabaseGatewayUpdate(t *testing.T) {
	s, actor, token, target := newQueryTestService(t)
	g := &updatingGateway{Service: gateway.New(s.db, s.access, s.audit, nil, nil)}
	s.gateway = g
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	blocked := func(err error) {
		t.Helper()
		if err != agentapi.ErrAgentUpdating {
			t.Fatalf("expected sanitized agent_updating, got %v", err)
		}
	}
	g.updating.Store(true)
	blocked(s.Test(ctx, actor, target))
	for _, engine := range []string{"mysql", "mariadb"} {
		secret := "test-only"
		id, err := s.Save(ctx, actor, 0, Input{
			Name: engine, Engine: engine, Address: "127.0.0.1", Port: 3306,
			Database: "lab", Username: "lab", TLSMode: "disable", Password: &secret,
		})
		check(err)
		blocked(s.Test(ctx, actor, id))
		_, err = s.Metadata(ctx, actor, id, "schemas", "", "")
		blocked(err)
	}
	_, err := s.Metadata(ctx, actor, target, "schemas", "", "")
	blocked(err)
	_, err = s.BeginTransaction(ctx, actor, token, target)
	blocked(err)
	_, err = s.OpenExecutionSession(ctx, actor, token, target)
	blocked(err)
	_, err = s.QueryReadOnly(ctx, actor, token, target, 1, "SELECT 1")
	if !errors.Is(err, agentapi.ErrAgentUpdating) {
		t.Fatalf("dial rejection lost: %v", err)
	}

	g.updating.Store(false)
	tx, err := s.BeginTransaction(ctx, actor, token, target)
	check(err)
	prepared, err := s.PrepareInTransaction(ctx, actor, token, target, "SELECT 1", false, tx.ID)
	check(err)
	session, err := s.OpenExecutionSession(ctx, actor, token, target)
	check(err)
	defer session.Close()
	_, revision, _, err := session.Apply(ctx, actor, token, "begin", "", 0)
	check(err)
	g.updating.Store(true)
	if err := s.Run(ctx, actor, "not-the-owner-session", prepared.ID, prepared.Digest); !errors.Is(err, ErrConflict) {
		t.Fatalf("admission leaked across login boundaries: %v", err)
	}
	blocked(s.Run(ctx, actor, token, prepared.ID, prepared.Digest))
	_, err = s.EndTransaction(ctx, actor, token, tx.ID, true, tx.Revision)
	blocked(err)
	_, err = s.GetExecutionSessionContext(ctx, actor, token, session.ID)
	blocked(err)
	_, err = session.InspectSQL(ctx, actor, token, "SELECT 1")
	blocked(err)
	for _, action := range []string{"execute", "commit"} {
		_, current, state, err := session.Apply(ctx, actor, token, action, "SELECT 1", revision)
		blocked(err)
		if current != revision || state != "transaction" {
			t.Fatalf("rejected %s changed the original session: %d %s", action, current, state)
		}
	}
	_, _, state, err := session.Apply(ctx, actor, token, "rollback", "", revision)
	check(err)
	if state != "rolled_back" {
		t.Fatal(state)
	}

	// The upgrade starts between confirming the prepared request and the
	// worker acquiring the transaction lock. No driver statement is allowed.
	g.updating.Store(false)
	g.startAfterAdmission.Store(true)
	check(s.Run(ctx, actor, token, prepared.ID, prepared.Digest))
	deadline := time.Now().Add(5 * time.Second)
	for {
		item, err := s.Status(ctx, actor, token, prepared.ID)
		check(err)
		if item.Status != "running" || time.Now().After(deadline) {
			if item.Status != "failed" || item.Result == nil || item.Result.ErrorCode != "agent_updating" || item.Result.StatementCount != 0 {
				t.Fatalf("late refusal: %+v", item)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	ended, err := s.EndTransaction(ctx, actor, token, tx.ID, false, tx.Revision)
	check(err)
	if ended.Outcome != "rolled_back" {
		t.Fatal(ended.Outcome)
	}
	for _, action := range []string{"database.transaction.expired", "database.sql.failed"} {
		var outcome, reason string
		check(s.db.QueryRow(`SELECT detail->>'outcome',detail->>'reason_code' FROM audit_logs WHERE action=$1`, action).Scan(&outcome, &reason))
		if outcome != "denied" || reason != "agent_updating" {
			t.Fatalf("unexpected %s audit: %s %s", action, outcome, reason)
		}
	}
	g.updating.Store(false)
	check(s.Test(ctx, actor, target))
}
