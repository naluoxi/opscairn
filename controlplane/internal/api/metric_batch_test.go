package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/diskhealth"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"
)

func monitoringClient(t *testing.T, f retirementFixture) agentv1.AgentChannelClient {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(agentapi.StreamAuth(f.service))
	agentv1.RegisterAgentChannelServer(server, agentapi.NewServer(f.service, f.metrics, agentapi.NewHub()))
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return agentv1.NewAgentChannelClient(conn)
}

func monitoringStream(t *testing.T, ctx context.Context, client agentv1.AgentChannelClient, f retirementFixture, capabilities ...string) (agentv1.AgentChannel_ConnectClient, []string) {
	t.Helper()
	stream, err := client.Connect(metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+f.identity.Credential))
	if err != nil {
		t.Fatal(err)
	}
	hello := &agentv1.AgentHello{AgentId: f.identity.Agent.ID, Capabilities: capabilities}
	if err = stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Hello{Hello: hello}}); err != nil {
		t.Fatal(err)
	}
	welcome, err := stream.Recv()
	if err != nil || welcome.GetServerHello() == nil {
		t.Fatalf("missing ServerHello: %v", err)
	}
	return stream, welcome.GetServerHello().AllowedCapabilities
}

func monitoringAck(t *testing.T, stream agentv1.AgentChannel_ConnectClient, msg *agentv1.AgentMessage) *agentv1.Ack {
	t.Helper()
	if err := stream.Send(msg); err != nil {
		t.Fatal(err)
	}
	reply, err := stream.Recv()
	if err != nil || reply.GetAck() == nil || reply.GetSequence() != msg.Sequence || reply.GetAck().Sequence != msg.Sequence {
		t.Fatalf("missing ACK for %d: %v", msg.Sequence, err)
	}
	return reply.GetAck()
}

func TestAgentMetricAckBeforeCommit(t *testing.T) {
	f := newRetirementFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stream, _ := monitoringStream(t, ctx, monitoringClient(t, f), f)
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "LOCK TABLE agent_metric_samples IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	for _, frame := range []struct {
		seq    int64
		cpu    float64
		accept bool
	}{{2, 23, true}, {3, 101, false}, {4, 42, true}, {4, 92, false}, {2, 75, false}} {
		seq, cpu := frame.seq, frame.cpu
		payload := &agentv1.AgentMessage_Metrics{Metrics: &agentv1.HostMetrics{CpuUsage: cpu}}
		ack := monitoringAck(t, stream, &agentv1.AgentMessage{Sequence: seq, Payload: payload})
		if ack.Accepted != frame.accept {
			t.Fatalf("metric ACK: %v", ack)
		}
	}
	var n int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM agent_metric_samples").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	hosts, err := f.metrics.ListHosts(ctx, 30*time.Second)
	if err != nil || len(hosts) != 1 || !hosts[0].Online || hosts[0].LatestMetric == nil || hosts[0].LatestMetric.CPUUsage != 42 {
		t.Fatalf("unpublished ACK: %v %v", hosts, err)
	}
	if err = f.metrics.DrainMetrics(ctx); err != nil {
		t.Fatal(err)
	}
	if err = f.db.QueryRow("SELECT count(*) FROM agent_metric_samples").Scan(&n); err != nil || n != 2 {
		t.Fatalf("shutdown persisted %d points: %v", n, err)
	}
	if err = f.metrics.AcceptMetric(f.identity.Agent.ID, f.host.ID, inventory.Metric{}, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatal("admitted after shutdown", err)
	}
}

func TestAgentMetricSystemInfoReferences(t *testing.T) {
	f := newRetirementFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client := monitoringClient(t, f)
	stream, allowed := monitoringStream(t, ctx, client, f)
	if slices.Contains(allowed, agentv1.SystemInfoCapability) {
		t.Fatal("implicitly enabled references for a legacy Agent")
	}
	send := func(seq, ref int64, info *agentv1.SystemInfo, cpu float64, accepted, need bool) {
		t.Helper()
		m := &agentv1.HostMetrics{CpuUsage: cpu, SystemInfoRef: ref, Details: &agentv1.HostDetails{System: info}}
		ack := monitoringAck(t, stream, &agentv1.AgentMessage{Sequence: seq, Payload: &agentv1.AgentMessage_Metrics{Metrics: m}})
		if ack.Accepted != accepted || ack.NeedSystemInfo != need {
			t.Fatalf("sequence %d: unexpected ACK %v", seq, ack)
		}
	}
	current := func(cpu float64, os string, missing bool) {
		t.Helper()
		hosts, err := f.metrics.ListHosts(ctx, 30*time.Second)
		if err != nil || len(hosts) != 1 || hosts[0].LatestMetric == nil {
			t.Fatalf("latest sample missing: %v", err)
		}
		latest := hosts[0].LatestMetric
		var d agentv1.HostDetails
		if err = protojson.Unmarshal(latest.Details, &d); err != nil || latest.CPUUsage != cpu ||
			d.GetSystem().GetOs() != os || slices.Contains(d.Unavailable, "system") != missing {
			t.Fatalf("unexpected latest sample: %+v %v", latest, err)
		}
	}
	info := &agentv1.SystemInfo{Os: "windows"}
	send(2, 0, info, 1, true, false)
	send(3, 2, nil, 2, false, false)
	stream, allowed = monitoringStream(t, ctx, client, f, agentv1.SystemInfoCapability)
	if !slices.Contains(allowed, agentv1.SystemInfoCapability) {
		t.Fatal("missing system reference capability")
	}
	send(3, 2, nil, 3, true, true)
	current(3, "", true)
	send(4, 0, info, 4, true, false)
	send(5, 0, &agentv1.SystemInfo{Os: "linux"}, 101, false, false)
	send(6, 4, nil, 6, true, false)
	current(6, "windows", false)
	send(7, 4, info, 7, false, false)
	send(8, 0, nil, 8, true, false)
	current(8, "", false)
	send(9, 0, info, 9, true, false)
	stream, _ = monitoringStream(t, ctx, client, f, agentv1.SystemInfoCapability)
	send(10, 9, nil, 10, true, true)
	current(10, "", true)
	send(11, 0, &agentv1.SystemInfo{Os: "linux"}, 11, true, false)
	send(12, 11, nil, 12, true, false)
	current(12, "linux", false)
	send(13, 0, &agentv1.SystemInfo{Os: "linux", Hostname: strings.Repeat("x", 16<<10)}, 13, true, true)
	current(13, "linux", false)
	send(14, 11, nil, 14, true, true)
	current(14, "", true)
	send(15, 0, info, 15, true, false)
	send(16, 15, nil, 16, true, false)
	if err := f.metrics.DrainMetrics(ctx); err != nil {
		t.Fatal(err)
	}
	current(16, "windows", false)
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM agent_metric_samples").Scan(&count); err != nil || count != 13 {
		t.Fatalf("stored %d dynamic samples: %v", count, err)
	}
}

func TestSmartAckRequiresCommit(t *testing.T) {
	f := newRetirementFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := monitoringClient(t, f)
	var revision int64
	if err := f.db.QueryRow("UPDATE hosts SET smart_enabled=true WHERE id=$1 RETURNING smart_revision", f.host.ID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	caps := []string{diskhealth.Capability, diskhealth.LeaseCapability, diskhealth.ObservationSequenceCapability}
	stream, allowed := monitoringStream(t, ctx, client, f, caps...)
	if slices.Contains(allowed, diskhealth.SnapshotSyncCapability) {
		t.Fatal("legacy Agent received snapshot negotiation")
	}
	var envelope int64
	upload := func(sequence, policy int64, accepted, stored bool) {
		t.Helper()
		data, err := json.Marshal(diskhealth.Snapshot{
			CollectionSequence: sequence, PolicyRevision: policy, Status: "ok", SampledAt: time.Now().UTC(),
		})
		if err != nil {
			t.Fatal(err)
		}
		envelope++
		ack := monitoringAck(t, stream, &agentv1.AgentMessage{Sequence: envelope, Payload: &agentv1.AgentMessage_SmartSnapshotJson{SmartSnapshotJson: data}})
		if ack.Accepted != accepted || ack.SmartStored != stored {
			t.Fatalf("upload %d: unexpected ACK %v", envelope, ack)
		}
	}
	upload(1, revision, true, false)
	stream, allowed = monitoringStream(t, ctx, client, f, append(caps, diskhealth.SnapshotSyncCapability)...)
	if !slices.Contains(allowed, diskhealth.SnapshotSyncCapability) {
		t.Fatal("missing snapshot capability")
	}
	upload(1, revision, true, true)
	upload(1, revision, true, false)
	upload(2, revision+1, true, false)
	if _, err := f.db.Exec("ALTER TABLE agent_disk_health_latest ADD CONSTRAINT reject_test CHECK (snapshot->>'collection_sequence' <> '2')"); err != nil {
		t.Fatal(err)
	}
	upload(2, revision, false, false)
	if _, err := f.db.Exec("ALTER TABLE agent_disk_health_latest DROP CONSTRAINT reject_test"); err != nil {
		t.Fatal(err)
	}
	upload(2, revision, true, true)
}

func TestMetricMinuteRollbackRebindAndHeartbeat(t *testing.T) {
	f := newRetirementFixture(t)
	ctx := t.Context()
	store := f.metrics
	f.service.WithMonitorObserver(store)
	agent, host := f.identity.Agent.ID, f.host.ID
	if err := store.PrepareMetrics(ctx, agent, host); err != nil {
		t.Fatal(err)
	}
	edge := time.Now().UTC().Truncate(time.Minute)
	before := edge.Add(-time.Microsecond)
	if err := store.AcceptMetric(agent, host, inventory.Metric{CPUUsage: 42}, before); err != nil {
		t.Fatal(err)
	}
	store.ReleaseMetrics(agent)
	if err := store.PrepareMetrics(ctx, agent, host); err != nil {
		t.Fatal(err)
	}
	if err := store.AcceptHeartbeat(ctx, agent, host, edge); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("ALTER TABLE agent_metric_samples ADD CONSTRAINT reject_point CHECK (cpu_usage<40)"); err != nil {
		t.Fatal(err)
	}
	if err := store.FlushMetrics(ctx, edge); err == nil {
		t.Fatal("accepted invalid transaction")
	}
	var n int
	if err := f.db.QueryRow("SELECT count(*) FROM agent_metric_latest").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	rows := store.PendingSamples(nil, before, edge)
	if len(rows) != 1 || rows[0].CPU != 42 {
		t.Fatal("lost failed minute", rows)
	}
	if _, err := f.db.Exec("ALTER TABLE agent_metric_samples DROP CONSTRAINT reject_point"); err != nil {
		t.Fatal(err)
	}
	if err := store.FlushMetrics(ctx, edge); err != nil {
		t.Fatal(err)
	}
	if err := store.FlushMetrics(ctx, edge.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	var seen, at time.Time
	if err := f.db.QueryRow(`SELECT last_seen_at,sampled_at FROM agents JOIN agent_metric_samples ON agent_id=agents.id WHERE agent_metric_samples.id=$1`, rows[0].ID).Scan(&seen, &at); err != nil || seen.Before(edge) || !at.Equal(before) {
		t.Fatal(seen, at, err)
	}
	if err := f.db.QueryRow("SELECT count(*) FROM agent_metric_samples").Scan(&n); err != nil || n != 1 {
		t.Fatal("heartbeat became a sample", n, err)
	}
	store.ReleaseMetrics(agent)
	if err := store.PrepareMetrics(ctx, agent, host); err != nil {
		t.Fatal(err)
	}
	if err := store.AcceptMetric(agent, host, inventory.Metric{CPUUsage: 99}, edge.Add(59*time.Second)); err == nil {
		t.Fatal("reconnect reopened a sealed minute after clock rollback")
	}
	if err := store.AcceptMetric(agent, host, inventory.Metric{CPUUsage: 99}, edge.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.RetireAgent(ctx, f.admin, host, agent); err != nil {
		t.Fatal(err)
	}
	if pending := store.PendingSamples(nil, time.Time{}, edge.Add(2*time.Minute)); len(pending) > 0 {
		t.Fatal("retired samples remained live")
	}
	if err := store.FlushMetrics(ctx, edge.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRow("SELECT count(*) FROM agent_metric_samples").Scan(&n); err != nil || n != 1 {
		t.Fatal("retired point was committed", n, err)
	}
}

func TestSlowMetricInsertDoesNotBlockAgentAdmission(t *testing.T) {
	f := newRetirementFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	agent := f.identity.Agent.ID
	if err := f.metrics.PrepareMetrics(ctx, agent, f.host.ID); err != nil {
		t.Fatal(err)
	}
	defer f.metrics.ReleaseMetrics(agent)
	now := time.Now()
	if err := f.metrics.AcceptMetric(agent, f.host.ID, inventory.Metric{CPUUsage: 18}, now); err != nil {
		t.Fatal(err)
	}
	blocker, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err = blocker.ExecContext(ctx, "LOCK TABLE agent_metric_samples IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- f.metrics.FlushMetrics(ctx, now.Add(time.Minute)) }()
	for {
		var waiting bool
		if err = blocker.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_locks
            WHERE relation='agent_metric_samples'::regclass AND mode='RowExclusiveLock' AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("flush exited before insert: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	admit, cancelAdmission := context.WithTimeout(ctx, time.Second)
	defer cancelAdmission()
	if err = f.service.WithActiveAgent(admit, agent, func() error { return nil }); err != nil {
		t.Fatal("metric writer blocked admission", err)
	}
	// Clearing while the flush owns the latest snapshot must wait for the
	// writer before locking the Agent, otherwise both transactions can deadlock.
	cleared := make(chan error, 1)
	go func() {
		_, err := f.service.RetireAndClearMonitoring(ctx, f.admin, f.host.ID, agent)
		cleared <- err
	}()
	for {
		var waiting bool
		if err := blocker.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks w JOIN pg_locks h
			ON h.classid=w.classid AND h.objid=w.objid AND h.database=w.database
			WHERE w.locktype='advisory' AND NOT w.granted AND h.granted AND h.pid IN
			(SELECT pid FROM pg_locks WHERE relation='agent_metric_samples'::regclass AND NOT granted))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-cleared:
			t.Fatalf("cleanup did not wait for the writer: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err = blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if err = <-cleared; err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.db.QueryRow("SELECT count(*) FROM agent_metric_samples WHERE agent_id=$1", agent).Scan(&n); err != nil || n != 0 {
		t.Fatal("concurrent flush left history", n, err)
	}
}

func TestMetricRecoveryDoesNotReplayPastANewerPanel(t *testing.T) {
	f := newRetirementFixture(t)
	ctx := t.Context()
	agent, host := f.identity.Agent.ID, f.host.ID
	first, lose := context.WithCancel(ctx)
	defer lose()
	session := first
	f.metrics.WithPanelSession(func() context.Context { return session })
	if err := f.metrics.PrepareMetrics(ctx, agent, host); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	m := func(seconds int64, counter uint64) inventory.Metric {
		return inventory.Metric{CPUUsage: 12, UptimeSecs: seconds, ReportUnix: now.Unix() - 180 + seconds, Details: uplinkDetails(true, uplink("wan", counter, counter))}
	}
	if err := f.metrics.AcceptMetric(agent, host, m(177, 100), now.Add(-3*time.Second)); err != nil {
		t.Fatal(err)
	}
	lose()
	f.metrics.ReleaseMetrics(agent)
	// A replacement served the same identity before the old process regained
	// ownership. Its durable checkpoint must win over the disconnected queue.
	if err := f.metrics.SaveMetrics(ctx, agent, m(180, 150)); err != nil {
		t.Fatal(err)
	}
	session = ctx
	if err := f.metrics.PrepareMetrics(ctx, agent, host); err != nil {
		t.Fatal(err)
	}
	defer f.metrics.ReleaseMetrics(agent)
	if err := f.metrics.AcceptMetric(agent, host, m(183, 158), now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := f.metrics.FlushMetrics(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	var rows, sent int
	if err := f.db.QueryRow("SELECT count(*),sum(net_sent_bytes)::int FROM agent_metric_samples").Scan(&rows, &sent); err != nil || rows != 2 || sent != 8 {
		t.Fatal(rows, sent, err)
	}
}

func TestPublicReloadDoesNotBlockMinuteDrain(t *testing.T) {
	db, inv := pendingHistoryFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	blocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err = blocker.ExecContext(ctx, "LOCK public_monitor_settings IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	go func() {
		inv.MonitorInventoryChanged()
		close(ready)
	}()
	for {
		var waiting bool
		err = blocker.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_locks
			WHERE relation='public_monitor_settings'::regclass AND NOT granted)`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	done := make(chan error, 1)
	go func() {
		now := time.Now()
		if err := inv.AcceptMetric("agent-private", 1, inventory.Metric{CPUUsage: 77}, now); err != nil {
			done <- err
			return
		}
		if err := inv.AcceptHeartbeat(ctx, "agent-private", 1, now.Add(time.Second)); err != nil {
			done <- err
			return
		}
		done <- inv.DrainMetrics(ctx)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending public reload blocked intake or drain")
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	<-ready
	for {
		if data, ok := inv.PublicMonitorJSON("fixture-public"); ok && strings.Contains(string(data), `"cpu":77`) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("sample disappeared from the public snapshot after commit")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestPublicSnapshotRequiresCurrentPanelSession(t *testing.T) {
	db, inv, _ := publishedFixture(t)
	session, lose := context.WithCancel(t.Context())
	defer lose()
	inv.WithPanelSession(func() context.Context { return session })
	if err := inv.StartPublicMonitor(t.Context(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok := inv.PublicMonitorJSON("fixture-public"); !ok {
		t.Fatal("missing initial publication")
	}
	lose()
	if _, ok := inv.PublicMonitorJSON(""); ok {
		t.Fatal("lost session still serves overview")
	}
	if _, err := db.Exec("UPDATE public_monitor_nodes SET public_key='replacement'"); err != nil {
		t.Fatal(err)
	}
	session = t.Context()
	if _, ok := inv.PublicMonitorJSON("fixture-public"); ok {
		t.Fatal("stale key served before recovery")
	}
	if err := inv.StartPublicMonitor(t.Context(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok := inv.PublicMonitorJSON("fixture-public"); ok {
		t.Fatal("stale key served after recovery")
	}
	if _, ok := inv.PublicMonitorJSON("replacement"); !ok {
		t.Fatal("replacement key unavailable")
	}
}
