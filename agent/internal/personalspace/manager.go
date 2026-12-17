// Package personalspace manages temporary native SMB mounts on the Agent host.
// It does not implement a file system or arbitrate writers.
package personalspace

import (
	"context"
	"net"
	"os"

	wire "github.com/naluoxi/opscairn/proto/personalspace"
)

const MaxLease = wire.MaxLease

type Dial func(context.Context) (net.Conn, error)

type Options struct {
	// StateDir is a private directory beside the Agent identity file. It holds
	// ownership manifests, never the SMB password after mount has returned.
	StateDir string
}

type backend interface {
	Start(context.Context, wire.Mount, Dial) wire.Status
	Renew(context.Context, string, int64) wire.Status
	Stop(context.Context, string) wire.Status
	Status(string) wire.Status
	StopAll(context.Context) []wire.Status
	ownsPartition(path, source string) bool
}

type Manager struct{ backend }

func (m *Manager) NamespaceUsable() bool {
	if m == nil {
		return false
	}
	scoped, ok := m.backend.(interface{ namespaceUsable() bool })
	return ok && scoped.namespaceUsable()
}

func (m *Manager) StartInNamespace(ctx context.Context, mount wire.Mount, dial Dial, namespace *os.File) wire.Status {
	if namespace == nil {
		return m.Start(ctx, mount, dial)
	}
	if scoped, ok := m.backend.(interface {
		start(context.Context, wire.Mount, Dial, *os.File) wire.Status
	}); ok {
		return scoped.start(ctx, mount, dial, namespace)
	}
	return failure(mount.ID, "mount_namespace_unavailable")
}

// OwnsPartition is for host metrics only. File access still enumerates all drives.
func (m *Manager) OwnsPartition(path, source string) bool {
	return m != nil && m.ownsPartition(path, source)
}

// New recovers only mounts whose persisted ownership and kernel identity match.
// ctx owns the Manager lifetime; cancelling it stops admission and requests normal
// unmounts. Busy mounts retain their manifests for the next process to recover.
func New(ctx context.Context, opts Options) (*Manager, error) {
	b, err := newBackend(ctx, opts)
	if err != nil || b == nil {
		return nil, err
	}
	return &Manager{backend: b}, nil
}

func failure(id, code string) wire.Status {
	return wire.Status{ID: id, State: "failed", Code: code}
}

// Busy includes mounts recovered from a previous process.
func (m *Manager) Busy() bool {
	if m == nil {
		return false
	}
	backend, ok := m.backend.(interface{ busy() bool })
	return ok && backend.busy()
}
