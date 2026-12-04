package alertnotify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
)

func TestMaintenanceWaitsForInFlightSendAndSuppressesClaimedWork(t *testing.T) {
	f := newNotifyFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-time.After(5 * time.Second):
			}
		}
		w.WriteHeader(204)
	}))
	defer receiver.Close()
	configureQueue(t, f, receiver.URL)
	commitQueueEvent(t, f, queueEvent(9101, 9201, "firing"))
	second := queueEvent(9102, 9202, "firing")
	second.HostID, second.Kind = 19201, monitoralerts.Memory
	commitQueueEvent(t, f, second)
	// Both jobs belong to the same host; a claimed but not dispatched job must
	// recheck the maintenance committed by a different service instance.
	workerDone := make(chan error, 1)
	go func() { _, err := f.service.processOne(ctx); workerDone <- err }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("receiver not entered")
	}
	job, err := f.service.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	auditor := f.service.audit.(*auth.Service)
	manager := authz.NewService(f.db, auditor, f.service.ids)
	monitor := monitoralerts.NewService(f.db, f.service.ids, manager, auditor, f.service)
	maintenanceDone := make(chan error, 1)
	go func() {
		_, err := monitor.SetMaintenance(ctx, f.admin, 19201, monitoralerts.MaintenanceInput{EndsAt: time.Now().Add(time.Hour)}, false)
		maintenanceDone <- err
	}()
	select {
	case err := <-maintenanceDone:
		t.Fatal("maintenance crossed in-flight send", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-workerDone; err != nil {
		t.Fatal(err)
	}
	if err := <-maintenanceDone; err != nil {
		t.Fatal(err)
	}
	result := f.service.sendJob(ctx, job)
	if result.code != "maintenance" {
		t.Fatal("preclaimed work was not suppressed", result)
	}
	if err := f.service.complete(ctx, job, result); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("new send started after maintenance", calls.Load())
	}
	var delivered, cancelled int
	if err := f.db.QueryRow(`SELECT count(*) FILTER(WHERE status='delivered'),count(*) FILTER(WHERE status='cancelled') FROM alert_webhook_deliveries`).Scan(&delivered, &cancelled); err != nil || delivered != 1 || cancelled != 1 {
		t.Fatal(delivered, cancelled, err)
	}
	third := queueEvent(9103, 9203, "firing")
	third.HostID, third.Kind = 19201, monitoralerts.RootDisk
	commitQueueEvent(t, f, third)
	var count int
	if err := f.db.QueryRow(`SELECT count(*) FROM alert_webhook_deliveries WHERE event_id=9103`).Scan(&count); err != nil || count != 0 {
		t.Fatal("muted event queued", count, err)
	}
}
