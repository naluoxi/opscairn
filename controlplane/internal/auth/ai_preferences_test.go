package auth

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestAIPreferencesPersistenceAndIsolation(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	other, _, err := f.svc.CreateUserWithRole(ctx, "ai-preferences-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	value, err := f.svc.AIPreferences(ctx, f.user)
	if err != nil || value.RunningInputMode != "steer" || value.Version != 0 {
		t.Fatalf("default: %+v: %v", value, err)
	}
	actor := &User{ID: f.user.ID, Username: other.Username, Role: "admin"}
	saved, err := f.svc.PutAIPreferences(ctx, actor, AIPreferences{RunningInputMode: "queue"})
	if err != nil || saved.RunningInputMode != "queue" || saved.Version != 1 {
		t.Fatalf("save: %+v: %v", saved, err)
	}
	reloaded := NewService(f.db, time.Hour, 4, f.svc.ids)
	value, err = reloaded.AIPreferences(ctx, f.user)
	if err != nil || value != saved {
		t.Fatalf("reload: %+v: %v", value, err)
	}
	value, err = reloaded.AIPreferences(ctx, other)
	if err != nil || value.RunningInputMode != "steer" || value.Version != 0 {
		t.Fatalf("another account changed: %+v: %v", value, err)
	}
	terminal, err := reloaded.Preferences(ctx, f.user)
	if err != nil || terminal.Version != 0 || terminal.TerminalFontSize != 13 {
		t.Fatalf("terminal preferences changed: %+v: %v", terminal, err)
	}
	if _, err := reloaded.PutAIPreferences(ctx, actor, AIPreferences{RunningInputMode: "steer"}); !errors.Is(err, ErrPreferencesConflict) {
		t.Fatalf("stale version accepted: %v", err)
	}
	for _, invalid := range []AIPreferences{{}, {RunningInputMode: "invalid"}, {RunningInputMode: "steer", Version: -1}} {
		if _, err := reloaded.PutAIPreferences(ctx, actor, invalid); !errors.Is(err, ErrPreferencesInvalid) {
			t.Fatalf("invalid accepted: %+v: %v", invalid, err)
		}
	}
	var auditActor string
	if err := f.db.QueryRow("SELECT actor FROM audit_logs WHERE action='user.preferences.update'").Scan(&auditActor); err != nil || auditActor != f.user.Username {
		t.Fatalf("untrusted audit identity: %q: %v", auditActor, err)
	}
	if _, err := f.db.Exec("UPDATE users SET enabled=false WHERE id=$1", f.user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.AIPreferences(ctx, actor); !errors.Is(err, ErrPreferencesDenied) {
		t.Fatalf("disabled read: %v", err)
	}
	if _, err := reloaded.PutAIPreferences(ctx, actor, saved); !errors.Is(err, ErrPreferencesDenied) {
		t.Fatalf("disabled write: %v", err)
	}
}

func TestAIPreferencesConcurrentFirstSave(t *testing.T) {
	f := newSecurityFixture(t)
	results := make(chan error, 2)
	var group sync.WaitGroup
	for _, mode := range []string{"steer", "queue"} {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := f.svc.PutAIPreferences(context.Background(), f.user, AIPreferences{RunningInputMode: mode})
			results <- err
		}()
	}
	group.Wait()
	close(results)
	var saved, conflicted int
	for err := range results {
		switch {
		case err == nil:
			saved++
		case errors.Is(err, ErrPreferencesConflict):
			conflicted++
		default:
			t.Fatal(err)
		}
	}
	if saved != 1 || conflicted != 1 {
		t.Fatalf("saved=%d conflict=%d", saved, conflicted)
	}
}

func TestAIPreferencesAuditFailureRollsBack(t *testing.T) {
	f := newSecurityFixture(t)
	if _, err := f.db.Exec(`CREATE FUNCTION reject_ai_preferences_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.action='user.preferences.update' THEN
        RAISE EXCEPTION 'test audit failure';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER reject_ai_preferences_audit BEFORE INSERT ON audit_logs
FOR EACH ROW EXECUTE FUNCTION reject_ai_preferences_audit();`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.PutAIPreferences(context.Background(), f.user, AIPreferences{RunningInputMode: "queue"}); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatalf("audit failure: %v", err)
	}
	value, err := f.svc.AIPreferences(context.Background(), f.user)
	if err != nil || value.RunningInputMode != "steer" || value.Version != 0 {
		t.Fatalf("audit failure changed preferences: %+v: %v", value, err)
	}
}
