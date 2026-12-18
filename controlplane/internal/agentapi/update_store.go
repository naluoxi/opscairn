package agentapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentinstall"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

type UpdateTask struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Source   string `json:"source"`
	From     string `json:"from_version"`
	To       string `json:"to_version"`
	Reason   string `json:"reason,omitempty"`
	Size     int64  `json:"size"`
	Received int64  `json:"received"`

	host                            idgen.ID
	agent                           string
	actor                           idgen.ID
	commit, arch, sha, binarySHA    string
	sourceCommit, sourceSHA, method string
	commitPermitted                 bool
	binarySize                      int64
	attempt, instance               string
	retries                         int
	due                             time.Time
}

const taskColumns = `id,host_id,agent_id,COALESCE(requested_by,0),from_version,to_version,target_commit,
arch,sha256,binary_sha256,size_bytes,binary_size,status,reason,attempt,instance,retries,received,due_at,source_commit,source_sha256,install_method,commit_permitted`

func scanUpdate(row interface{ Scan(...any) error }) (*UpdateTask, error) {
	var t UpdateTask
	err := row.Scan(&t.ID, &t.host, &t.agent, &t.actor, &t.From, &t.To, &t.commit, &t.arch, &t.sha, &t.binarySHA, &t.Size, &t.binarySize, &t.Status, &t.Reason, &t.attempt, &t.instance, &t.retries, &t.Received, &t.due, &t.sourceCommit, &t.sourceSHA, &t.method, &t.commitPermitted)
	if err != nil {
		return nil, err
	}
	t.Source = "automatic"
	if t.actor != 0 {
		t.Source = "manual"
	}
	return &t, nil
}

func (t *UpdateTask) waiting() bool { return t.Status == "queued" || t.Status == "waiting_idle" }
func (t *UpdateTask) terminal() bool {
	switch t.Status {
	case "failed", "succeeded", "rolled_back", "cancelled":
		return true
	}
	return false
}

func (u *Updates) audit(ctx context.Context, tx *sql.Tx, t *UpdateTask, outcome string) error {
	detail := auth.AuditDetail{ActorType: "system", ResourceType: "asset", HostID: t.host, AgentID: t.agent, Outcome: outcome, ChangeKind: t.Source, ResourceContext: t.From + " → " + t.To}
	if t.Reason != "" {
		detail.ExecutionLabel = t.Reason
	}
	name := "system"
	if t.actor != 0 {
		detail.ActorType = "user"
		detail.ActorID = t.actor
		name = fmt.Sprint(t.actor)
	}
	return u.auditLog.AuditEventInTx(ctx, tx, name, "agent.update", t.ID, detail)
}

// The caller holds the task row lock. No outbound command is sent until both
// the transition and its audit record have committed.
func (u *Updates) save(ctx context.Context, tx *sql.Tx, t *UpdateTask, state, reason string) error {
	t.Status, t.Reason = state, reason
	_, err := tx.ExecContext(ctx, `UPDATE agent_update_tasks SET status=$2,reason=$3,attempt=$4,instance=$5,
 retries=$6,received=$7,due_at=$8,requested_by=NULLIF($9::bigint,0),updated_at=now(),
 commit_permitted=commit_permitted OR $2='committing',finished_at=CASE WHEN $10 THEN now() END WHERE id=$1`, t.ID, state, reason, t.attempt, t.instance, t.retries, t.Received, t.due, t.actor, t.terminal())
	if err != nil {
		return err
	}
	switch state {
	case "queued":
		if reason == "preparing_package" || reason == "package_unavailable" {
			return nil // Cache retries are part of the existing request.
		}
		return u.audit(ctx, tx, t, "requested")
	case "downloading", "applying", "committing":
		return u.audit(ctx, tx, t, "dispatched")
	case "reconciling":
		return u.audit(ctx, tx, t, "unknown")
	case "succeeded":
		return u.audit(ctx, tx, t, "succeeded")
	case "failed", "rolled_back", "cancelled":
		return u.audit(ctx, tx, t, "failed")
	}
	return nil
}

func lockAdmin(ctx context.Context, tx *sql.Tx, actor idgen.ID) error {
	var id int64
	return tx.QueryRowContext(ctx, "SELECT id FROM users WHERE id=$1 AND enabled AND role='admin' FOR SHARE", actor).Scan(&id)
}

func (u *Updates) Status(ctx context.Context, host idgen.ID, agent string) (bool, string, *UpdateTask, error) {
	var enabled bool
	if err := u.db.QueryRowContext(ctx, "SELECT agent_auto_update FROM hosts WHERE id=$1 AND removed_at IS NULL", host).Scan(&enabled); err != nil {
		return false, "", nil, err
	}
	state := "offline"
	if c, ok := u.hub.Conn(agent); ok {
		state = "unsupported"
		if c.updateInfo != nil {
			state = c.updateInfo.Update.State
		}
	}
	t, err := scanUpdate(u.db.QueryRowContext(ctx, "SELECT "+taskColumns+" FROM agent_update_tasks WHERE host_id=$1 AND agent_id=$2 ORDER BY created_at DESC LIMIT 1", host, agent))
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return enabled, state, t, err
}

func (u *Updates) Enable(ctx context.Context, host idgen.ID, actor *auth.User, enabled bool) error {
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockAdmin(ctx, tx, actor.ID); err != nil {
		return err
	}
	var name string
	if err = tx.QueryRowContext(ctx, "UPDATE hosts SET agent_auto_update=$2 WHERE id=$1 AND removed_at IS NULL RETURNING name", host, enabled).Scan(&name); err != nil {
		return err
	}
	change := "enabled"
	if !enabled {
		change = "disabled"
		t, e := scanUpdate(tx.QueryRowContext(ctx, "SELECT "+taskColumns+" FROM agent_update_tasks WHERE host_id=$1 AND agent_id IN (SELECT id FROM agents WHERE host_id=$1 AND revoked_at IS NULL) AND requested_by IS NULL AND status IN ('queued','waiting_idle') FOR UPDATE", host))
		if e == nil {
			if err = u.save(ctx, tx, t, "cancelled", "disabled"); err != nil {
				return err
			}
		} else if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
	}
	if err = u.auditLog.AuditEventInTx(ctx, tx, actor.Username, "agent.auto_update", fmt.Sprint(host), auth.AuditDetail{ActorType: "user", ActorID: actor.ID, ResourceType: "asset", HostID: host, HostName: name, ChangeKind: change, Outcome: "succeeded"}); err != nil {
		return err
	}
	return tx.Commit()
}

func (u *Updates) Resolve(ctx context.Context, host idgen.ID, actor idgen.ID, agent, id string) (*UpdateTask, error) {
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = lockAdmin(ctx, tx, actor); err != nil {
		return nil, err
	}
	t, err := scanUpdate(tx.QueryRowContext(ctx, "SELECT "+taskColumns+" FROM agent_update_tasks WHERE id=$1 AND host_id=$2 AND agent_id=$3 AND status='reconciling' FOR UPDATE", id, host, agent))
	if err != nil {
		return nil, err
	}
	if err = u.save(ctx, tx, t, "failed", "unconfirmed"); err != nil {
		return nil, err
	}
	resolution := *t
	resolution.actor = actor
	resolution.Source = "resolved"
	if err = u.audit(ctx, tx, &resolution, "unknown"); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	u.release(agent, id)
	return t, nil
}

// Migration 005 pins the installation method. Each standard method identifies
// one OS, even after a restart. An empty legacy method is manual-only.
func updateOS(method string) string {
	platform, _, ok := strings.Cut(method, "-")
	if !ok || !agentinstall.SupportsUpdateCommand(agentinstall.Target{OS: platform}, method) {
		return ""
	}
	return platform
}

func (u *Updates) target(c *agentConn) (agentinstall.Target, bool) {
	h := c.updateInfo
	if h == nil || h.Update == nil || len(h.Update.BinarySha256) != 64 || len(h.Update.Commit) != 40 || h.Update.State != "available" ||
		h.Os == "" || h.Os != updateOS(h.InstallMethod) {
		return agentinstall.Target{}, false
	}
	target, action := u.installer.UpdateTarget(h.AgentVersion, h.Os, h.Arch)
	return target, action == agentinstall.Upgrade && target.OS == h.Os && target.Arch == h.Arch && len(target.BinarySHA256) == 64 && target.BinarySize > 0
}

func (t *UpdateTask) matchesPackage(a agentinstall.Target) bool {
	return a.OS != "" && a.OS == updateOS(t.method) && a.Arch == t.arch &&
		a.SHA256 == t.sha && a.BinarySHA256 == t.binarySHA && a.Size == t.Size && a.BinarySize == t.binarySize
}

func (t *UpdateTask) matchesPlatform(h *agentv1.AgentHello) bool {
	return h != nil && h.Update != nil && h.Os != "" && h.Os == updateOS(t.method) && h.InstallMethod == t.method && h.Arch == t.arch
}

func (t *UpdateTask) matchesSource(h *agentv1.AgentHello) bool {
	return t.matchesPlatform(h) && h.AgentVersion == t.From && h.Update.BinarySha256 == t.sourceSHA && h.Update.Commit == t.sourceCommit
}

func (u *Updates) Start(ctx context.Context, host, actor idgen.ID, agent, from, to, sha string) (*UpdateTask, error) {
	c, ok := u.hub.Conn(agent)
	if actor <= 0 || !ok || c.updateHost != int64(host) {
		return nil, enrollment.ErrAgentLifecycleConflict
	}
	target, ok := u.target(c)
	if !ok || c.updateInfo.AgentVersion != from || u.installer.Manifest().Version != to || target.SHA256 != sha {
		return nil, enrollment.ErrAgentLifecycleConflict
	}
	t, err := u.queue(ctx, c, target, actor)
	if err == nil && t != nil {
		u.wake()
	}
	return t, err
}

// Lock the host first to serialize a toggle, discovery and administrator
// promotion. The partial unique index also prevents cross-process duplicates.
func (u *Updates) queue(ctx context.Context, c *agentConn, target agentinstall.Target, actor idgen.ID) (*UpdateTask, error) {
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if actor != 0 {
		if err = lockAdmin(ctx, tx, actor); err != nil {
			return nil, err
		}
	}
	var enabled bool
	err = tx.QueryRowContext(ctx, `SELECT h.agent_auto_update FROM hosts h JOIN agents a ON h.id=a.host_id
 WHERE a.id=$1 AND h.id=$2 AND a.revoked_at IS NULL AND h.removed_at IS NULL FOR UPDATE OF h`, c.agentID, c.updateHost).Scan(&enabled)
	if err != nil {
		return nil, err
	}
	if actor == 0 && !enabled {
		return nil, nil
	}
	m := u.installer.Manifest()
	old, err := scanUpdate(tx.QueryRowContext(ctx, "SELECT "+taskColumns+" FROM agent_update_tasks WHERE agent_id=$1 ORDER BY created_at DESC LIMIT 1 FOR UPDATE", c.agentID))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if old != nil {
		same := old.matchesPackage(target) && old.To == m.Version && old.commit == m.Commit && old.matchesSource(c.updateInfo)
		if !old.terminal() {
			if !same {
				if !old.waiting() {
					return nil, enrollment.ErrAgentLifecycleConflict
				}
				if err = u.save(ctx, tx, old, "cancelled", "superseded"); err != nil {
					return nil, err
				}
			} else if actor != 0 && old.actor == 0 && old.waiting() {
				old.actor, old.Source, old.due = actor, "manual", time.Now()
				if err = u.save(ctx, tx, old, "queued", ""); err != nil {
					return nil, err
				}
				return old, tx.Commit()
			} else {
				return old, nil
			}
		} else if actor == 0 && same && old.Status != "cancelled" {
			return nil, nil
		}
	}
	h := c.updateInfo
	t := &UpdateTask{
		ID: uuid.NewString(), agent: c.agentID, host: idgen.ID(c.updateHost), actor: actor,
		From: h.AgentVersion, sourceCommit: h.Update.Commit, sourceSHA: h.Update.BinarySha256, method: h.InstallMethod,
		To: m.Version, commit: m.Commit, arch: target.Arch, sha: target.SHA256, binarySHA: target.BinarySHA256,
		Size: target.Size, binarySize: target.BinarySize, Source: "automatic", Status: "queued", due: time.Now().Add(15 * time.Minute),
	}
	if actor != 0 {
		t.Source = "manual"
		t.due = time.Now()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_update_tasks (id,host_id,agent_id,requested_by,from_version,to_version,target_commit,arch,sha256,binary_sha256,size_bytes,binary_size,status,due_at,source_commit,source_sha256,install_method)
 VALUES ($1,$2,$3,NULLIF($4::bigint,0),$5,$6,$7,$8,$9,$10,$11,$12,'queued',$13,$14,$15,$16)`, t.ID, t.host, t.agent, t.actor, t.From, t.To, t.commit, t.arch, t.sha, t.binarySHA, t.Size, t.binarySize, t.due, t.sourceCommit, t.sourceSHA, t.method)
	if err != nil {
		return nil, err
	}
	if err = u.audit(ctx, tx, t, "requested"); err != nil {
		return nil, err
	}
	return t, tx.Commit()
}
