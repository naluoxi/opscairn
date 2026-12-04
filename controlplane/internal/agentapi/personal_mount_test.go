package agentapi

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/personalspace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testMountID = "0123456789abcdef0123456789abcdef"

func personalTestMount(t *testing.T, h *Hub, access PersonalMountAccess) (*agentConn, *agentv1.PersonalMountCommand) {
	t.Helper()
	a := &agentConn{agentID: "one", personalMountCapable: true, outCh: make(chan *agentv1.ControlMessage, 8), stop: make(chan struct{})}
	h.RegisterConn(a)
	if access.Context == nil {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		access.Context = ctx
	}
	if access.Authorize == nil {
		access.Authorize = func(context.Context) error { return nil }
	}
	if access.Dial == nil {
		access.Dial = func(context.Context) (net.Conn, error) { return nil, errors.New("no destination") }
	}
	result := make(chan error, 1)
	expires := time.Now().Add(time.Minute).Unix()
	go func() {
		st, err := h.StartPersonalMount(context.Background(), "one", personalspace.Mount{ID: testMountID, Share: "personal", Username: "user", Password: "secret", ExpiresAtUnix: expires}, access)
		if err == nil && (st.State != "mounted" || st.ExpiresAtUnix != expires) {
			err = errors.New("incorrect status")
		}
		result <- err
	}()
	var cmd *agentv1.PersonalMountCommand
	select {
	case m := <-a.outCh:
		cmd = m.GetPersonalMount()
	case <-time.After(time.Second):
		t.Fatal("missing mount command")
	}
	if cmd.LeaseSeconds == 0 || cmd.LeaseSeconds > 60 || cmd.Token == "" {
		t.Fatalf("invalid relative grant: %+v", cmd)
	}
	h.deliverPersonalMountStatus(a, &agentv1.PersonalMountStatus{RequestId: cmd.RequestId, MountId: cmd.MountId, State: "mounted", Path: "/mnt/opscairn/" + testMountID, ExpiresAtUnix: 1 << 60})
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("mount status not delivered")
	}
	return a, cmd
}
func TestPersonalMountFlowAdmissionGenerationAndRelay(t *testing.T) {
	h := NewHub()
	var dials atomic.Int32
	access := PersonalMountAccess{Dial: func(ctx context.Context) (net.Conn, error) {
		dials.Add(1)
		a, b := net.Pipe()
		// The real Owner CONNECT connection stays bound to this context.
		context.AfterFunc(ctx, func() {
			a.Close()
			b.Close()
		})
		go func() {
			defer b.Close()
			io.Copy(b, b)
		}()
		return a, nil
	}}
	old, cmd := personalTestMount(t, h, access)
	client := tunnelClient(t, h, "one")
	wrong := tunnelClient(t, h, "two")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, tc := range []struct {
		client agentv1.AgentChannelClient
		token  string
	}{{wrong, cmd.Token}, {client, "wrong"}} {
		stream, _ := tc.client.SpaceTunnel(ctx)
		stream.Send(&agentv1.TunnelFrame{SessionId: "11111111111111111111111111111111", MountId: testMountID, Token: tc.token, Opened: true})
		if _, err := stream.Recv(); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("invalid admission accepted: %v", err)
		}
	}
	if dials.Load() != 0 {
		t.Fatal("unauthorized admission dialed owner")
	}
	stream, _ := client.SpaceTunnel(ctx)
	stream.Send(&agentv1.TunnelFrame{SessionId: "22222222222222222222222222222222", MountId: testMountID, Token: cmd.Token, Opened: true})
	ack, err := stream.Recv()
	if err != nil || !ack.GetOpened() {
		t.Fatalf("admission failed: %v", err)
	}
	stream.Send(&agentv1.TunnelFrame{Data: []byte("personal")})
	data, err := stream.Recv()
	if err != nil || string(data.GetData()) != "personal" {
		t.Fatalf("relay failed: %v %v", data, err)
	}
	replacement := &agentConn{agentID: "one", personalMountCapable: true, outCh: make(chan *agentv1.ControlMessage, 8), stop: make(chan struct{})}
	h.RegisterConn(replacement)
	stream.Send(&agentv1.TunnelFrame{Data: []byte("old")})
	for {
		if _, err := stream.Recv(); err != nil {
			break
		}
	}
	replay, _ := client.SpaceTunnel(ctx)
	replay.Send(&agentv1.TunnelFrame{SessionId: "33333333333333333333333333333333", MountId: testMountID, Token: cmd.Token, Opened: true})
	if _, err := replay.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("old generation token accepted: %v", err)
	}
	h.deliverPersonalMountStatus(old, &agentv1.PersonalMountStatus{MountId: testMountID, State: "mounted"})
	st, _ := h.PersonalMountStatus("one", testMountID)
	if st.State != "failed" {
		t.Fatal("stale status overwrote disconnect")
	}
}
func TestPersonalMountAuthorizesEveryFlowAndEnforcesSharedLimit(t *testing.T) {
	h := NewHub()
	var denied atomic.Bool
	var calls atomic.Int32
	a, cmd := personalTestMount(t, h, PersonalMountAccess{Authorize: func(context.Context) error {
		calls.Add(1)
		if denied.Load() {
			return errors.New("revoked")
		}
		return nil
	}})
	client := tunnelClient(t, h, "one")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	h.mu.Lock()
	for i := 0; i < 16; i++ {
		h.tunnels[string(rune('a'+i))] = &pendingTunnel{agent: a, cancel: func() {}}
	}
	h.mu.Unlock()
	stream, _ := client.SpaceTunnel(ctx)
	stream.Send(&agentv1.TunnelFrame{SessionId: "44444444444444444444444444444444", MountId: testMountID, Token: cmd.Token, Opened: true})
	if _, err := stream.Recv(); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("shared limit ignored: %v", err)
	}
	h.mu.Lock()
	clear(h.tunnels)
	h.mu.Unlock()
	denied.Store(true)
	stream, _ = client.SpaceTunnel(ctx)
	stream.Send(&agentv1.TunnelFrame{SessionId: "55555555555555555555555555555555", MountId: testMountID, Token: cmd.Token, Opened: true})
	if _, err := stream.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("revocation ignored: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected start and flow authorization, got %d", calls.Load())
	}
}
func TestPersonalMountExpiryClosesAdmissionAndRequestsNormalStop(t *testing.T) {
	h := NewHub()
	a, cmd := personalTestMount(t, h, PersonalMountAccess{})
	h.mu.Lock()
	m := h.personalMounts[personalMountKey("one", testMountID)]
	m.expires = time.Now().Add(-time.Second)
	h.mu.Unlock()
	client := tunnelClient(t, h, "one")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stream, _ := client.SpaceTunnel(ctx)
	stream.Send(&agentv1.TunnelFrame{SessionId: "66666666666666666666666666666666", MountId: testMountID, Token: cmd.Token, Opened: true})
	if _, err := stream.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expired token accepted: %v", err)
	}
	select {
	case msg := <-a.outCh:
		if msg.GetPersonalMount().Action != agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_STOP {
			t.Fatal("expiry did not request Stop")
		}
	case <-ctx.Done():
		t.Fatal("expiry did not request cleanup")
	}
}
func TestPersonalMountRejectsUnboundedLease(t *testing.T) {
	if _, err := leaseSeconds(time.Now().Add(11 * time.Minute).Unix()); err == nil {
		t.Fatal("unbounded lease accepted")
	}
	if _, err := leaseSeconds(time.Now().Unix()); err == nil {
		t.Fatal("expired lease accepted")
	}
}

func TestPersonalMountNormalStopDrainsExistingFlow(t *testing.T) {
	h := NewHub()
	a, cmd := personalTestMount(t, h, PersonalMountAccess{Dial: func(context.Context) (net.Conn, error) {
		left, right := net.Pipe()
		go func() {
			defer right.Close()
			io.Copy(right, right)
		}()
		return left, nil
	}})
	client := tunnelClient(t, h, "one")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	stream, _ := client.SpaceTunnel(ctx)
	stream.Send(&agentv1.TunnelFrame{SessionId: "77777777777777777777777777777777", MountId: testMountID, Token: cmd.Token, Opened: true})
	if ack, err := stream.Recv(); err != nil || !ack.GetOpened() {
		t.Fatalf("open: %v", err)
	}
	result := make(chan error, 1)
	go func() {
		st, err := h.StopPersonalMount(ctx, "one", testMountID)
		if err == nil && st.State != "unmounted" {
			err = errors.New("not unmounted")
		}
		result <- err
	}()
	stop := (<-a.outCh).GetPersonalMount()
	if stop.Action != agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_STOP {
		t.Fatal("missing Stop")
	}
	// Native umount may need this connection to flush dirty SMB writes.
	stream.Send(&agentv1.TunnelFrame{Data: []byte("flush")})
	frame, err := stream.Recv()
	if err != nil || string(frame.GetData()) != "flush" {
		t.Fatalf("normal Stop cut flush connection: %v", err)
	}
	second, _ := client.SpaceTunnel(ctx)
	second.Send(&agentv1.TunnelFrame{SessionId: "88888888888888888888888888888888", MountId: testMountID, Token: cmd.Token, Opened: true})
	if _, err := second.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("new flow admitted while stopping: %v", err)
	}
	h.deliverPersonalMountStatus(a, &agentv1.PersonalMountStatus{RequestId: stop.RequestId, MountId: testMountID, State: "unmounted"})
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := stream.Recv(); err != nil {
			break
		}
	}
}

func TestPersonalMountCleanupQueriesLiveAgent(t *testing.T) {
	h := NewHub()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := h.StopPersonalMount(ctx, "offline", testMountID); err == nil {
		t.Fatal("offline unknown mount reported unmounted")
	}
	a := &agentConn{agentID: "one", personalMountCapable: true, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	h.RegisterConn(a)
	result := make(chan personalspace.Status, 1)
	go func() {
		st, err := h.CleanupPersonalMount(ctx, "one", testMountID)
		if err == nil {
			result <- st
		}
	}()
	cmd := (<-a.outCh).GetPersonalMount()
	if cmd.Action != agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_STOP || cmd.Share != "" || cmd.Username != "" || cmd.Password != "" {
		t.Fatal("cleanup granted credentials")
	}
	client := tunnelClient(t, h, "one")
	stream, _ := client.SpaceTunnel(ctx)
	stream.Send(&agentv1.TunnelFrame{SessionId: "99999999999999999999999999999999", MountId: testMountID, Token: cmd.Token, Opened: true})
	if _, err := stream.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("cleanup allowed data flow: %v", err)
	}
	h.deliverPersonalMountStatus(a, &agentv1.PersonalMountStatus{RequestId: cmd.RequestId, MountId: testMountID, State: "busy", Path: "/mnt/opscairn/" + testMountID, Code: "mount_busy"})
	select {
	case st := <-result:
		if st.State != "busy" {
			t.Fatalf("cleanup did not preserve real state: %+v", st)
		}
	case <-ctx.Done():
		t.Fatal("cleanup response missing")
	}
}

func TestPersonalMountCleanupUsesReplacementGeneration(t *testing.T) {
	h := NewHub()
	_, _ = personalTestMount(t, h, PersonalMountAccess{})
	current := &agentConn{agentID: "one", personalMountCapable: true, outCh: make(chan *agentv1.ControlMessage, 2), stop: make(chan struct{})}
	h.RegisterConn(current)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		st, err := h.StopPersonalMount(ctx, "one", testMountID)
		if err == nil && st.State != "busy" {
			err = errors.New("lost actual busy status")
		}
		result <- err
	}()
	var cmd *agentv1.PersonalMountCommand
	select {
	case msg := <-current.outCh:
		cmd = msg.GetPersonalMount()
	case <-ctx.Done():
		t.Fatal("cleanup was sent to stale generation")
	}
	h.deliverPersonalMountStatus(current, &agentv1.PersonalMountStatus{RequestId: cmd.RequestId, MountId: testMountID, State: "busy", Code: "mount_busy"})
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("current generation response missing")
	}
}

func TestPersonalMountActiveFlowStopsAfterAuthorizationRevocation(t *testing.T) {
	h := NewHub()
	var revoked atomic.Bool
	_, cmd := personalTestMount(t, h, PersonalMountAccess{Authorize: func(context.Context) error {
		if revoked.Load() {
			return errors.New("revoked")
		}
		return nil
	}, Dial: func(context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			io.Copy(b, b)
		}()
		return a, nil
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := tunnelClient(t, h, "one")
	stream, _ := client.SpaceTunnel(ctx)
	stream.Send(&agentv1.TunnelFrame{SessionId: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", MountId: testMountID, Token: cmd.Token, Opened: true})
	ack, err := stream.Recv()
	if err != nil || !ack.GetOpened() {
		t.Fatalf("open failed: %v", err)
	}
	revoked.Store(true)
	for {
		if _, err := stream.Recv(); err != nil {
			if ctx.Err() != nil {
				t.Fatal("active flow survived authorization revocation")
			}
			break
		}
	}
}

func TestPersonalMountCapabilitiesIgnoreLegacyWindows(t *testing.T) {
	const retiredWindowsCapability = "personal-space-windows-v1"
	for _, tc := range []struct {
		name                 string
		platform             string
		capabilities         []string
		mount, scoped, macOS bool
	}{
		{name: "old Windows", platform: "windows", capabilities: []string{retiredWindowsCapability}},
		{name: "old Windows with no OS", capabilities: []string{retiredWindowsCapability}},
		{name: "Windows with Unix capability", platform: "windows", capabilities: []string{retiredWindowsCapability, personalspace.Capability, personalspace.NamespaceCapability, personalspace.DarwinCapability}},
		{name: "legacy Linux with no OS", capabilities: []string{personalspace.Capability}, mount: true},
		{name: "Linux", platform: "linux", capabilities: []string{personalspace.Capability, personalspace.NamespaceCapability}, mount: true, scoped: true},
		{name: "macOS", platform: "darwin", capabilities: []string{personalspace.DarwinCapability}, mount: true, macOS: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var conn agentConn
			conn.setPersonalMountCapabilities(tc.platform, tc.capabilities)
			if conn.personalMountCapable != tc.mount || conn.personalMountNamespace != tc.scoped || conn.personalMountDarwin != tc.macOS {
				t.Fatal("unexpected mount capability for", tc.name)
			}
		})
	}
}
