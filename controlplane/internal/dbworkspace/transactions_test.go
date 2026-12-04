package dbworkspace

import (
	"context"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

func TestTransactionLeaseReconnectFencesOldSocket(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	item := &transactionSession{ctx: ctx, cancel: cancel, view: Transaction{State: "active", LeaseUntil: time.Now().Add(time.Minute)}}
	item.live.Store(true)
	old, oldRenew, oldDetach, err := item.attach()
	if err != nil {
		t.Fatal(err)
	}
	current, renew, detach, err := item.attach()
	if err != nil || old.Err() == nil || current.Err() != nil || oldRenew() {
		t.Fatal("reconnect failed to fence the old browser socket")
	}
	deadline := item.view.LeaseUntil
	oldDetach()
	if !item.view.LeaseUntil.Equal(deadline) || !renew() {
		t.Fatal("old socket changed the new connection's lease")
	}
	detach()
	if current.Err() == nil || renew() || time.Until(item.view.LeaseUntil) < 59*time.Second {
		t.Fatal("disconnect did not preserve the one-minute grace")
	}
	item.view.LeaseUntil = time.Now().Add(-time.Second)
	if renew() {
		t.Fatal("expired connection renewed its lease")
	}
	if _, _, _, err := item.attach(); err == nil {
		t.Fatal("expired transaction was resurrected")
	}
}

func TestTransactionOwnershipAndSharedAdmission(t *testing.T) {
	actor := &auth.User{ID: 1}
	item := &transactionSession{actor: actor, sessionHash: secrets.Hash("login-one")}
	item.live.Store(true)
	s := &Service{vault: &credential.Vault{}, access: &authz.Service{}, transactions: map[idgen.ID]*transactionSession{3: item}, active: map[idgen.ID]running{
		4: {user: 1}, 5: {user: 1, transaction: 3},
	}}
	if got, err := s.transaction(actor, "login-one", 3); err != nil || got != item {
		t.Fatal("owner could not access their transaction")
	}
	for _, check := range []struct {
		actor *auth.User
		token string
	}{{&auth.User{ID: 2}, "login-one"}, {actor, "different-login"}} {
		if _, err := s.transaction(check.actor, check.token, 3); err == nil {
			t.Fatal("another user or login session acquired the transaction")
		}
	}
	if usage := s.userDatabaseUsageLocked(1); usage != 2 {
		t.Fatal("pinned connection was double-counted or not reserved", usage)
	}
	item.live.Store(false)
	if usage := s.userDatabaseUsageLocked(1); usage != 1 {
		t.Fatal("closed transaction retained its admission slot", usage)
	}
}

func TestMixedStatementBoundaries(t *testing.T) {
	statement := "SELECT ';'; UPDATE campus SET name=$$a;b$$ RETURNING id; SELECT 3"
	parts := batchStatements(statement)
	if len(parts) != 3 || len(readOnlyStatements(statement)) != 0 {
		t.Fatal("mixed script boundaries or confirmation classification changed")
	}
	if len(batchStatements("BEGIN; UPDATE campus SET name='x'; COMMIT")) != 0 {
		t.Fatal("transaction control bypassed the original multi-statement rejection")
	}
}
