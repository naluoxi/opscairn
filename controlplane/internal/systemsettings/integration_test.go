package systemsettings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func settingsTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		if os.Getenv("OPSCAIRN_CI") == "1" {
			t.Fatal("CI settings validation requires OPSCAIRN_TEST_DSN")
		}
		t.Skip("no temporary PostgreSQL configured")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || (cfg.Host != "127.0.0.1" && cfg.Host != "localhost") || cfg.Database != "opscairn_ci" {
		t.Fatal("settings tests require the isolated loopback opscairn_ci database")
	}
	admin := stdlib.OpenDB(*cfg)
	name := "opscairn_settings_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec("CREATE DATABASE " + name + " TEMPLATE template0"); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	cfg.Database = name
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() {
		db.Close()
		if _, err := admin.Exec("DROP DATABASE " + name); err != nil {
			t.Error(err)
		}
		admin.Close()
	})
	schema, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	return db
}

type unavailableAudit struct{}

func (unavailableAudit) AuditEventInTx(context.Context, *sql.Tx, string, string, string, auth.AuditDetail) error {
	return errors.New("audit unavailable")
}

func TestSettingsPersistenceAndAuthorization(t *testing.T) {
	db := settingsTestDB(t)
	ctx := context.Background()
	if _, err := db.Exec(`
INSERT INTO users (id,username,password_hash,role) VALUES
    (101,'settings-admin','unused','admin'), (102,'settings-user','unused','user');
INSERT INTO ai_models (id,name,protocol,base_url,model,system_prompt,cache_mode,encrypted_key,max_output_tokens,enabled)
VALUES
    (201,'review','responses','https://example.invalid','review-model','','default',''::bytea,1000,true),
    (202,'disabled','responses','https://example.invalid','review-model','','default',''::bytea,1000,false);`); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(1)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	service := New(db, audit)
	admin := &auth.User{ID: 101, Username: "settings-admin"}
	user := &auth.User{ID: 102, Username: "settings-user", Role: "admin"}
	initial, err := service.List(ctx, admin)
	if err != nil || len(initial) != 3 || string(initial[0].Value) != "null" || initial[0].Version != 0 || initial[0].UpdatedBy != nil || initial[0].UpdatedAt != nil {
		t.Fatalf("unexpected defaults: %+v: %v", initial, err)
	}
	if snapshot, err := service.ApprovalReview(ctx); err != nil || snapshot.ModelID != 0 || snapshot.Version != 0 {
		t.Fatalf("unset review config: %+v: %v", snapshot, err)
	}
	if _, err := service.List(ctx, user); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("ordinary user could read system settings", err)
	}
	if _, err := service.Put(ctx, user, ApprovalReviewModelID, json.RawMessage(`"201"`), 0); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("ordinary user could write system settings", err)
	}
	first, err := service.Put(ctx, admin, ApprovalReviewModelID, json.RawMessage(`"201"`), 0)
	if err != nil || first.Version != 1 || first.UpdatedBy == nil || *first.UpdatedBy != admin.ID || first.UpdatedAt == nil {
		t.Fatalf("first update: %+v: %v", first, err)
	}
	for _, id := range []string{`"202"`, `"999"`} {
		if _, err := service.Put(ctx, admin, ApprovalReviewModelID, json.RawMessage(id), 1); !errors.Is(err, ErrInvalid) {
			t.Fatal("unavailable model accepted", id, err)
		}
	}
	if _, err := service.Put(ctx, admin, ApprovalReviewModelID, json.RawMessage("null"), 0); !errors.Is(err, ErrConflict) {
		t.Fatal("existing setting accepted create version", err)
	}
	if _, err := New(db, unavailableAudit{}).Put(ctx, admin, ApprovalReviewModelID, json.RawMessage("null"), 1); err == nil {
		t.Fatal("audit failure was ignored")
	}
	if snapshot, err := service.ApprovalReview(ctx); err != nil || snapshot.ModelID != 201 || snapshot.Version != 1 {
		t.Fatalf("failed update changed configuration: %+v: %v", snapshot, err)
	}
	cleared, err := service.Put(ctx, admin, ApprovalReviewModelID, json.RawMessage("null"), 1)
	if err != nil || cleared.Version != 2 || string(cleared.Value) != "null" {
		t.Fatalf("clear config: %+v: %v", cleared, err)
	}
	if _, err := service.Put(ctx, admin, ApprovalReviewModelID, json.RawMessage(`"201"`), 1); !errors.Is(err, ErrConflict) {
		t.Fatal("stale update accepted", err)
	}
	var group sync.WaitGroup
	results := make(chan error, 2)
	for _, value := range []json.RawMessage{json.RawMessage(`"201"`), json.RawMessage("null")} {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := service.Put(ctx, admin, ApprovalReviewModelID, value, 2)
			results <- err
		}()
	}
	group.Wait()
	close(results)
	var success, conflict int
	for err := range results {
		switch {
		case err == nil:
			success++
		case errors.Is(err, ErrConflict):
			conflict++
		default:
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("concurrent update results: success=%d conflict=%d", success, conflict)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='system.setting.update'").Scan(&count); err != nil || count != 3 {
		t.Fatalf("committed update audits=%d: %v", count, err)
	}
	if _, err := db.Exec("UPDATE users SET enabled=false WHERE id=101"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.List(ctx, admin); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("disabled administrator could read settings", err)
	}
	if _, err := service.Put(ctx, admin, ApprovalReviewModelID, json.RawMessage("null"), 3); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("disabled administrator could update settings", err)
	}
}
