package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

// Only the serving Panel participates. Migration locking and maintenance
// commands have a separate lifetime and continue to use Open.
const (
	panelLockID       int64 = 5715157261208676179
	coordinatorLockID       = panelLockID + 1
)

var errActivePanel = errors.New("another Panel is active on this database")
var errDrainingPanel = errors.New("previous Panel connections still hold the database lock")

type PanelDB struct {
	*sql.DB
	owner    atomic.Pointer[panelOwner]
	cancel   context.CancelFunc
	done     chan struct{}
	lost     chan struct{}
	restored chan struct{}
}

type panelOwner struct {
	session context.Context
	revoke  context.CancelFunc
	conn    *pgx.Conn
	started time.Time
	pid     int32
}

func temporaryStartup(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "57P03", "57P01", "53300", "08001", "08006":
			return true
		}
		return false
	}
	var dns *net.DNSError
	return errors.As(err, &dns) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ETIMEDOUT) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, io.EOF) || errors.Is(err, context.DeadlineExceeded)
}

// First acquire exclusive ownership, then downgrade to shared before admitting
// pool sessions. Each pool connection pins that ownership until it closes.
// Losing the coordinator alone cannot admit a second writer mid-transaction.
func acquirePanel(ctx context.Context, cfg *pgx.ConnConfig, previous *panelOwner) (*panelOwner, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	o := &panelOwner{conn: conn}
	var ok bool
	err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1),pg_backend_pid(),backend_start FROM pg_stat_activity WHERE pid=pg_backend_pid()`, panelLockID).Scan(&ok, &o.pid, &o.started)
	if err == nil && !ok && previous != nil {
		// A timed-out connection can still hold the shared lock on the
		// server. Only a different live coordinator proves a takeover.
		var free, stillOurs bool
		err = conn.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1), EXISTS (
			SELECT FROM pg_stat_activity WHERE pid=$2 AND backend_start=$3 AND datname=current_database()
		)`, coordinatorLockID, previous.pid, previous.started).Scan(&free, &stillOurs)
		if err == nil && (free || stillOurs) {
			err = errDrainingPanel
		}
	}
	if err == nil && !ok {
		err = errActivePanel
	}
	if err == nil {
		_, err = conn.Exec(ctx, `SELECT pg_advisory_lock_shared($1), pg_advisory_lock($2)`, panelLockID, coordinatorLockID)
	}
	if err == nil {
		_, err = conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, panelLockID)
	}
	if err != nil {
		conn.Close(ctx)
		return nil, err
	}
	o.session, o.revoke = context.WithCancel(context.Background())
	return o, nil
}

func (p *PanelDB) join(ctx context.Context, c *pgx.Conn) (err error) {
	defer func() {
		if err != nil {
			c.Close(ctx)
		}
	}()
	o := p.owner.Load()
	if o == nil {
		return driver.ErrBadConn
	}
	// A stale pool reconnecting after a database restart must not join a
	// different Panel's shared lock, even when a backend PID is reused.
	var ok bool
	if err = c.QueryRow(ctx, `SELECT pg_try_advisory_lock_shared($1)`, panelLockID).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errActivePanel
	}
	err = c.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE pid=$1 AND backend_start=$2 AND datname=current_database())`, o.pid, o.started).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok || p.owner.Load() != o {
		return driver.ErrBadConn
	}
	return nil
}

func OpenPanel(ctx context.Context, dsn string) (*PanelDB, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("database configuration: %w", err)
	}
	return openPanel(ctx, cfg)
}

func openPanel(ctx context.Context, cfg *pgx.ConnConfig) (*PanelDB, error) {
	var err error
	startup, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	var o *panelOwner
	for {
		o, err = acquirePanel(startup, cfg, nil)
		if err == nil {
			break
		}
		if !temporaryStartup(err) {
			return nil, fmt.Errorf("connect to database: %w", err)
		}
		select {
		case <-startup.Done():
			return nil, fmt.Errorf("waiting for PostgreSQL: %w", startup.Err())
		case <-time.After(time.Second):
		}
	}
	p := &PanelDB{done: make(chan struct{}), lost: make(chan struct{}), restored: make(chan struct{}, 1)}
	p.owner.Store(o)
	p.DB = stdlib.OpenDB(*cfg,
		stdlib.OptionBeforeConnect(func(context.Context, *pgx.ConnConfig) error {
			if !p.Active() {
				return errors.New("Panel database session unavailable")
			}
			return nil
		}),
		stdlib.OptionAfterConnect(p.join),
		stdlib.OptionResetSession(func(context.Context, *pgx.Conn) error {
			if !p.Active() {
				return driver.ErrBadConn
			}
			return nil
		}),
	)
	p.SetMaxOpenConns(10)
	p.SetMaxIdleConns(5)
	monitor, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	go p.watch(monitor, cfg, o)
	return p, nil
}

func (p *PanelDB) Active() bool              { return p.owner.Load() != nil }
func (p *PanelDB) Lost() <-chan struct{}     { return p.lost }
func (p *PanelDB) Restored() <-chan struct{} { return p.restored }

// Session ends on ownership loss. A previously authenticated Agent must
// reconnect and pass admission again, even if this process regains the lock.
func (p *PanelDB) Session() context.Context {
	if o := p.owner.Load(); o != nil {
		return o.session
	}
	return nil
}

func (p *PanelDB) watch(ctx context.Context, cfg *pgx.ConnConfig, o *panelOwner) {
	defer close(p.done)
	defer p.owner.Store(nil)
	defer func() {
		if o != nil {
			o.revoke()
			o.conn.Close(context.Background())
		}
	}()
	var previous *panelOwner
	for {
		if o != nil {
			// Read the dedicated socket while idle so a backend termination
			// fences streams immediately. Ping also detects silent partitions.
			probe, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := o.conn.PgConn().WaitForNotification(probe)
			cancel()
			if ctx.Err() != nil {
				return
			}
			if err == nil || errors.Is(err, context.DeadlineExceeded) {
				probe, cancel = context.WithTimeout(ctx, 2*time.Second)
				err = o.conn.Ping(probe)
				cancel()
			}
			if err == nil {
				continue
			}
			p.owner.Store(nil)
			o.revoke()
			p.SetMaxIdleConns(0)
			o.conn.Close(ctx)
			previous = o
			o = nil
			log.Print("[panel] database session lost, suspending work until ownership is restored")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		if p.Stats().InUse > 0 {
			continue
		}
		next, err := acquirePanel(ctx, cfg, previous)
		if err != nil {
			if errors.Is(err, errActivePanel) {
				close(p.lost)
				return
			}
			continue
		}
		o = next
		previous = nil
		p.owner.Store(o)
		p.SetMaxIdleConns(5)
		select {
		case p.restored <- struct{}{}:
		default:
		}
		log.Print("[panel] database ownership restored")
	}
}

func (p *PanelDB) Close() error {
	err := p.DB.Close()
	p.cancel()
	<-p.done
	return err
}
