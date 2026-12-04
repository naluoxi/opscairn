package jdbcworker

import (
	"context"
	"time"
)

// Runtime is owned by the management Service. Default maintained releases share
// one lazily started JVM. It does not install drivers, restore lost handles or
// retry a failed Open/SQL. A later, independently authorized Open can start a
// new generation after the previous process has died.
type Runtime struct {
	gate        chan struct{} // serializes generation selection and shutdown
	store       *Store
	config      Config
	process     *Process
	closed      bool
	idleTimeout time.Duration
}

func NewRuntime(store *Store, config Config) (*Runtime, error) {
	if store == nil {
		return nil, ErrUnavailable
	}
	return &Runtime{gate: make(chan struct{}, 1), store: store, config: config, idleTimeout: 15 * time.Minute}, nil
}

func (r *Runtime) Open(ctx context.Context, releaseID string, options OpenOptions) (*Session, error) {
	return r.open(ctx, releaseID, options, 0, "")
}

func (r *Runtime) open(ctx context.Context, releaseID string, options OpenOptions, bridgePort int, bridgeToken string) (*Session, error) {
	release, err := r.store.releaseFor(releaseID)
	if err != nil || release.Engine != options.Engine {
		return nil, ErrDriverMissing
	}
	files, err := r.store.Available(releaseID)
	if err != nil {
		return nil, err
	}
	p, err := r.reserve(ctx)
	if err != nil {
		return nil, err
	}
	defer p.releaseUse()
	if err := p.Load(ctx, releaseID, files); err != nil {
		return nil, err
	}
	return p.open(ctx, options, bridgePort, bridgeToken)
}

// Only a new Open may wait for a retiring generation and select a replacement.
// Once reserved, driver loading and connection establishment stay on that generation.
func (r *Runtime) reserve(ctx context.Context) (*Process, error) {
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case r.gate <- struct{}{}:
		}
		p, err := r.current(ctx)
		reserved := err == nil && p.acquireUse()
		<-r.gate
		if err != nil || reserved {
			return p, err
		}
		select {
		case <-p.exited:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Called while holding gate. The old PID must have exited before starting a JVM.
func (r *Runtime) current(ctx context.Context) (*Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.closed {
		return nil, ErrLost
	}
	if p := r.process; p != nil {
		select {
		case <-p.exited:
			r.process = nil
		default:
			return p, nil
		}
	}
	p, err := Start(ctx, r.config)
	if err != nil {
		return nil, err
	}
	r.process = p
	go p.watchIdle(r.idleTimeout)
	return p, nil
}

func (r *Runtime) Close() {
	r.gate <- struct{}{}
	defer func() { <-r.gate }()
	r.closed = true
	if r.process != nil {
		r.process.Close()
	}
}
