package alertnotify

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
)

func queueEvent(id, incident idgen.ID, phase string) monitoralerts.Event {
	now := time.Now().UTC()
	value := float64(95)
	reason := "threshold_exceeded"
	if phase == "recovered" {
		value, reason = 50, "recovered"
	}
	if phase == "closed" {
		reason = "policy_changed"
	}
	return monitoralerts.Event{ID: id, IncidentID: incident, HostID: incident + 10000, HostName: "receiver-fixture-" + strconv.FormatInt(int64(incident), 10), AgentID: "must-not-leave-platform", Kind: monitoralerts.CPU,
		Phase: phase, Reason: reason, Value: &value, Threshold: 90, RecoveryThreshold: 80, HoldSeconds: 60,
		RuleVersion: 1, SampledAt: &now, OccurredAt: now}
}

func persistQueueEvent(t *testing.T, tx *sql.Tx, event monitoralerts.Event) {
	t.Helper()
	if _, err := tx.Exec("INSERT INTO hosts(id,name) VALUES($1,$2) ON CONFLICT(id) DO NOTHING", event.HostID, event.HostName); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO monitor_alert_incidents
(id,host_id,host_name,agent_id,kind,rule_version,threshold,recovery_threshold,hold_seconds,state,opened_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'active',$10) ON CONFLICT(id) DO NOTHING`, event.IncidentID, event.HostID, event.HostName, event.AgentID,
		event.Kind, event.RuleVersion, event.Threshold, event.RecoveryThreshold, event.HoldSeconds, event.OccurredAt); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO monitor_alert_events
(id,incident_id,host_id,host_name,agent_id,kind,phase,reason,value,threshold,recovery_threshold,hold_seconds,rule_version,sampled_at,occurred_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`, event.ID, event.IncidentID, event.HostID, event.HostName, event.AgentID,
		event.Kind, event.Phase, event.Reason, event.Value, event.Threshold, event.RecoveryThreshold, event.HoldSeconds, event.RuleVersion, event.SampledAt, event.OccurredAt); err != nil {
		t.Fatal(err)
	}
}

func commitQueueEvent(t *testing.T, fixture *notifyFixture, event monitoralerts.Event) {
	t.Helper()
	tx, err := fixture.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	persistQueueEvent(t, tx, event)
	if err := fixture.service.EnqueueTx(context.Background(), tx, event); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func configureQueue(t *testing.T, fixture *notifyFixture, endpoint string) Config {
	t.Helper()
	secret := "isolated-receiver-token"
	config, err := fixture.service.Put(context.Background(), fixture.admin, ConfigInput{Enabled: true, URL: endpoint, Secret: &secret})
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func TestOutboxTransactionDeduplicationAndExactRetryBytes(t *testing.T) {
	f := newNotifyFixture(t)
	var mu sync.Mutex
	var bodies [][]byte
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !bytes.Contains(body, []byte(`"exact_value":"18446744073709551616"`)) || !bytes.Contains(body, []byte(`"device_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`)) || bytes.Contains(body, []byte("must-not-leave-platform")) {
			t.Error("SMART exact/private projection changed")
		}
		if r.Header.Get("X-OpsCairn-Token") != "isolated-receiver-token" || r.Header.Get("X-OpsCairn-Event-ID") != "1001" {
			t.Error("notification identity header changed")
		}
		mu.Lock()
		bodies = append(bodies, body)
		attempt := len(bodies)
		mu.Unlock()
		if attempt < 3 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	}))
	defer receiver.Close()
	configureQueue(t, f, receiver.URL)
	event := queueEvent(1001, 2001, "firing")
	// The new SMART projection must obey the existing transactional retry
	// contract too, without converting exact counters through float64.
	event.Kind = monitoralerts.SmartMediaErrors
	event.DeviceID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	exact := "18446744073709551616"
	event.ExactValue = &exact
	event.Value = nil
	event.Threshold, event.RecoveryThreshold, event.HoldSeconds = 1, 0, 0

	tx, err := f.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	persistQueueEvent(t, tx, event)
	if err := f.service.EnqueueTx(context.Background(), tx, event); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM alert_webhook_deliveries").Scan(&count); err != nil || count != 0 {
		t.Fatal("notification escaped a rolled-back event", err)
	}
	commitQueueEvent(t, f, event)
	tx, err = f.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.EnqueueTx(context.Background(), tx, event); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRow("SELECT count(*) FROM alert_webhook_deliveries").Scan(&count); err != nil || count != 1 {
		t.Fatal("event replay duplicated the outbox", err)
	}
	for attempt := 1; attempt <= 3; attempt++ {
		started := time.Now()
		if worked, err := f.service.processOne(context.Background()); err != nil || !worked {
			t.Fatalf("attempt %d not processed: %v", attempt, err)
		}
		var status string
		var attempts int
		var next time.Time
		if err := f.db.QueryRow("SELECT status,attempts,next_attempt_at FROM alert_webhook_deliveries WHERE event_id=1001").Scan(&status, &attempts, &next); err != nil {
			t.Fatal(err)
		}
		if attempts != attempt {
			t.Fatalf("attempt count=%d want=%d", attempts, attempt)
		}
		if attempt < 3 {
			wantDelay := 5 * time.Second
			if attempt == 2 {
				wantDelay = 30 * time.Second
			}
			if status != "pending" || next.Sub(started) < wantDelay-time.Second || next.Sub(started) > wantDelay+time.Second {
				t.Fatalf("retry scheduling changed: %s %s", status, next.Sub(started))
			}
			if worked, err := f.service.processOne(context.Background()); err != nil || worked {
				t.Fatal("retry ran before its deadline", err)
			}
			if _, err := f.db.Exec("UPDATE alert_webhook_deliveries SET next_attempt_at=now() WHERE event_id=1001"); err != nil {
				t.Fatal(err)
			}
		} else if status != "delivered" {
			t.Fatalf("final delivery status=%s", status)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 3 || !bytes.Equal(bodies[0], bodies[1]) || !bytes.Equal(bodies[1], bodies[2]) {
		t.Fatal("retry changed serialized event bytes")
	}
	var stored []byte
	if err := f.db.QueryRow("SELECT payload FROM alert_webhook_deliveries WHERE event_id=1001").Scan(&stored); err != nil || !bytes.Equal(stored, bodies[0]) {
		t.Fatal("wire body differs from persisted bytes", err)
	}
}

func TestOutboxConfigChangesDisabledAndUnavailableVault(t *testing.T) {
	f := newNotifyFixture(t)
	var calls atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(204)
	}))
	defer receiver.Close()
	config := configureQueue(t, f, receiver.URL)
	commitQueueEvent(t, f, queueEvent(1001, 2001, "firing"))
	claimed, err := f.service.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rotated := "rotated-isolated-token"
	config, err = f.service.Put(context.Background(), f.admin, ConfigInput{Enabled: true, URL: receiver.URL + "/changed", Secret: &rotated, Version: config.Version})
	if err != nil {
		t.Fatal(err)
	}
	if result := f.service.sendJob(context.Background(), claimed); result.code != "config_changed" {
		t.Fatalf("claimed work survived a configuration change: %s", result.code)
	}
	if worked, err := f.service.processOne(context.Background()); err != nil || worked || calls.Load() != 0 {
		t.Fatal("old work was sent to an edited destination", err)
	}
	withoutVault := New(f.db, nil, f.service.audit, f.service.ids)
	tx, err := f.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	event := queueEvent(1002, 2002, "firing")
	persistQueueEvent(t, tx, event)
	if err := withoutVault.EnqueueTx(context.Background(), tx, event); err != nil {
		t.Fatal("missing Vault prevented persisting an alert", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if worked, err := withoutVault.processOne(context.Background()); err != nil || !worked || calls.Load() != 0 {
		t.Fatal("unavailable Vault attempted a network request", err)
	}
	config.Enabled = false
	if _, err := f.service.Put(context.Background(), f.admin, ConfigInput{Enabled: false, URL: config.URL, Version: config.Version}); err != nil {
		t.Fatal(err)
	}
	commitQueueEvent(t, f, queueEvent(1003, 2003, "firing"))
	commitQueueEvent(t, f, queueEvent(1004, 2004, "closed"))
	page, err := f.service.ListDeliveries(context.Background(), f.admin, 50, "")
	items := page.Items
	if err != nil || len(items) != 2 {
		t.Fatalf("disabled/closed event generated an outbox item: %d %v", len(items), err)
	}
	for _, item := range items {
		if item.EventID == 1001 && item.Status != "cancelled" {
			t.Fatal("old version was not cancelled")
		}
		if item.EventID == 1002 && (item.Status != "failed" || item.Code != "credential_unavailable") {
			t.Fatal("credential failure lacks a safe terminal state")
		}
	}
	encoded, _ := json.Marshal(items)
	if bytes.Contains(encoded, []byte(rotated)) || bytes.Contains(encoded, []byte(receiver.URL)) || bytes.Contains(encoded, []byte("payload")) {
		t.Fatal("delivery summaries exposed protected configuration")
	}
	if _, err := f.service.ListDeliveries(context.Background(), f.user, 50, ""); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("ordinary user inspected notification delivery", err)
	}
}

func TestOutboxIncidentOrderingAndExpiredClaimFencing(t *testing.T) {
	f := newNotifyFixture(t)
	var mu sync.Mutex
	var received []string
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-OpsCairn-Event-ID")
		mu.Lock()
		received = append(received, id)
		mu.Unlock()
		if id == "1001" {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	}))
	defer receiver.Close()
	configureQueue(t, f, receiver.URL)
	commitQueueEvent(t, f, queueEvent(1001, 2001, "firing"))
	commitQueueEvent(t, f, queueEvent(1002, 2001, "recovered"))
	for attempt := 0; attempt < 3; attempt++ {
		if worked, err := f.service.processOne(context.Background()); err != nil || !worked {
			t.Fatal("firing attempt failed", err)
		}
		if attempt < 2 {
			if worked, err := f.service.processOne(context.Background()); err != nil || worked {
				t.Fatal("recovery overtook an unfinished firing retry", err)
			}
			if _, err := f.db.Exec("UPDATE alert_webhook_deliveries SET next_attempt_at=now() WHERE event_id=1001"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if worked, err := f.service.processOne(context.Background()); err != nil || !worked {
		t.Fatal("terminal firing failure blocked recovery forever", err)
	}
	mu.Lock()
	if strings := received; len(strings) != 4 || strings[0] != "1001" || strings[1] != "1001" || strings[2] != "1001" || strings[3] != "1002" {
		t.Errorf("incident order changed: %v", strings)
	}
	mu.Unlock()
	commitQueueEvent(t, f, queueEvent(1003, 2003, "firing"))
	old, err := f.service.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE alert_webhook_deliveries SET lease_until=now()-interval '1 second' WHERE event_id=1003"); err != nil {
		t.Fatal(err)
	}
	var successful atomic.Int32
	var current deliveryJob
	var lock sync.Mutex
	var contenders sync.WaitGroup
	for range 8 {
		contenders.Go(func() {
			otherPanel := New(f.db, f.vault, f.service.audit, f.service.ids)
			job, err := otherPanel.claim(context.Background())
			if err == nil {
				successful.Add(1)
				lock.Lock()
				current = job
				lock.Unlock()
			} else if !errors.Is(err, sql.ErrNoRows) {
				t.Error(err)
			}
		})
	}
	contenders.Wait()
	if successful.Load() != 1 || current.attempts != 2 || current.leaseToken == old.leaseToken {
		t.Fatalf("expired claim was not exclusively recovered: %d", successful.Load())
	}
	if err := f.service.complete(context.Background(), old, deliveryResult{code: "delivered"}); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := f.db.QueryRow("SELECT status FROM alert_webhook_deliveries WHERE event_id=1003").Scan(&status); err != nil || status != "sending" {
		t.Fatal("stale claimant overwrote the new owner's result", err)
	}
	if _, err := f.db.Exec("UPDATE alert_webhook_deliveries SET attempts=3,lease_until=now()-interval '1 second' WHERE event_id=1003"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.claim(context.Background()); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("exhausted expired work was claimed again", err)
	}
	if err := f.db.QueryRow("SELECT status FROM alert_webhook_deliveries WHERE event_id=1003").Scan(&status); err != nil || status != "failed" {
		t.Fatal("last crashed attempt never reached a terminal state", err)
	}
}

func TestOutboxWorkerConcurrencyIsBounded(t *testing.T) {
	f := newNotifyFixture(t)
	var active atomic.Int32
	var peak atomic.Int32
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		current := active.Add(1)
		defer active.Add(-1)
		for previous := peak.Load(); current > previous && !peak.CompareAndSwap(previous, current); previous = peak.Load() {
		}
		started <- struct{}{}
		<-release
		w.WriteHeader(204)
	}))
	defer receiver.Close()
	configureQueue(t, f, receiver.URL)
	for id := idgen.ID(1001); id <= 1004; id++ {
		commitQueueEvent(t, f, queueEvent(id, id+1000, "firing"))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.service.Run(ctx)
	}()
	for range 2 {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatal("workers did not reach isolated receivers")
		}
	}
	select {
	case <-started:
		close(release)
		t.Fatal("more than two network attempts ran concurrently")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for {
		var count int
		if err := f.db.QueryRow("SELECT count(*) FROM alert_webhook_deliveries WHERE status='delivered'").Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker completion deadline exceeded: " + strconv.Itoa(count))
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("worker shutdown did not finish")
	}
	if peak.Load() != 2 {
		t.Fatalf("unexpected peak worker concurrency: %d", peak.Load())
	}
}

func TestWebhookConfigurationUpdateWaitsForBoundedInFlightSend(t *testing.T) {
	for _, mode := range []string{"delivery", "probe"} {
		t.Run(mode, func(t *testing.T) {
			f := newNotifyFixture(t)
			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			var calls atomic.Int32
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				entered <- struct{}{}
				<-release
				w.WriteHeader(204)
			}))
			defer receiver.Close()
			config := configureQueue(t, f, receiver.URL)
			commitQueueEvent(t, f, queueEvent(1001, 2001, "firing"))
			commitQueueEvent(t, f, queueEvent(1002, 2002, "firing"))
			stale, err := f.service.claim(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			attemptDone := make(chan error, 1)
			go func() {
				if mode == "probe" {
					_, err := f.service.Test(context.Background(), f.admin, config.Version)
					attemptDone <- err
					return
				}
				_, err := f.service.processOne(context.Background())
				attemptDone <- err
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				close(release)
				t.Fatal("isolated receiver did not observe the request")
			}
			updateDone := make(chan error, 1)
			go func() {
				_, err := f.service.Put(context.Background(), f.admin, ConfigInput{Enabled: false, URL: receiver.URL, Version: config.Version})
				updateDone <- err
			}()
			select {
			case err := <-updateDone:
				close(release)
				t.Fatalf("configuration committed while old request was in flight: %v", err)
			case <-time.After(50 * time.Millisecond):
			}
			close(release)
			for _, completed := range []chan error{attemptDone, updateDone} {
				select {
				case err := <-completed:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("bounded attempt/configuration update did not finish")
				}
			}
			if result := f.service.sendJob(context.Background(), stale); result.code != "config_changed" || calls.Load() != 1 {
				t.Fatalf("old claimed work started after disabling: %s/%d", result.code, calls.Load())
			}
		})
	}
}

func TestOutboxIdleWakeAndRetryDeadline(t *testing.T) {
	f := newNotifyFixture(t)
	ctx := t.Context()
	configureQueue(t, f, "http://127.0.0.1:8088/events")
	if delay := f.service.nextPoll(ctx, time.Minute); delay != time.Minute {
		t.Fatal("empty outbox should back off", delay)
	}
	for range 100 {
		f.service.Wake()
	}
	if len(f.service.wake) != deliveryWorkers {
		t.Fatal("wakeups should coalesce for the two workers")
	}
	tx, err := f.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	event := queueEvent(1100, 2200, "firing")
	persistQueueEvent(t, tx, event)
	if err := f.service.EnqueueTx(ctx, tx, event); err != nil {
		t.Fatal(err)
	}
	if worked, err := f.service.processOne(ctx); err != nil || worked {
		t.Fatal("worker saw uncommitted work", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Simulate process exit between commit and wake. A future scan must
	// recover the job, including the sending lease and retry deadline.
	if delay := f.service.nextPoll(ctx, time.Minute); delay != time.Second {
		t.Fatal("lost wake delayed ready work", delay)
	}
	job, err := f.service.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if delay := f.service.nextPoll(ctx, time.Minute); delay < 28*time.Second || delay > 30*time.Second {
		t.Fatal("lease not reflected in idle timer", delay)
	}
	if err := f.service.complete(ctx, job, deliveryResult{code: "http_5xx", retry: true}); err != nil {
		t.Fatal(err)
	}
	if delay := f.service.nextPoll(ctx, time.Minute); delay < 3*time.Second || delay > 6*time.Second {
		t.Fatal("retry not reflected in idle timer", delay)
	}
}
