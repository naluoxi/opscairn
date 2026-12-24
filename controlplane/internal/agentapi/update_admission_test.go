package agentapi

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/personalspace"
)

func TestUpdateDuringAuthorization(t *testing.T) {
	for _, mode := range []string{"manual", "reconnect_auto", "offline_reconnect_auto", "reconnect_only"} {
		for _, kind := range []string{"terminal", "tunnel", "reverse", "file", "docker", "smart", "execution", "mount"} {
			if mode == "offline_reconnect_auto" && kind == "mount" {
				// Mounts require a connected generation before entering the guard.
				continue
			}
			t.Run(mode+"/"+kind, func(t *testing.T) {
				newConn := func() *agentConn {
					return &agentConn{
						agentID: "agent", tunnelCapable: true, reverseCapable: true, filesCapable: true, personalMountCapable: true,
						dockerCapable: true, smartCapable: true, smartPolicyCapable: true, smartEnabled: true, executionCapable: true,
						outCh: make(chan *agentv1.ControlMessage, 4), stop: make(chan struct{}),
					}
				}
				h := NewHub()
				u := Updates{hub: h}
				before, after := newConn(), newConn()
				defer close(before.stop)
				defer close(after.stop)
				if mode != "offline_reconnect_auto" {
					h.RegisterConn(before)
				}
				h.admitAgent = func(_ context.Context, _ string, admit func() error) error {
					c := before
					task := &UpdateTask{ID: "update", agent: "agent"}
					if mode == "manual" {
						task.actor = 1
					} else {
						h.RegisterConn(after)
						c = after
					}
					if mode != "reconnect_only" {
						if !u.reserve(c, task) {
							t.Fatal("reservation failed")
						}
						if err := u.send(c, task, "offer"); err != nil {
							t.Fatal(err)
						}
						if (<-c.outCh).GetUpdate().GetAction() != "offer" {
							t.Fatal("missing offer")
						}
					}
					return admit()
				}
				ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
				defer cancel()
				var err error
				switch kind {
				case "terminal":
					err = h.OpenTerminal("agent", "term", "", 80, 24, false)
				case "tunnel":
					_, err = h.DialTCP(ctx, "agent", "127.0.0.1", 22)
				case "reverse":
					_, err = h.ListenTCP(ctx, "agent", "127.0.0.1", 8080)
				case "file":
					_, err = h.OpenFiles(ctx, "agent")
				case "docker":
					_, err = h.OpenDocker(ctx, "agent")
				case "smart":
					_, err = h.OpenSmart(ctx, "agent")
				case "execution":
					_, err = h.openDataStreamKind(ctx, "agent", "", 0, false, true)
				case "mount":
					m := personalspace.Mount{ID: testMountID, Share: "personal", Username: "fixture", Password: "fixture", ExpiresAtUnix: time.Now().Add(time.Minute).Unix()}
					access := PersonalMountAccess{
						Context:   ctx,
						Authorize: func(context.Context) error { return nil },
						Dial:      func(context.Context) (net.Conn, error) { return nil, errors.New("unexpected dial") },
					}
					_, err = h.StartPersonalMount(ctx, "agent", m, access)
					if _, ok := h.PersonalMountStatus("agent", testMountID); ok {
						t.Error("rejected mount was retained")
					}
					if mode == "manual" {
						if _, again := h.StartPersonalMount(ctx, "agent", m, access); !errors.Is(again, ErrAgentUpdating) {
							t.Errorf("repeat: %v", again)
						}
					}
				}
				if err == nil || mode != "reconnect_only" && !errors.Is(err, ErrAgentUpdating) {
					t.Errorf("admission error: %v", err)
				}
				if len(before.outCh)+len(after.outCh) != 0 {
					t.Error("stale request queued")
				}
			})
		}
	}
}

func TestManualUpdateRejectsUnclaimedStream(t *testing.T) {
	h := NewHub()
	c := &agentConn{agentID: "agent", tunnelCapable: true, outCh: make(chan *agentv1.ControlMessage, 1)}
	h.RegisterConn(c)
	u := Updates{hub: h}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := h.DialTCP(ctx, "agent", "127.0.0.1", 22)
		done <- err
	}()
	select {
	case <-c.outCh:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if u.reserve(c, &UpdateTask{ID: "automatic"}) || !u.reserve(c, &UpdateTask{ID: "manual", actor: 1}) {
		t.Fatal("unexpected reservation result")
	}
	if err := <-done; !errors.Is(err, ErrAgentUpdating) {
		t.Fatal(err)
	}
}

func TestUpdateDuringMountAuthorization(t *testing.T) {
	h := NewHub()
	u := Updates{hub: h}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var initial atomic.Bool
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	c, cmd := personalTestMount(t, h, PersonalMountAccess{
		Context: ctx,
		Authorize: func(ctx context.Context) error {
			if !initial.Swap(true) {
				return nil // Initial mount.
			}
			entered <- struct{}{}
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		Dial: func(context.Context) (net.Conn, error) {
			t.Error("new personal flow reached the owner while updating")
			return nil, errors.New("unexpected dial")
		},
	})
	client := tunnelClient(t, h, "one")
	stream, err := client.SpaceTunnel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.Send(&agentv1.TunnelFrame{SessionId: "77777777777777777777777777777777", MountId: testMountID, Token: cmd.Token, Opened: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if u.reserve(c, &UpdateTask{ID: "automatic"}) || !u.reserve(c, &UpdateTask{ID: "manual", actor: 1}) {
		t.Fatal("unexpected reservation result")
	}
	close(release)
	if _, err = stream.Recv(); err == nil {
		t.Fatal("personal flow admitted during update")
	}

	done := make(chan error, 1)
	go func() {
		_, err := h.StopPersonalMount(ctx, "one", testMountID)
		done <- err
	}()
	select {
	case msg := <-c.outCh:
		stop := msg.GetPersonalMount()
		if stop.GetAction() != agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_STOP {
			t.Fatal("expected STOP")
		}
		h.deliverPersonalMountStatus(c, &agentv1.PersonalMountStatus{RequestId: stop.RequestId, MountId: testMountID, State: "unmounted"})
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
