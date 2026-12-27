package alertnotify

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type notifyFixture struct {
	db      *sql.DB
	service *Service
	vault   *credential.Vault
	admin   *auth.User
	user    *auth.User
}

func newNotifyFixture(t *testing.T) *notifyFixture {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		if os.Getenv("OPSCAIRN_CI") == "1" {
			t.Fatal("CI webhook validation requires OPSCAIRN_TEST_DSN")
		}
		t.Skip("no temporary PostgreSQL configured")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || (cfg.Host != "127.0.0.1" && cfg.Host != "localhost") || cfg.Database != "opscairn_ci" {
		t.Fatal("webhook tests require the isolated loopback opscairn_ci database")
	}
	adminDB := stdlib.OpenDB(*cfg)
	name := "opscairn_notify_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := adminDB.Exec("CREATE DATABASE " + name + " TEMPLATE template0"); err != nil {
		adminDB.Close()
		t.Fatal(err)
	}
	cfg.Database = name
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() {
		db.Close()
		if _, err := adminDB.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		adminDB.Close()
	})
	schema, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users(id,username,password_hash,role) VALUES
        (101,'webhook-admin','unused','admin'), (102,'webhook-user','unused','user');
        INSERT INTO hosts(id,name) VALUES(201,'isolated-alert-host')`); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(13)
	if err != nil {
		t.Fatal(err)
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(key[:]))
	clear(key[:])
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	service := New(db, vault, audit, ids)
	t.Cleanup(service.client.CloseIdleConnections)
	return &notifyFixture{
		db:      db,
		service: service,
		vault:   vault,
		admin:   &auth.User{ID: 101, Username: "webhook-admin", Enabled: true},
		user:    &auth.User{ID: 102, Username: "webhook-user", Role: "admin", Enabled: true},
	}
}

func TestWebhookConfigEncryptionVersionsAndAuthorization(t *testing.T) {
	f := newNotifyFixture(t)
	ctx := context.Background()
	initial, err := f.service.Get(ctx, f.admin)
	if err != nil || initial.Version != 0 || initial.Enabled || initial.HasSecret || initial.URL != "" {
		t.Fatalf("unexpected unconfigured view: %+v %v", initial, err)
	}
	endpoint := "http://127.0.0.1:12345/notify?token=synthetic-query-secret"
	secret := "synthetic-shared-token"
	input := ConfigInput{Enabled: true, URL: endpoint, Secret: &secret}
	if _, err := f.service.Get(ctx, f.user); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("ordinary user read protected webhook configuration")
	}
	if _, err := f.service.Put(ctx, f.user, input); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("ordinary user saved webhook configuration")
	}
	saved, err := f.service.Put(ctx, f.admin, input)
	if err != nil || saved.Version != 1 || !saved.Enabled || !saved.HasSecret || saved.URL != endpoint {
		t.Fatalf("create configuration failed: %+v %v", saved, err)
	}
	var encrypted []byte
	if err := f.db.QueryRow("SELECT encrypted_config FROM alert_webhook_config WHERE singleton").Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{secret, endpoint, "synthetic-query-secret"} {
		if bytes.Contains(encrypted, []byte(value)) || strings.Contains(fmt.Sprint(input), value) || strings.Contains(fmt.Sprintf("%#v", input), value) || strings.Contains(fmt.Sprint(saved), value) || strings.Contains(fmt.Sprintf("%#v", saved), value) {
			t.Fatal("configuration leaked through storage or formatting")
		}
	}
	dest, err := f.service.openDestination(encrypted)
	if err != nil || dest.URL != endpoint || dest.Secret != secret {
		t.Fatal("encrypted destination did not recover under the configured vault")
	}
	input.Version, input.Secret = saved.Version, nil
	saved, err = f.service.Put(ctx, f.admin, input)
	if err != nil || saved.Version != 2 {
		t.Fatal("omitting the secret did not preserve the configuration")
	}
	if err := f.db.QueryRow("SELECT encrypted_config FROM alert_webhook_config WHERE singleton").Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	dest, err = f.service.openDestination(encrypted)
	if err != nil || dest.Secret != secret {
		t.Fatal("omitting the secret replaced the saved token")
	}
	rotated := "rotated-synthetic-token"
	input.Version, input.Secret = saved.Version, &rotated
	saved, err = f.service.Put(ctx, f.admin, input)
	if err != nil || saved.Version != 3 {
		t.Fatal("explicit secret rotation failed")
	}
	if err := f.db.QueryRow("SELECT encrypted_config FROM alert_webhook_config WHERE singleton").Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	dest, err = f.service.openDestination(encrypted)
	if err != nil || dest.Secret != rotated {
		t.Fatal("rotated token was not saved")
	}
	for _, invalid := range []string{"", " leading-space", "trailing-space ", "in\x01valid", "in\r\nvalid"} {
		input.Version, input.Secret = saved.Version, &invalid
		if _, err := f.service.Put(ctx, f.admin, input); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid token was accepted")
		}
	}
	input.Version, input.Secret = saved.Version-1, nil
	if _, err := f.service.Put(ctx, f.admin, input); !errors.Is(err, ErrConflict) {
		t.Fatal("stale configuration update was accepted")
	}
	input.Version, input.Enabled = saved.Version, false
	saved, err = f.service.Put(ctx, f.admin, input)
	if err != nil || saved.Version != 4 || saved.Enabled {
		t.Fatal("disabling the webhook failed")
	}
	var workers sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			_, err := f.service.Put(ctx, f.admin, ConfigInput{Enabled: true, URL: endpoint, Version: saved.Version})
			results <- err
		}()
	}
	workers.Wait()
	close(results)
	var succeeded, conflicted int
	for err := range results {
		if err == nil {
			succeeded++
		} else if errors.Is(err, ErrConflict) {
			conflicted++
		} else {
			t.Fatal(err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("same-version writes: success=%d conflict=%d", succeeded, conflicted)
	}
	var auditText string
	var count int
	if err := f.db.QueryRow("SELECT count(*),coalesce(string_agg(detail::text,' '),'') FROM audit_logs WHERE action='alert.webhook.update'").Scan(&count, &auditText); err != nil || count != 5 {
		t.Fatalf("committed update audits=%d %v", count, err)
	}
	for _, forbidden := range []string{endpoint, secret, rotated, "synthetic-query-secret"} {
		if strings.Contains(auditText, forbidden) {
			t.Fatal("ordinary audit retained destination secrets")
		}
	}
	if _, err := f.db.Exec("UPDATE users SET enabled=false WHERE id=101"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Get(ctx, f.admin); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("disabled administrator retained configuration access")
	}
	if _, err := f.service.Put(ctx, f.admin, input); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("disabled administrator changed configuration")
	}
}

type notifyUnavailableAudit struct{}

func (notifyUnavailableAudit) AuditEventInTx(context.Context, *sql.Tx, string, string, string, auth.AuditDetail) error {
	return auth.ErrAuditUnavailable
}

func TestWebhookConfigVaultAndAuditFailures(t *testing.T) {
	f := newNotifyFixture(t)
	ctx := context.Background()
	secret := "isolated-token"
	input := ConfigInput{Enabled: true, URL: "http://127.0.0.1:12345/notify", Secret: &secret}
	noAudit := New(f.db, f.vault, notifyUnavailableAudit{}, f.service.ids)
	defer noAudit.client.CloseIdleConnections()
	if _, err := noAudit.Put(ctx, f.admin, input); !errors.Is(err, auth.ErrAuditUnavailable) {
		t.Fatal("failed audit did not reject configuration creation")
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM alert_webhook_config").Scan(&count); err != nil || count != 0 {
		t.Fatal("failed audit did not roll back configuration")
	}
	saved, err := f.service.Put(ctx, f.admin, input)
	if err != nil {
		t.Fatal(err)
	}
	wrongVault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	for _, vault := range []*credential.Vault{nil, wrongVault} {
		service := New(f.db, vault, f.service.audit, f.service.ids)
		if _, err := service.Get(ctx, f.admin); !errors.Is(err, credential.ErrUnavailable) {
			t.Fatal("missing or wrong master key exposed configuration")
		}
		input.Version, input.Secret = saved.Version, nil
		if _, err := service.Put(ctx, f.admin, input); !errors.Is(err, credential.ErrUnavailable) {
			t.Fatal("missing or wrong master key changed configuration")
		}
		if _, err := service.Test(ctx, f.admin, saved.Version); !errors.Is(err, credential.ErrUnavailable) {
			t.Fatal("missing or wrong master key reached a probe")
		}
		service.client.CloseIdleConnections()
	}
	var encrypted []byte
	if err := f.db.QueryRow("SELECT encrypted_config FROM alert_webhook_config WHERE singleton").Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	encrypted[len(encrypted)-1] ^= 1
	if _, err := f.db.Exec("UPDATE alert_webhook_config SET encrypted_config=$1 WHERE singleton", encrypted); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Get(ctx, f.admin); !errors.Is(err, credential.ErrUnavailable) {
		t.Fatal("tampered configuration was accepted")
	}
}

func TestWebhookProbeUsesSavedVersionAndAuditedSingleAttempt(t *testing.T) {
	f := newNotifyFixture(t)
	ctx := context.Background()
	secret := "isolated-probe-token"
	var calls atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusCreated)
	bodies := make(chan []byte, 4)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-OpsCairn-Token") != secret || r.Header.Get("X-OpsCairn-Event-ID") == "" || r.Header.Get("Authorization") != "" {
			t.Error("probe did not use the agreed saved-configuration protocol")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error("probe body could not be read")
		}
		bodies <- body
		w.WriteHeader(int(status.Load()))
		_, _ = io.WriteString(w, "untrusted-private-receiver-output "+secret)
	}))
	defer receiver.Close()
	endpoint := receiver.URL + "/notify?key=isolated-query-key"
	saved, err := f.service.Put(ctx, f.admin, ConfigInput{Enabled: true, URL: endpoint, Secret: &secret})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Test(ctx, f.user, saved.Version); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("ordinary user probed the configured receiver")
	}
	for _, version := range []idgen.Long{0, saved.Version + 1} {
		if _, err := f.service.Test(ctx, f.admin, version); !errors.Is(err, ErrConflict) {
			t.Fatal("probe accepted a stale or missing configuration version")
		}
	}
	noAudit := New(f.db, f.vault, notifyUnavailableAudit{}, f.service.ids)
	defer noAudit.client.CloseIdleConnections()
	if _, err := noAudit.Test(ctx, f.admin, saved.Version); !errors.Is(err, auth.ErrAuditUnavailable) {
		t.Fatal("probe proceeded despite failed intent audit")
	}
	if calls.Load() != 0 {
		t.Fatal("unauthorized or unaudited probe reached the receiver")
	}
	result, err := f.service.Test(ctx, f.admin, saved.Version)
	if err != nil || result.Status != "delivered" || result.Code != "delivered" || result.HTTPStatus == nil || *result.HTTPStatus != http.StatusCreated || calls.Load() != 1 {
		t.Fatalf("single explicit probe failed: %+v %v", result, err)
	}
	var payload webhookEvent
	if err := json.Unmarshal(<-bodies, &payload); err != nil || payload.EventType != "monitoring.webhook.test" || payload.EventID <= 0 || payload.IncidentID != 0 || payload.Asset != nil || payload.Alert != nil {
		t.Fatal("probe impersonated a real monitoring alert")
	}
	status.Store(http.StatusServiceUnavailable)
	result, err = f.service.Test(ctx, f.admin, saved.Version)
	if err != nil || result.Status != "failed" || result.Code != "http_5xx" || result.HTTPStatus == nil || *result.HTTPStatus != http.StatusServiceUnavailable || calls.Load() != 2 {
		t.Fatalf("probe retried or exposed an unsafe result: %+v %v", result, err)
	}
	for _, forbidden := range []string{secret, endpoint, "isolated-query-key", "untrusted-private-receiver-output"} {
		if strings.Contains(fmt.Sprint(result), forbidden) {
			t.Fatal("probe result exposed protected receiver data")
		}
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM alert_webhook_deliveries").Scan(&count); err != nil || count != 0 {
		t.Fatal("explicit test created or retried a monitoring delivery")
	}
	var auditText string
	if err := f.db.QueryRow("SELECT count(*),coalesce(string_agg(detail::text,' '),'') FROM audit_logs WHERE action LIKE 'alert.webhook.test.%'").Scan(&count, &auditText); err != nil || count != 4 {
		t.Fatalf("probe audit intent/result pairs missing: %d %v", count, err)
	}
	if err := f.db.QueryRow(`SELECT count(*) FROM (SELECT detail->>'operation_id' FROM audit_logs
        WHERE action LIKE 'alert.webhook.test.%' AND detail ? 'operation_id'
        GROUP BY detail->>'operation_id' HAVING count(DISTINCT action)=2) pairs`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("probes of the same webhook should retain two independent pairs, got %d: %v", count, err)
	}
	for _, forbidden := range []string{secret, endpoint, "isolated-query-key", "untrusted-private-receiver-output"} {
		if strings.Contains(auditText, forbidden) {
			t.Fatal("probe audit exposed receiver data")
		}
	}
	saved, err = f.service.Put(ctx, f.admin, ConfigInput{Enabled: false, URL: endpoint, Version: saved.Version})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Test(ctx, f.admin, saved.Version); !errors.Is(err, ErrInvalid) || calls.Load() != 2 {
		t.Fatal("disabled webhook accepted a probe")
	}
}
