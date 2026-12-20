package api

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/proto/diskhealth"
)

func TestSmartSequenceCurrentHistoryAndTemperature(t *testing.T) {
	f, _, host, api := newRDPFixture(t)
	ctx := t.Context()
	admin, password, err := f.auth.CreateUserWithRole(ctx, "smart-sequence-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, admin.Username, password, 200)
	const agent = "smart-sequence-agent"
	if _, err := f.db.Exec(`UPDATE hosts SET smart_enabled=true WHERE id=$1`, host); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO agents(id,host_id,credential_hash) VALUES ($1,$2,'fixture')`, agent, host); err != nil {
		t.Fatal(err)
	}
	otherPanel := inventory.NewStore(f.db, f.ids)
	generation, err := api.inventory.BeginSmartStream(ctx, agent)
	if err != nil {
		t.Fatal(err)
	}
	device := strings.Repeat("d", 64)
	base := fmt.Sprintf("/api/hosts/%d/smart", host)
	at1010 := time.Now().UTC().Truncate(24 * time.Hour).Add(10*time.Hour + 10*time.Minute)
	at1012 := at1010.Add(2 * time.Minute)
	var envelope atomic.Int64
	upload := func(store *inventory.Store, generation, sequence, observedSequence int64, receipt, observed time.Time, temp string) error {
		expires := observed.Add(3 * time.Minute)
		metrics := map[string]diskhealth.Value{"temperature": {Value: &temp, Status: "ok"}}
		disk := diskhealth.Disk{
			ID: device, IdentityQuality: "serial", Protocol: "ATA", Status: "ok", Health: "healthy",
			SampledAt: &observed, TemperatureAt: &observed, ExpiresAt: &expires, TemperatureExpiresAt: &expires,
			FullMetrics: metrics, Metrics: metrics, TemperatureStatus: "ok",
			FullSequence: observedSequence, TemperatureSequence: observedSequence,
		}
		raw, err := json.Marshal(diskhealth.Snapshot{
			Status: "ok", PolicyRevision: 1, CollectionSequence: sequence, SampledAt: observed, Disks: []diskhealth.Disk{disk},
		})
		if err != nil {
			return err
		}
		_, err = store.SaveSmartUpload(ctx, agent, raw, inventory.SmartUpload{
			Generation: generation, Sequence: envelope.Add(1), Sequenced: true, ReceivedAt: receipt,
		})
		return err
	}
	save := func(generation, sequence, observedSequence int64, receipt, observed time.Time, temp string) {
		t.Helper()
		if err := upload(api.inventory, generation, sequence, observedSequence, receipt, observed, temp); err != nil {
			t.Fatal(err)
		}
	}
	readCurrent := func() inventory.SmartCurrent {
		t.Helper()
		_, body := f.request(t, "GET", base, nil, cookie, "", 200)
		var current inventory.SmartCurrent
		if err := json.Unmarshal(body, &current); err != nil {
			t.Fatal(err)
		}
		return current
	}
	window := "start=" + url.QueryEscape(at1010.Format(time.RFC3339)) + "&end=" + url.QueryEscape(at1012.Format(time.RFC3339))
	readHistory := func(cursor string) inventory.SmartHistoryPage {
		t.Helper()
		_, body := f.request(t, "GET", base+"/"+device+"/history?family=full&limit=1&"+window+"&cursor="+url.QueryEscape(cursor), nil, cookie, "", 200)
		var history inventory.SmartHistoryPage
		if err := json.Unmarshal(body, &history); err != nil || len(history.Items) != 1 {
			t.Fatalf("history page: %s (%v)", body, err)
		}
		return history
	}
	readChart := func() []inventory.SmartTemperaturePoint {
		t.Helper()
		_, body := f.request(t, "GET", base+"/"+device+"/temperature?"+window, nil, cookie, "", 200)
		var chart struct {
			Points []inventory.SmartTemperaturePoint
		}
		if err := json.Unmarshal(body, &chart); err != nil {
			t.Fatal(err)
		}
		return chart.Points
	}

	save(generation, 1000, 1000, at1010, at1010.Add(5*time.Minute), "41")
	save(generation, 10001, 10001, at1012, at1012, "42")
	save(generation, 1000, 1000, at1012, at1012.Add(time.Hour), "90")
	save(generation, 10001, 10001, at1012, at1012.Add(time.Hour), "90")
	current := readCurrent()
	if current.Snapshot.CollectionSequence != 10001 || !current.Snapshot.SampledAt.Equal(at1012) ||
		current.ReceivedAt == nil || !current.ReceivedAt.Equal(at1012) {
		t.Fatalf("lower or repeated sequence changed the current sample: %+v", current)
	}
	page := readHistory("")
	early := readHistory(page.Next)
	if page.Next == "" || !page.Items[0].ReceivedAt.Equal(at1012) || !early.Items[0].ReceivedAt.Equal(at1010) ||
		!early.Items[0].At.Equal(at1010.Add(5*time.Minute)) || early.Next != "" {
		t.Fatalf("unexpected history pages: %+v %+v", page, early)
	}
	chart := readChart()
	if len(chart) != 2 || !chart[0].At.Equal(at1010) || !chart[1].At.Equal(at1012) ||
		chart[0].Value != 41 || chart[1].Value != 42 || chart[1].BreakBefore {
		t.Fatalf("chart did not follow the receipt clock: %+v", chart)
	}

	save(generation, 10002, 10002, at1012, at1012.Add(90*time.Second), "43")
	save(generation, 10003, 10003, at1012.Add(-30*time.Second), at1012, "44")
	save(generation, 10004, 10003, at1012.Add(10*time.Second), at1012, "44")
	current = readCurrent()
	if current.Snapshot.CollectionSequence != 10004 || len(current.Snapshot.Disks) != 1 ||
		current.Snapshot.Disks[0].FullReceivedAt == nil ||
		!current.Snapshot.Disks[0].FullReceivedAt.Equal(at1012.Add(-30*time.Second)) {
		t.Fatalf("cached read changed observation freshness: %+v", current)
	}
	cursor := ""
	for _, want := range []int64{10002, 10001, 10003, 1000} {
		page = readHistory(cursor)
		if int64(page.Items[0].SampleSequence) != want {
			t.Fatalf("pagination lost a receipt tie or reused Agent time: wanted %d, got %+v", want, page)
		}
		cursor = page.Next
	}
	if page.Next != "" {
		t.Fatal("cached or replayed sample created another history row")
	}
	chart = readChart()
	if len(chart) != 4 || chart[1].Value != 44 || !chart[2].BreakBefore || !chart[2].At.Equal(chart[3].At) {
		t.Fatalf("chart lost equal-time points or bridged the Panel clock rollback: %+v", chart)
	}

	nextGeneration, err := otherPanel.BeginSmartStream(ctx, agent)
	if err != nil || nextGeneration <= generation {
		t.Fatalf("open new Panel stream: generation=%d err=%v", nextGeneration, err)
	}
	var writes sync.WaitGroup
	for i := int64(1); i <= 3; i++ {
		writes.Go(func() {
			if err := upload(otherPanel, nextGeneration, i, i, at1012, at1012, "45"); err != nil {
				t.Error(err)
			}
		})
	}
	writes.Go(func() {
		if err := upload(api.inventory, generation, 100000, 100000, at1012, at1012, "99"); err != nil {
			t.Error(err)
		}
	})
	writes.Wait()
	current = readCurrent()
	if current.Snapshot.CollectionSequence != 3 || *current.Snapshot.Disks[0].Metrics["temperature"].Value != "45" {
		t.Fatalf("concurrent stale writer changed latest: %+v", current)
	}
	var latestSequence, rejected int64
	if err := f.db.QueryRow(`SELECT max(sample_sequence), count(*) FILTER (WHERE stream_generation=$2 AND sample_sequence=100000)
FROM disk_health_samples WHERE agent_id=$1 AND (stream_generation=$3 OR sample_sequence=100000)`, agent, generation, nextGeneration).Scan(&latestSequence, &rejected); err != nil || latestSequence != 3 || rejected != 0 {
		t.Fatalf("history fence failed: sequence=%d rejected=%d err=%v", latestSequence, rejected, err)
	}

	// A cached observation first seen after its initial transport was dropped
	// gets one receipt and one row per family.
	save(nextGeneration, 7, 6, at1012.Add(time.Second), at1012, "46")
	save(nextGeneration, 8, 6, at1012.Add(2*time.Second), at1012, "46")
	var count int
	if err := f.db.QueryRow(`SELECT count(*) FROM disk_health_samples
WHERE agent_id=$1 AND stream_generation=$2 AND sample_sequence=6 AND received_at=$3`,
		agent, nextGeneration, at1012.Add(time.Second)).Scan(&count); err != nil || count != 2 {
		t.Fatalf("first receipt of a cached observation was not recorded once per family: %d (%v)", count, err)
	}

	// Discovery can temporarily lose the device without invalidating the
	// Agent's cached full reading or temperature.
	missing, err := json.Marshal(diskhealth.Snapshot{
		Status: "unavailable", PolicyRevision: 1, CollectionSequence: 9, SampledAt: at1012.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := api.inventory.SaveSmartUpload(ctx, agent, missing, inventory.SmartUpload{
		Generation: nextGeneration, Sequence: envelope.Add(1), Sequenced: true, ReceivedAt: at1012.Add(time.Minute),
	})
	if err != nil || !stored {
		t.Fatalf("record discovery failure: stored=%t err=%v", stored, err)
	}
	save(nextGeneration, 10, 6, at1012.Add(2*time.Minute), at1012, "46")
	recovered := readCurrent().Snapshot.Disks[0]
	if recovered.FullReceivedAt == nil || !recovered.FullReceivedAt.Equal(at1012.Add(time.Second)) ||
		recovered.TemperatureReceivedAt == nil || !recovered.TemperatureReceivedAt.Equal(at1012.Add(time.Second)) {
		t.Fatalf("discovery recovery refreshed a cached reading: %+v", recovered)
	}
	// No matching history for this old sequence. A fast Agent clock must
	// not make an unverified reading look fresh.
	save(nextGeneration, 11, 5, at1012.Add(3*time.Minute), time.Now().Add(time.Hour), "44")
	unknown := readCurrent().Snapshot.Disks[0]
	if !unknown.Stale || unknown.ExpiresAt != nil || unknown.TemperatureExpiresAt != nil ||
		unknown.FullReceivedAt != nil || unknown.TemperatureReceivedAt != nil {
		t.Fatalf("recovered a receipt for an unknown sample: %+v", unknown)
	}
}
