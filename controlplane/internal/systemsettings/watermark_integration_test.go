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

func TestWatermarkPersistenceAuthorizationAndAudit(t *testing.T) {
	db := settingsTestDB(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO users (id,username,password_hash,role) VALUES
    (101,'watermark-admin','unused','admin'), (102,'watermark-user','unused','user')`); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(4)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	service := New(db, audit)
	admin := &auth.User{ID: 101, Username: "watermark-admin"}
	user := &auth.User{ID: 102, Username: "watermark-user", Role: "admin"}
	initial, err := service.Watermark(ctx, user)
	if err != nil || initial.Key != Watermark || initial.Version != 0 || initial.UpdatedAt != nil || initial.UpdatedBy != nil || string(initial.Value) != `{"enabled":false,"text":"","gap_x":160,"gap_y":120,"angle":-22}` {
		t.Fatalf("default watermark: %+v %v", initial, err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM system_settings WHERE key=$1", Watermark).Scan(&count); err != nil || count != 0 {
		t.Fatalf("default read persisted a row: %d %v", count, err)
	}
	for _, actor := range []*auth.User{nil, {ID: 0, Role: "admin"}, {ID: 999, Role: "admin"}} {
		if _, err := service.Watermark(ctx, actor); !errors.Is(err, authz.ErrDenied) {
			t.Fatalf("non-user watermark read: %+v %v", actor, err)
		}
	}
	value := json.RawMessage(`{"enabled":true,"text":"研发 <b>plain</b>","gap_x":0,"gap_y":500,"angle":90}`)
	if _, err := service.Put(ctx, user, Watermark, value, 0); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("ordinary user wrote watermark using stale admin role: %v", err)
	}
	first, err := service.Put(ctx, admin, Watermark, value, 0)
	if err != nil || first.Version != 1 || first.UpdatedBy == nil || *first.UpdatedBy != admin.ID || first.UpdatedAt == nil {
		t.Fatalf("save watermark: %+v %v", first, err)
	}
	read, err := New(db, audit).Watermark(ctx, user)
	var config WatermarkConfig
	if err != nil || read.Version != first.Version || json.Unmarshal(read.Value, &config) != nil || config.Text != "研发 <b>plain</b>" || !config.Enabled || config.GapX != 0 || config.GapY != 500 || config.Angle != 90 {
		t.Fatalf("persisted watermark changed: %+v %v", read, err)
	}
	if _, err := service.Put(ctx, admin, Watermark, initial.Value, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale create accepted: %v", err)
	}
	if _, err := New(db, unavailableAudit{}).Put(ctx, admin, Watermark, initial.Value, 1); err == nil {
		t.Fatal("watermark write ignored audit failure")
	}
	read, err = service.Watermark(ctx, user)
	var afterFailure WatermarkConfig
	if err != nil || read.Version != 1 || json.Unmarshal(read.Value, &afterFailure) != nil || afterFailure != config {
		t.Fatalf("audit failure changed watermark: %+v %v", read, err)
	}
	var workers sync.WaitGroup
	results := make(chan error, 2)
	for _, next := range []json.RawMessage{initial.Value, value} {
		workers.Add(1)
		go func() {
			defer workers.Done()
			_, err := service.Put(ctx, admin, Watermark, next, 1)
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
		t.Fatalf("same-version writes: success=%d conflict=%d", successes, conflicts)
	}
	if err := db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='system.setting.update' AND target=$1 AND detail->>'resource_name'='全局水印'", Watermark).Scan(&count); err != nil || count != 2 {
		t.Fatalf("watermark audit count=%d: %v", count, err)
	}
	if _, err := db.Exec("UPDATE users SET enabled=false WHERE id=102"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Watermark(ctx, user); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("disabled user read watermark: %v", err)
	}
	if _, err := db.Exec("UPDATE system_settings SET value='null'::jsonb WHERE key=$1", Watermark); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Watermark(ctx, admin); !errors.Is(err, ErrInvalid) {
		t.Fatalf("corrupt watermark silently became default: %v", err)
	}
}
