package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func TestUserPreferencesPersistenceAndIsolation(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	other, _, err := f.svc.CreateUser(ctx, "preferences-other")
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []*User{f.user, other} {
		value, err := f.svc.Preferences(ctx, user)
		if err != nil || value.TerminalFontFamily != "hack" || value.TerminalFontSize != 13 || value.Version != 0 {
			t.Fatalf("unexpected default: %+v: %v", value, err)
		}
	}
	// Only the trusted ID selects the account; audit names come from the database.
	actor := &User{ID: f.user.ID, Username: other.Username, Role: "admin"}
	saved, err := f.svc.PutPreferences(ctx, actor, Preferences{TerminalFontFamily: "fira-code", TerminalFontSize: 22})
	if err != nil || saved.TerminalFontFamily != "fira-code" || saved.TerminalFontSize != 22 || saved.Version != 1 {
		t.Fatalf("save: %+v: %v", saved, err)
	}
	reloaded := NewService(f.db, time.Hour, 4, f.svc.ids)
	value, err := reloaded.Preferences(ctx, f.user)
	if err != nil || value != saved {
		t.Fatalf("reloaded preferences: %+v: %v", value, err)
	}
	value, err = reloaded.Preferences(ctx, other)
	if err != nil || value.TerminalFontFamily != "hack" || value.TerminalFontSize != 13 || value.Version != 0 {
		t.Fatalf("other user changed: %+v: %v", value, err)
	}
	var auditActor, target, resource string
	if err := f.db.QueryRow(`SELECT actor,target,detail->>'resource_name' FROM audit_logs WHERE action='user.preferences.update'`).Scan(&auditActor, &target, &resource); err != nil || auditActor != f.user.Username || resource != f.user.Username || target != fmt.Sprint(f.user.ID) {
		t.Fatalf("audit used untrusted actor fields: %q %q: %v", auditActor, resource, err)
	}
	for _, invalid := range []*User{nil, {}, {ID: -1}, {ID: f.user.ID + other.ID}} {
		if _, err := reloaded.Preferences(ctx, invalid); !errors.Is(err, ErrPreferencesDenied) {
			t.Fatalf("invalid actor read preferences: %v", err)
		}
		if _, err := reloaded.PutPreferences(ctx, invalid, Preferences{TerminalFontFamily: "hack", TerminalFontSize: 15}); !errors.Is(err, ErrPreferencesDenied) {
			t.Fatalf("invalid actor wrote preferences: %v", err)
		}
	}
	for _, invalid := range []Preferences{
		{TerminalFontFamily: "hack", TerminalFontSize: 0},
		{TerminalFontFamily: "hack", TerminalFontSize: 9},
		{TerminalFontFamily: "hack", TerminalFontSize: 33},
		{TerminalFontFamily: "hack", TerminalFontSize: 13, Version: -1},
		{TerminalFontSize: 13}, {TerminalFontFamily: "arbitrary-font", TerminalFontSize: 13},
	} {
		if _, err := reloaded.PutPreferences(ctx, f.user, invalid); !errors.Is(err, ErrPreferencesInvalid) {
			t.Fatalf("invalid preferences accepted: %+v: %v", invalid, err)
		}
	}
	for _, update := range []struct {
		preferences Preferences
		changed     []string
	}{
		{Preferences{TerminalFontFamily: "fira-code", TerminalFontSize: 13, Version: 1}, []string{"terminal_font_size"}},
		{Preferences{TerminalFontFamily: "jetbrains-mono", TerminalFontSize: 13, Version: 2}, []string{"terminal_font_family"}},
		{Preferences{TerminalFontFamily: "jetbrains-mono", TerminalFontSize: 13, Version: 3}, nil},
	} {
		latest, err := reloaded.PutPreferences(ctx, actor, update.preferences)
		if err != nil {
			t.Fatal(err)
		}
		var encoded []byte
		if err := f.db.QueryRow(`SELECT detail->'changed_fields' FROM audit_logs WHERE action='user.preferences.update' AND detail->>'revision'=$1`, fmt.Sprint(latest.Version)).Scan(&encoded); err != nil {
			t.Fatal(err)
		}
		var changed []string
		if len(encoded) > 0 {
			if err := json.Unmarshal(encoded, &changed); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(changed, update.changed) {
			t.Fatalf("audit changed_fields=%v want=%v", changed, update.changed)
		}
	}
	if _, err := f.db.Exec("UPDATE users SET enabled=false WHERE id=$1", f.user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.Preferences(ctx, actor); !errors.Is(err, ErrPreferencesDenied) {
		t.Fatal("disabled user read preferences", err)
	}
	if _, err := reloaded.PutPreferences(ctx, actor, Preferences{TerminalFontFamily: "hack", TerminalFontSize: 15, Version: 4}); !errors.Is(err, ErrPreferencesDenied) {
		t.Fatal("disabled user wrote preferences", err)
	}
}

func TestUserPreferencesConcurrentVersions(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	for version := 0; version < 2; version++ {
		var group sync.WaitGroup
		results := make(chan error, 2)
		for _, size := range []int{10, 32} {
			group.Add(1)
			go func() {
				defer group.Done()
				_, err := f.svc.PutPreferences(ctx, f.user, Preferences{TerminalFontFamily: "hack", TerminalFontSize: size, Version: idgen.Long(version)})
				results <- err
			}()
		}
		group.Wait()
		close(results)
		var succeeded, conflicted int
		for err := range results {
			switch {
			case err == nil:
				succeeded++
			case errors.Is(err, ErrPreferencesConflict):
				conflicted++
			default:
				t.Fatal(err)
			}
		}
		if succeeded != 1 || conflicted != 1 {
			t.Fatalf("concurrent version %d: succeeded=%d conflicted=%d", version, succeeded, conflicted)
		}
	}
	value, err := f.svc.Preferences(ctx, f.user)
	if err != nil || value.Version != 2 {
		t.Fatalf("unexpected final version: %+v: %v", value, err)
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='user.preferences.update'").Scan(&count); err != nil || count != 2 {
		t.Fatalf("successful updates and audit differ: %d: %v", count, err)
	}
}

func TestUserPreferencesAuditFailureRollsBack(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec(`
CREATE FUNCTION reject_preferences_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.action='user.preferences.update' THEN
        RAISE EXCEPTION 'test audit failure';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER reject_preferences_audit BEFORE INSERT ON audit_logs
FOR EACH ROW EXECUTE FUNCTION reject_preferences_audit();`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.PutPreferences(ctx, f.user, Preferences{TerminalFontFamily: "fira-code", TerminalFontSize: 18}); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatal("audit failure was ignored", err)
	}
	value, err := f.svc.Preferences(ctx, f.user)
	if err != nil || value.TerminalFontFamily != "hack" || value.TerminalFontSize != 13 || value.Version != 0 {
		t.Fatalf("failed transaction changed preferences: %+v: %v", value, err)
	}
}
