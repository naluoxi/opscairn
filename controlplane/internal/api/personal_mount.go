package api

import (
	"context"
	"errors"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
	shared "github.com/naluoxi/opscairn/proto/personalspace"
)

// Only a confirmation on this terminal socket may create a mount reference.
type personalMountSession struct {
	updates chan shared.Status
	actions chan bool
	cancel  context.CancelFunc
	done    chan struct{}
}

func newPersonalMountSession(ctx context.Context, attach func(context.Context) (*personalspace.Reference, error)) *personalMountSession {
	ctx, cancel := context.WithCancel(ctx)
	m := &personalMountSession{
		updates: make(chan shared.Status, 1), actions: make(chan bool, 1),
		cancel: cancel, done: make(chan struct{}),
	}
	go func() {
		defer close(m.done)
		var ref *personalspace.Reference
		var updates <-chan shared.Status
		stopping := false
		disabled := false
		defer func() {
			if ref != nil && !stopping {
				ref.Release(true)
			}
		}()
		var last shared.Status
		publish := func(st shared.Status) {
			if st == last {
				return
			}
			last = st
			select {
			case <-m.updates:
			default:
			}
			m.updates <- st
		}
		publishReference := func(st shared.Status) {
			if st.State == "unmounted" {
				ref, updates, stopping = nil, nil, false
				disabled = st.Code == personalspace.ErrAssetMountDisabled.Error()
				st = shared.Status{State: "off"}
				if disabled {
					st.State = "disabled"
				}
			}
			publish(st)
		}
		publish(shared.Status{State: "off"})
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case enable := <-m.actions:
				if !enable && ref != nil && !stopping && ref.Status().Code != "cleanup_pending" {
					ref.Release(true)
					updates = nil
					stopping = true
					publishReference(ref.Status())
				}
				if !enable || ref != nil || disabled {
					continue
				}
				var err error
				ref, err = attach(ctx)
				if err == nil {
					updates = ref.Updates()
					continue
				}
				var pending *personalspace.CleanupPending
				if errors.As(err, &pending) {
					publish(pending.Status)
					continue
				}
				st := shared.Status{State: "failed", Code: "mount_unavailable"}
				if errors.Is(err, agentapi.ErrAgentUpdating) {
					st.Code = "agent_updating"
				} else if errors.Is(err, personalspace.ErrAssetMountDisabled) {
					disabled = true
					st.State = "disabled"
				} else if err.Error() == "agent_mount_unsupported" {
					st.State = "unsupported"
				}
				publish(st)
			case <-ticker.C:
				if stopping {
					publishReference(ref.Status())
				}
			case st := <-updates:
				publishReference(st)
			}
		}
	}()
	return m
}

func (m *personalMountSession) handle(kind string, confirmed bool) bool {
	switch kind {
	case "personal_space_enable", "personal_space_disable":
		enable := kind == "personal_space_enable"
		if m != nil && (!enable || confirmed) {
			select {
			case m.actions <- enable:
			default:
			}
		}
		return true
	default:
		return false
	}
}

func (m *personalMountSession) Close() {
	m.cancel()
	<-m.done
}
