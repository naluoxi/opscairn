package systemsettings

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func TestPersonalSpaceDefaultPersistenceAndAuthorization(t *testing.T) {
	db := settingsTestDB(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO users (id,username,password_hash,role) VALUES
    (101,'capacity-admin','unused','admin'), (102,'capacity-user','unused','user')`); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(3)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	service := New(db, audit).WithPersonalSpaceDefault(3 << 30)
	admin := &auth.User{ID: 101, Username: "capacity-admin"}
	user := &auth.User{ID: 102, Username: "capacity-user", Role: "admin"}
	settings, err := service.List(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	var initial Setting
	for _, setting := range settings {
		if setting.Key == PersonalSpaceDefaultCapacityBytes {
			initial = setting
		}
	}
	if initial.Key == "" || string(initial.Value) != `"3221225472"` || initial.Version != 0 || initial.UpdatedBy != nil || initial.UpdatedAt != nil {
		t.Fatalf("configured fallback missing from settings: %+v", initial)
	}
	if capacity, err := service.PersonalSpaceDefault(ctx); err != nil || capacity != 3<<30 {
		t.Fatalf("internal fallback read: %d %v", capacity, err)
	}
	if capacity, err := New(db, audit).PersonalSpaceDefault(ctx); err != nil || capacity != 10<<30 {
		t.Fatalf("built-in fallback read: %d %v", capacity, err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM system_settings WHERE key=$1", PersonalSpaceDefaultCapacityBytes).Scan(&count); err != nil || count != 0 {
		t.Fatalf("reading fallback persisted a setting: %d %v", count, err)
	}
	if _, err := service.Put(ctx, user, PersonalSpaceDefaultCapacityBytes, json.RawMessage(`"4294967296"`), 0); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("ordinary user updated default capacity: %v", err)
	}
	first, err := service.Put(ctx, admin, PersonalSpaceDefaultCapacityBytes, json.RawMessage(`"4294967296"`), 0)
	if err != nil || first.Version != 1 || first.UpdatedBy == nil || *first.UpdatedBy != admin.ID {
		t.Fatalf("create setting: %+v %v", first, err)
	}
	if capacity, err := New(db, audit).WithPersonalSpaceDefault(5 << 30).PersonalSpaceDefault(ctx); err != nil || capacity != 4<<30 {
		t.Fatalf("persisted setting did not override startup fallback: %d %v", capacity, err)
	}
	if _, err := service.Put(ctx, admin, PersonalSpaceDefaultCapacityBytes, json.RawMessage(`"5368709120"`), 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale create version accepted: %v", err)
	}
	if _, err := New(db, unavailableAudit{}).Put(ctx, admin, PersonalSpaceDefaultCapacityBytes, json.RawMessage(`"5368709120"`), 1); err == nil {
		t.Fatal("audit failure did not roll back capacity update")
	}
	if capacity, err := service.PersonalSpaceDefault(ctx); err != nil || capacity != 4<<30 {
		t.Fatalf("failed audit changed capacity: %d %v", capacity, err)
	}
	var workers sync.WaitGroup
	results := make(chan error, 2)
	for _, value := range []string{`"5368709120"`, `"6442450944"`} {
		workers.Add(1)
		go func() {
			defer workers.Done()
			_, err := service.Put(ctx, admin, PersonalSpaceDefaultCapacityBytes, json.RawMessage(value), 1)
			results <- err
		}()
	}
	workers.Wait()
	close(results)
	var successes, conflicts int
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrConflict):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("same-version writes: successes=%d conflicts=%d", successes, conflicts)
	}
	if err := db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='system.setting.update' AND target=$1", PersonalSpaceDefaultCapacityBytes).Scan(&count); err != nil || count != 2 {
		t.Fatalf("capacity update audits=%d err=%v", count, err)
	}
	if _, err := db.Exec("UPDATE users SET enabled=false WHERE id=101"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Put(ctx, admin, PersonalSpaceDefaultCapacityBytes, json.RawMessage(`"7516192768"`), 2); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("disabled administrator updated capacity: %v", err)
	}
	if _, err := db.Exec("UPDATE system_settings SET value='null'::jsonb WHERE key=$1", PersonalSpaceDefaultCapacityBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := service.PersonalSpaceDefault(ctx); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid persisted capacity silently fell back: %v", err)
	}
}
