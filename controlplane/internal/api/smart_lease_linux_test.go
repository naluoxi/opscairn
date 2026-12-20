package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/diskhealth"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

type smartLeaseReplayStream struct {
	grpc.ServerStream
	onReconnect bool
	previous    *atomic.Pointer[agentv1.ControlMessage]
	late        chan<- struct{}
	resume      *atomic.Bool
	first       *agentv1.ControlMessage
	heldAt      time.Time
	sent        bool
	replayDone  chan<- bool
	firstAck    atomic.Int64
	dropped     bool
	replayAck   atomic.Int64
	replayed    bool
	snapshots   int
	firstSample int64
}

func (s *smartLeaseReplayStream) RecvMsg(msg any) error {
	if err := s.ServerStream.RecvMsg(msg); err != nil {
		return err
	}
	m := msg.(*agentv1.AgentMessage)
	payload, ok := m.GetPayload().(*agentv1.AgentMessage_SmartSnapshotJson)
	if !ok || s.onReconnect || s.snapshots >= 3 {
		return nil
	}
	var snapshot diskhealth.Snapshot
	if err := json.Unmarshal(payload.SmartSnapshotJson, &snapshot); err != nil {
		return err
	}
	s.snapshots++
	if s.snapshots == 1 {
		s.firstAck.Store(m.GetSequence())
		// Leave room for an older positive sequence on this same stream.
		snapshot.CollectionSequence += 100
		s.firstSample = snapshot.CollectionSequence
		for i := range snapshot.Disks {
			snapshot.Disks[i].FullSequence = s.firstSample
			snapshot.Disks[i].TemperatureSequence = s.firstSample
		}
	} else {
		snapshot.CollectionSequence = s.firstSample - int64(s.snapshots-2)
		// A timestamp-based writer would accept this fabricated replay.
		snapshot.SampledAt = snapshot.SampledAt.Add(time.Hour)
		if s.snapshots == 3 {
			s.replayAck.Store(m.GetSequence())
		}
	}
	data, err := json.Marshal(snapshot)
	if err == nil {
		payload.SmartSnapshotJson = data
	}
	return err
}

func (s *smartLeaseReplayStream) SendMsg(msg any) error {
	m := msg.(*agentv1.ControlMessage)
	if ack := m.GetAck(); ack != nil && !s.replayed && ack.GetSequence() != 0 {
		if ack.GetSequence() == s.firstAck.Load() {
			// Simulate a lost commit receipt. The Agent must send the
			// cached observation again on its next poll.
			s.dropped = ack.GetAccepted() && ack.GetSmartStored()
			return nil
		}
		if ack.GetSequence() == s.replayAck.Load() {
			s.replayed = true
			s.replayDone <- s.dropped && ack.GetAccepted() && !ack.GetSmartStored()
		}
	}
	if !m.GetSmartLease().GetEnabled() {
		return s.ServerStream.SendMsg(msg)
	}
	if s.onReconnect {
		if s.first == nil {
			s.first, s.heldAt = m, time.Now()
			return s.ServerStream.SendMsg(s.previous.Load())
		}
		if !s.sent && time.Since(s.heldAt) >= diskhealth.LeaseDuration {
			if err := s.ServerStream.SendMsg(s.first); err != nil {
				return err
			}
			s.sent = true
			close(s.late)
		}
		if !s.resume.Load() {
			return nil
		}
		return s.ServerStream.SendMsg(msg)
	}
	if s.sent {
		return s.ServerStream.SendMsg(msg)
	}
	if s.first == nil {
		s.first = m
		return nil
	}
	s.sent = true
	s.previous.Store(m)
	// Make accepting the older reply visible as a revision mismatch in the API.
	s.first.GetSmartLease().Revision = m.GetSmartLease().GetRevision() + 1
	for _, reply := range []*agentv1.ControlMessage{m, s.first, m} {
		if err := s.ServerStream.SendMsg(reply); err != nil {
			return err
		}
	}
	return nil
}

func TestSmartLeaseRealAgentPersistence(t *testing.T) {
	binary := os.Getenv("OPSCAIRN_TEST_AGENT_BINARY")
	if binary == "" {
		t.Skip("requires the built Linux Agent and an isolated test database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
	defer cancel()
	f, _, _, api := newRDPFixture(t)
	ca, err := pki.LoadOrCreateCA(ctx, f.db)
	if err != nil {
		t.Fatal(err)
	}
	enroll := enrollment.NewService(f.db, time.Hour, ca, f.ids)
	host, token, _, err := enroll.AddHost(ctx, "Synthetic SMART lease")
	if err != nil {
		t.Fatal(err)
	}
	admin, password, err := f.auth.CreateUserWithRole(ctx, "smart-lease-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, admin.Username, password, 200)
	path := fmt.Sprintf("/api/hosts/%d", host.ID)
	smartPath := path + "/smart"
	f.request(t, "PUT", path, []byte(`{"name":"Synthetic SMART lease","smart_enabled":true}`), cookie, f.server.URL, 200)

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	cert, err := ca.IssueServerCert([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	var generations atomic.Int32
	var previous atomic.Pointer[agentv1.ControlMessage]
	late := make(chan struct{})
	replayDone := make(chan bool, 1)
	var resume atomic.Bool
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert},
		ClientCAs: ca.CertPool(), ClientAuth: tls.VerifyClientCertIfGiven,
	})), agentapi.StreamAuth(enroll), grpc.ChainStreamInterceptor(func(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if info.FullMethod == agentv1.AgentChannel_Connect_FullMethodName {
			stream = &smartLeaseReplayStream{
				ServerStream: stream, onReconnect: generations.Add(1) == 2,
				previous: &previous, late: late, resume: &resume, replayDone: replayDone,
			}
		}
		return handler(srv, stream)
	}))
	startFixtureMetrics(t, api.inventory)
	agentv1.RegisterAgentChannelServer(server, agentapi.NewServer(enroll, api.inventory, api.hub))
	go server.Serve(listener)
	defer server.Stop()

	dir := t.TempDir()
	const syntheticBackend = `#!/bin/sh
case "$1 $2" in
  "--version ") echo 'smartctl 7.5' ;;
  "--json=v --scan") echo '{"devices":[{"name":"/dev/opscairn-synthetic-smart","type":"sat","protocol":"ATA"}]}' ;;
  "--json=v -a") echo read >> "$SMART_LEASE_TEST_READS"
                echo '{"model_name":"Fixture ATA","serial_number":"synthetic-smart-lease","smart_status":{"passed":true},"temperature":{"current":42},"power_on_time":{"hours":123}}' ;;
  *) exit 1 ;;
esac
`
	files := map[string]string{"smartctl": syntheticBackend, "ca.pem": ca.CACertPEM()}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(ctx, binary, "-endpoint", listener.Addr().String(), "-token", token,
		"-ca", filepath.Join(dir, "ca.pem"), "-state", filepath.Join(dir, "agent.json"))
	reads := filepath.Join(dir, "reads")
	cmd.Env = append(os.Environ(), "PATH="+dir, "SMART_LEASE_TEST_READS="+reads)
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			t.Log(logs.String())
		}
	})

	readCurrent := func() inventory.SmartCurrent {
		t.Helper()
		_, raw := f.request(t, "GET", smartPath, nil, cookie, "", 200)
		var current inventory.SmartCurrent
		if err := json.Unmarshal(raw, &current); err != nil {
			t.Fatal(err)
		}
		return current
	}
	waitCurrent := func(check func(inventory.SmartCurrent) bool) inventory.SmartCurrent {
		t.Helper()
		for {
			current := readCurrent()
			if check(current) {
				return current
			}
			select {
			case <-ctx.Done():
				t.Fatalf("SMART did not advance to the expected state: %+v", current)
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	current := waitCurrent(func(c inventory.SmartCurrent) bool {
		return c.PolicyState == "collecting" && c.ReceivedAt != nil && len(c.Snapshot.Disks) == 1
	})
	disk := current.Snapshot.Disks[0]
	_, raw := f.request(t, "GET", smartPath+"/"+disk.ID+"/history?family=full", nil, cookie, "", 200)
	var history inventory.SmartHistoryPage
	if err := json.Unmarshal(raw, &history); err != nil || len(history.Items) != 1 ||
		disk.SampledAt == nil || history.Items[0].At.Sub(*disk.SampledAt).Abs() > time.Microsecond {
		t.Fatalf("current sample absent from full history: %s (%v)", raw, err)
	}
	select {
	case valid := <-replayDone:
		if !valid {
			t.Fatal("SMART receipt must distinguish the first commit from an ignored replay")
		}
	case <-ctx.Done():
		t.Fatal("did not deliver repeated and out-of-order SMART snapshots")
	}
	afterReplay := readCurrent()
	if !afterReplay.ReceivedAt.Equal(*current.ReceivedAt) || afterReplay.Snapshot.CollectionSequence != current.Snapshot.CollectionSequence {
		t.Fatal("a replay changed current SMART")
	}
	f.request(t, "PUT", path, []byte(`{"name":"Synthetic SMART lease","smart_enabled":false}`), cookie, f.server.URL, 200)
	stopped := waitCurrent(func(c inventory.SmartCurrent) bool { return c.PolicyState == "stopped" })
	if stopped.Enabled || len(stopped.Snapshot.Disks) != 1 || stopped.Snapshot.Disks[0].SampledAt == nil ||
		!stopped.Snapshot.Disks[0].SampledAt.Equal(*disk.SampledAt) {
		t.Fatal("disabled policy changed the last persisted sample")
	}

	before, err := os.ReadFile(reads)
	if err != nil {
		t.Fatal(err)
	}
	api.hub.DisconnectAgent(current.AgentID)
	f.request(t, "PUT", path, []byte(`{"name":"Synthetic SMART lease","smart_enabled":true}`), cookie, f.server.URL, 200)
	select {
	case <-late:
	case <-ctx.Done():
		t.Fatal("reconnect did not reach the delayed reply")
	}
	// Periodic collection runs every five seconds. Leave a full poll interval
	// after the expired reply to detect either replay reopening the collector.
	time.Sleep(5500 * time.Millisecond)
	after, err := os.ReadFile(reads)
	if err != nil || !bytes.Equal(before, after) || readCurrent().PolicyState != "pending" {
		t.Fatal("reconnect replay or delayed reply restarted SMART reads")
	}
	resume.Store(true)
	fresh := waitCurrent(func(c inventory.SmartCurrent) bool {
		return c.PolicyState == "collecting" && c.Snapshot.PolicyRevision > current.Snapshot.PolicyRevision &&
			c.ReceivedAt != nil && c.ReceivedAt.After(*current.ReceivedAt) &&
			len(c.Snapshot.Disks) == 1 && c.Snapshot.Disks[0].SampledAt != nil &&
			c.Snapshot.CollectionSequence < current.Snapshot.CollectionSequence
	})
	_, raw = f.request(t, "GET", smartPath+"/"+disk.ID+"/history?family=full", nil, cookie, "", 200)
	if err := json.Unmarshal(raw, &history); err != nil || len(history.Items) != 2 ||
		history.Items[0].At.Sub(*fresh.Snapshot.Disks[0].SampledAt).Abs() > time.Microsecond {
		t.Fatalf("sample from the renewed connection absent from full history: %s (%v)", raw, err)
	}
}
