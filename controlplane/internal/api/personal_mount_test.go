package api

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
)

func TestPersonalMountRequiresExplicitConfirmation(t *testing.T) {
	var attempts atomic.Int32
	session := newPersonalMountSession(context.Background(), func(context.Context) (*personalspace.Reference, error) {
		attempts.Add(1)
		return nil, personalspace.ErrAssetMountDisabled
	})
	defer session.Close()

	expectState := func(want string) {
		t.Helper()
		select {
		case st := <-session.updates:
			if st.State != want {
				t.Fatalf("mount state = %q, want %q", st.State, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("no mount state %q", want)
		}
	}
	expectState("off")
	if session.handle("personal_space_retry", true) {
		t.Fatal("legacy retry is still accepted")
	}
	if !session.handle("personal_space_enable", false) || len(session.actions) != 0 || attempts.Load() != 0 {
		t.Fatal("unconfirmed mount was queued")
	}
	session.handle("personal_space_enable", true)
	expectState("disabled")
	if attempts.Load() != 1 {
		t.Fatal("explicit mount did not consult server admission")
	}
	session.handle("personal_space_disable", false)
	select {
	case st := <-session.updates:
		t.Fatalf("late unmount replaced the disabled state with %q", st.State)
	case <-time.After(25 * time.Millisecond):
	}
}

func TestPersonalMountControlsOnIneligibleTerminal(t *testing.T) {
	var session *personalMountSession
	if !session.handle("personal_space_enable", true) || !session.handle("personal_space_disable", false) {
		t.Fatal("ineligible terminal did not consume mount controls")
	}
	if session.handle("resize", false) {
		t.Fatal("mount session consumed resize")
	}
}
