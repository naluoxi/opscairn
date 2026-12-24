package agentapi

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentinstall"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
)

const updateCapability = "self-update-v1"

var ErrAgentUpdating = errors.New("Agent 正在升级")

type updatePackages interface {
	Manifest() agentinstall.Manifest
	UpdateTarget(current, os, arch string) (agentinstall.Target, agentinstall.UpdateAction)
	PruneArtifacts(map[string]bool) error
	PrepareArtifact(context.Context, agentinstall.Target, func()) (bool, error)
	OpenArtifact(name string) (*os.File, agentinstall.Target, error)
}

type Updates struct {
	db        *sql.DB
	hub       *Hub
	auditLog  *auth.Service
	installer updatePackages
	signal    chan struct{}
	cacheAll  func()
}

func (h *Hub) StartUpdates(ctx context.Context, db *sql.DB, audit *auth.Service, installer *agentinstall.Service) {
	if installer == nil {
		return
	}
	h.updates = &Updates{db: db, hub: h, auditLog: audit, installer: installer, signal: make(chan struct{}, 1)}
	u := h.updates
	u.cacheAll = func() { installer.CacheAll(ctx, u.wake) }
	go u.run(ctx)
}

func (h *Hub) Updates() *Updates {
	if h == nil {
		return nil
	}
	return h.updates
}

func (u *Updates) wake() {
	select {
	case u.signal <- struct{}{}:
	default:
	}
}

func (u *Updates) run(ctx context.Context) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	cleanup := time.NewTicker(24 * time.Hour)
	defer cleanup.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-cleanup.C:
			if err := u.pruneArtifacts(ctx); err != nil {
				log.Printf("[agent-update] cache cleanup: %v", err)
			}
			if _, err := u.db.ExecContext(ctx, `DELETE FROM agent_update_tasks WHERE finished_at<now()-interval '90 days'
     AND (target_commit<>$1 OR status NOT IN ('failed','rolled_back'))`, u.installer.Manifest().Commit); err != nil {
				log.Printf("[agent-update] cleanup: %v", err)
			}
			continue
		case <-tick.C:
			u.discover(ctx)
		case <-u.signal:
		}
		if err := u.sweep(ctx); err != nil && ctx.Err() == nil {
			log.Printf("[agent-update] schedule: %v", err)
		}
	}
}

func (u *Updates) pruneArtifacts(ctx context.Context) error {
	rows, err := u.db.QueryContext(ctx, `SELECT DISTINCT to_version FROM agent_update_tasks
 WHERE finished_at IS NULL OR finished_at >= now()-interval '30 days'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	keep := make(map[string]bool)
	for rows.Next() {
		var version string
		if err = rows.Scan(&version); err != nil {
			return err
		}
		keep[version] = true
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return u.installer.PruneArtifacts(keep)
}

func (u *Updates) discover(ctx context.Context) {
	u.hub.mu.RLock()
	var agents []*agentConn
	for _, c := range u.hub.conns {
		if c.updateInfo != nil && c.draining == "" {
			agents = append(agents, c)
		}
	}
	u.hub.mu.RUnlock()
	for _, c := range agents {
		if target, ok := u.target(c); ok {
			if _, err := u.queue(ctx, c, target, 0); err != nil && !errors.Is(err, enrollment.ErrAgentLifecycleConflict) && ctx.Err() == nil {
				log.Printf("[agent-update] discovery: %v", err)
			}
		}
	}
}

// Serialize admission with terminal opens and stream registration. The Agent
// separately checks persistent shells and jobs without open transport streams.
func (u *Updates) reserve(c *agentConn, t *UpdateTask) bool {
	// Automatic reservations check opening under Hub.mu instead. Manual
	// ones serialize only with the bounded enqueue, never the task lifetime.
	if t.actor != 0 {
		c.dispatch.Lock()
		defer c.dispatch.Unlock()
	}
	h := u.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[c.agentID] != c || h.upgrading[c.agentID] != "" && h.upgrading[c.agentID] != t.ID {
		return false
	}
	if t.actor == 0 {
		if c.opening > 0 || h.admissions[c.agentID] > 0 {
			return false
		}
		for _, b := range h.bridges {
			if b.agentID == c.agentID {
				return false
			}
		}
		for _, p := range h.tunnels {
			if p.agent == c && p.ctx.Err() == nil {
				return false
			}
		}
		for _, m := range h.personalMounts {
			if m.agent == c && m.ctx.Err() == nil {
				return false
			}
		}
	} else {
		// Stop reverse listeners (and their children) before an explicit
		// update. Reject pending dials and let other connected streams drain.
		for _, p := range h.tunnels {
			if p.agent == c && p.listener != nil {
				p.cancel()
				continue
			}
			if p.agent != c || p.claimed {
				continue
			}
			if p.personal {
				p.cancel()
			} else if p.ready != nil {
				p.claimed = true
				close(p.ready)
			}
		}
	}
	h.upgrading[c.agentID] = t.ID
	c.draining = t.ID
	return true
}

func (u *Updates) release(agent, id string) {
	u.hub.mu.Lock()
	defer u.hub.mu.Unlock()
	if u.hub.upgrading[agent] == id {
		delete(u.hub.upgrading, agent)
	}
	if c := u.hub.conns[agent]; c != nil && c.draining == id {
		c.draining = ""
	}
}

// A task row is durable across disconnects and Panel restarts. due_at is
// either a scheduling deadline or the expiry of a dispatched attempt.
func (u *Updates) sweep(ctx context.Context) error {
	rows, err := u.db.QueryContext(ctx, `SELECT id FROM agent_update_tasks WHERE finished_at IS NULL
 AND status<>'reconciling' AND due_at<=now() ORDER BY requested_by IS NULL, due_at`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if rows.Err() != nil {
		return rows.Err()
	}
	for _, id := range ids {
		if err = u.dispatch(ctx, id); err != nil && !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
			log.Printf("[agent-update] dispatch %s: %v", id, err)
		}
	}
	return nil
}

func (u *Updates) dispatch(parent context.Context, id string) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t, err := scanUpdate(tx.QueryRowContext(ctx, "SELECT "+taskColumns+" FROM agent_update_tasks WHERE id=$1 AND finished_at IS NULL AND due_at<=now() FOR UPDATE SKIP LOCKED", id))
	if err != nil {
		return err
	}
	c, online := u.hub.Conn(t.agent)
	if !t.waiting() {
		if t.Status == "reconciling" {
			return nil
		}
		state := "reconciling"
		if t.Status == "downloading" {
			state = "failed"
		}
		if err = u.save(ctx, tx, t, state, "update_timeout"); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		if state == "failed" {
			if online {
				_ = u.send(c, t, "cancel")
			}
			u.release(t.agent, t.ID)
		}
		return nil
	}
	reason, err := u.denial(ctx, tx, t)
	if err != nil {
		return err
	}
	if reason == "" && t.actor != 0 && time.Since(t.due) > time.Minute {
		reason = "update_timeout"
	}
	if reason == "" && !online {
		if t.actor == 0 {
			return nil
		}
		reason = "offline"
	}
	var target agentinstall.Target
	if reason == "" {
		var ok bool
		target, ok = u.target(c)
		if !ok || !t.matchesPackage(target) || !t.matchesSource(c.updateInfo) || c.updateHost != int64(t.host) {
			reason = "superseded"
		}
	}
	if reason != "" {
		if err = u.save(ctx, tx, t, "cancelled", reason); err != nil {
			return err
		}
		return tx.Commit()
	}
	if t.actor == 0 {
		// Limit unattended rollout across all Panel workers, including after restart.
		if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext('opscairn.agent.rollout'))"); err != nil {
			return err
		}
		var full, paused bool
		err = tx.QueryRowContext(ctx, `WITH recent AS (
 SELECT host_id,status,reason FROM agent_update_tasks WHERE sha256=$1 AND finished_at IS NOT NULL
 AND status<>'cancelled' ORDER BY finished_at DESC LIMIT 3
 )
 SELECT (SELECT count(*) FROM agent_update_tasks WHERE requested_by IS NULL AND status IN ('downloading','applying','committing'))>=2,
 EXISTS (SELECT 1 FROM recent WHERE reason IN ('build_mismatch','invalid_package','checksum_mismatch'))
 OR (SELECT count(DISTINCT host_id) FROM recent WHERE status IN ('failed','rolled_back'))=3`, t.sha).Scan(&full, &paused)
		if err != nil {
			return err
		}
		if paused {
			if t.Reason != "rollout_paused" {
				log.Printf("[agent-update] automatic rollout paused for %s %s", t.To, t.arch)
				if err = u.save(ctx, tx, t, "queued", "rollout_paused"); err != nil {
					return err
				}
				return tx.Commit()
			}
			return nil
		}
		if full {
			return nil
		}
	}
	// Keep the Agent usable while the Panel fills its cache. The next
	// dispatch repeats all checks, including the manual interruption deadline.
	if ready, prepareErr := u.installer.PrepareArtifact(parent, target, u.wake); !ready {
		state, reason := "queued", "preparing_package"
		if prepareErr != nil {
			reason = "package_unavailable"
			if t.actor != 0 {
				state = "cancelled"
			} else {
				t.due = time.Now().Add(time.Minute)
			}
		}
		if t.Reason == reason && prepareErr == nil {
			return nil
		}
		if err = u.save(ctx, tx, t, state, reason); err != nil {
			return err
		}
		return tx.Commit()
	}
	if !u.reserve(c, t) {
		if t.actor != 0 {
			if err = u.save(ctx, tx, t, "cancelled", "offline"); err != nil {
				return err
			}
			return tx.Commit()
		}
		t.due = time.Now().Add(30 * time.Second)
		if err = u.save(ctx, tx, t, "waiting_idle", "busy"); err != nil {
			return err
		}
		return tx.Commit()
	}
	t.instance = c.executionInstance
	t.attempt = uuid.NewString()
	t.due = time.Now().Add(10 * time.Minute)
	t.Received = 0
	if err = u.save(ctx, tx, t, "downloading", ""); err == nil {
		err = tx.Commit()
	}
	if err != nil {
		u.release(t.agent, t.ID)
		return err
	}
	if err = u.send(c, t, "offer"); err != nil {
		// A failed enqueue cannot have delivered the offer. Never replay it
		// after a connection change, especially for an interrupting request.
		u.release(t.agent, t.ID)
		_, expireErr := u.db.ExecContext(ctx, "UPDATE agent_update_tasks SET due_at=now() WHERE id=$1 AND attempt=$2 AND status='downloading'", t.ID, t.attempt)
		u.wake()
		return errors.Join(err, expireErr)
	}
	return nil
}

func (u *Updates) denial(ctx context.Context, tx *sql.Tx, t *UpdateTask) (string, error) {
	var enabled bool
	err := tx.QueryRowContext(ctx, `SELECT h.agent_auto_update FROM hosts h JOIN agents a ON a.host_id=h.id
 WHERE h.id=$1 AND a.id=$2 AND h.removed_at IS NULL AND a.revoked_at IS NULL FOR SHARE OF a`, t.host, t.agent).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return "authorization_revoked", nil
	}
	if err != nil {
		return "", err
	}
	if t.actor != 0 {
		if err = lockAdmin(ctx, tx, t.actor); errors.Is(err, sql.ErrNoRows) {
			return "authorization_revoked", nil
		}
		if err != nil {
			return "", err
		}
	} else if !enabled {
		return "disabled", nil
	}
	m := u.installer.Manifest()
	if t.commit != m.Commit || t.To != m.Version {
		return "superseded", nil
	}
	for _, a := range m.Targets {
		if t.matchesPackage(a) {
			return "", nil
		}
	}
	return "superseded", nil
}

// CacheAll uses the scheduler lifetime so navigating away does not cancel downloads.
func (u *Updates) CacheAll() { u.cacheAll() }

func (u *Updates) ActivePackages(ctx context.Context) (map[string]bool, error) {
	rows, err := u.db.QueryContext(ctx, "SELECT DISTINCT sha256 FROM agent_update_tasks WHERE finished_at IS NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keep := make(map[string]bool)
	for rows.Next() {
		var digest string
		if err := rows.Scan(&digest); err != nil {
			return nil, err
		}
		keep[digest] = true
	}
	return keep, rows.Err()
}
