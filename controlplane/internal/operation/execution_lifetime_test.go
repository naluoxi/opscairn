package operation

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func TestIdleReviewDiscardsStaleRevocation(t *testing.T) {
	f := newExecutionProgressFixture(t)
	item := f.job.item
	id := item.binding.ID
	// Drive the review directly so no ticker can retire the fixture mid-test.
	s := &ExecutionService{
		ctx: t.Context(), db: f.db, audit: f.audit, vault: f.vault,
		access: f.service.access, hub: f.service.hub,
		sessions: map[idgen.ID]*managedExecution{id: item},
	}
	s.reviewIdleSession(id, item.touched.Add(executionIdleLease))
	if s.sessions[id] != item {
		t.Fatal("idle lease expired an active job")
	}
	raw, _ := json.Marshal(f.job.request)
	if _, err := s.Execute(t.Context(), f.actor, f.token, item.conversation, 0, "execute_shell", raw, nil); ExecutionErrorCode(err) != "execution_busy" {
		t.Fatalf("active job admitted another command: %v", err)
	}
	item.job = nil

	// Pause the login lookup after the snapshot, then advance the session
	// revision as a completed operation would. The old result must be ignored.
	if _, err := f.db.Exec("UPDATE sessions SET revoked_at=now() WHERE id=$1", item.login); err != nil {
		t.Fatal(err)
	}
	f.db.SetMaxOpenConns(1)
	conn, err := f.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	before := f.db.Stats().WaitCount
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.reviewIdleSession(id, time.Now())
	}()
	deadline := time.Now().Add(2 * time.Second)
	for f.db.Stats().WaitCount == before {
		if time.Now().After(deadline) {
			t.Fatal("idle review did not reach the login lookup")
		}
		time.Sleep(time.Millisecond)
	}
	current, err := s.lockSession(t.Context(), f.actor, f.token, item.conversation, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.lockSession(t.Context(), f.actor, f.token, item.conversation, id); ExecutionErrorCode(err) != "execution_busy" {
		t.Fatalf("concurrent session operation: %v", err)
	}
	current.binding.Revision++
	current.op.Unlock()
	conn.Close()
	<-done
	if s.sessions[id] != item || item.binding.State != "active" {
		t.Fatal("late revocation retired a newer session revision")
	}
	s.reviewIdleSession(id, time.Now())
	if s.sessions[id] != nil {
		t.Fatal("fresh revocation did not retire the idle session")
	}
}

func TestExecutionIdleExpiryIsConversationScoped(t *testing.T) {
	f := newExecutionProgressFixture(t)
	item := f.job.item
	item.job = nil
	id := item.binding.ID
	s := &ExecutionService{ctx: t.Context(), db: f.db, audit: f.audit, vault: f.vault, access: f.service.access, hub: f.service.hub, sessions: map[idgen.ID]*managedExecution{id: item}}
	s.reviewIdleSession(id, item.touched.Add(executionIdleLease))
	if _, err := s.lockSession(t.Context(), f.actor, f.token, item.conversation, id); ExecutionErrorCode(err) != "execution_session_expired" {
		t.Fatalf("expiry: %v", err)
	}
	if _, err := s.lockSession(t.Context(), f.actor, f.token, item.conversation+1, id); err == nil || ExecutionErrorCode(err) == "execution_session_expired" {
		t.Fatalf("expiry leaked: %v", err)
	}
}
