package agentapi

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentinstall"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

func updateTLS(ctx context.Context, agent string) bool {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return false
	}
	tls, ok := p.AuthInfo.(credentials.TLSInfo)
	return ok && len(tls.State.VerifiedChains) > 0 && len(tls.State.PeerCertificates) > 0 && tls.State.PeerCertificates[0].Subject.CommonName == agent
}

func validUpdateIDs(r *agentv1.UpdateReport) bool {
	id, err := uuid.Parse(r.TaskId)
	return err == nil && id.String() == r.TaskId && r.Attempt != "" && len(r.Attempt) <= 64
}

func (s *Server) prepareUpdates(ctx context.Context, c *agentConn, a *enrollment.Agent, h *agentv1.AgentHello) {
	if s.hub.updates == nil || h.Update == nil || len(c.executionInstance) != 48 ||
		!slices.Contains(h.Capabilities, updateCapability) || !updateTLS(ctx, a.ID) {
		return
	}
	if h.Os != "linux" && h.Os != "darwin" && h.Os != "windows" {
		return
	}
	switch h.Update.State {
	case "available":
		if h.Os != updateOS(h.InstallMethod) {
			return
		}
	case "disabled", "incompatible":
	default:
		return
	}
	c.updateInfo = h
	c.updateHost = a.HostID
	if h.Update.Phase != "" && validUpdateIDs(h.Update) {
		c.draining = h.Update.TaskId
	}
}

func (u *Updates) send(c *agentConn, t *UpdateTask, action string) error {
	current, ok := u.hub.Conn(t.agent)
	if !ok || current != c {
		return status.Error(codes.Aborted, "update connection changed")
	}
	cmd := &agentv1.UpdateCommand{Action: action, TaskId: t.ID, Attempt: t.attempt, Instance: c.executionInstance,
		FromVersion: t.From, Version: t.To, Commit: t.commit, Os: updateOS(t.method), Arch: t.arch, Sha256: t.sha,
		BinarySha256: t.binarySHA, Size: t.Size, BinarySize: t.binarySize, ExpiresUnix: t.due.Unix(), Manual: t.actor != 0}
	return c.sendCtrl(&agentv1.ControlMessage{Payload: &agentv1.ControlMessage_Update{Update: cmd}})
}

var safeUpdateReason = regexp.MustCompile("^[a-z][a-z0-9_]{0,63}$")

func (u *Updates) report(parent context.Context, c *agentConn, r *agentv1.UpdateReport) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if !validUpdateIDs(r) {
		return status.Error(codes.InvalidArgument, "invalid update identifier")
	}
	current, ok := u.hub.Conn(c.agentID)
	if !ok || current != c {
		return status.Error(codes.Aborted, "stale update connection")
	}
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return status.Error(codes.Unavailable, "update storage unavailable")
	}
	defer tx.Rollback()
	t, err := scanUpdate(tx.QueryRowContext(ctx, "SELECT "+taskColumns+" FROM agent_update_tasks WHERE agent_id=$1 AND host_id=$2 AND id=$3 FOR UPDATE", c.agentID, c.updateHost, r.TaskId))
	if errors.Is(err, sql.ErrNoRows) {
		// Unknown requests never confer permission to switch. Clear an orphaned
		// terminal receipt after a database restore, never acknowledge a trial.
		t = &UpdateTask{agent: c.agentID, ID: r.TaskId, attempt: r.Attempt, Status: "cancelled"}
	} else if err != nil {
		return status.Error(codes.Unavailable, "update lookup failed")
	}
	action := ""
	if t.terminal() || r.Attempt != t.attempt || t.waiting() {
		action = "cancel"
		if r.Phase == "committed" || r.Phase == "rolled_back" || r.Phase == "failed" {
			action = "receipt"
		}
		t.attempt = r.Attempt
	} else {
		action, err = u.advance(ctx, tx, t, c, r)
		if err != nil {
			log.Printf("[agent-update] task %s phase %q: %v", t.ID, shortReason(r.Phase), err)
			return status.Error(codes.FailedPrecondition, "update transition rejected")
		}
	}
	if current, _ := u.hub.Conn(c.agentID); current != c {
		return status.Error(codes.Aborted, "update connection changed")
	}
	if err = tx.Commit(); err != nil {
		return status.Error(codes.Unavailable, "update commit unconfirmed")
	}
	if action != "" {
		err = u.send(c, t, action)
		if t.terminal() || t.waiting() {
			u.release(c.agentID, t.ID)
		}
	}
	return err
}

func shortReason(value string) string {
	if !safeUpdateReason.MatchString(value) {
		return "operation_failed"
	}
	return value
}

func (u *Updates) advance(ctx context.Context, tx *sql.Tx, t *UpdateTask, c *agentConn, r *agentv1.UpdateReport) (string, error) {
	h := c.updateInfo
	original := t.instance == c.executionInstance && t.matchesSource(h)
	target := t.matchesPlatform(h) && h.AgentVersion == t.To && h.Update.Commit == t.commit && h.Update.BinarySha256 == t.binarySHA &&
		c.executionInstance != t.instance && r.Commit == t.commit && r.BinarySha256 == t.binarySHA
	invalid := errors.New("unexpected phase or build")
	switch r.Phase {
	case "downloading":
		if !original || t.Status != "downloading" || r.Received > t.Size {
			return "", invalid
		}
		if r.Received-t.Received >= 1024*1024 {
			_, err := tx.ExecContext(ctx, "UPDATE agent_update_tasks SET received=$2,updated_at=now() WHERE id=$1", t.ID, r.Received)
			return "", err
		}
		return "", nil
	case "busy", "failed":
		if !t.matchesSource(h) {
			return "", invalid
		}
		if t.Status == "reconciling" && !t.commitPermitted && r.Phase == "failed" && (original || r.Reason == "download_interrupted") {
			return "receipt", u.save(ctx, tx, t, "failed", shortReason(r.Reason))
		}
		if t.Status == "applying" && original && t.actor == 0 && r.Reason == "active_sessions" {
			t.due = time.Now().Add(30 * time.Second)
			return "receipt", u.save(ctx, tx, t, "waiting_idle", "busy")
		}
		if t.Status == "downloading" {
			if r.Phase == "busy" || r.Reason == "active_sessions" {
				if t.actor == 0 {
					t.due = time.Now().Add(30 * time.Second)
					return "receipt", u.save(ctx, tx, t, "waiting_idle", "busy")
				}
				return "receipt", u.save(ctx, tx, t, "failed", "busy")
			}
			if r.Reason == "download_interrupted" && t.retries < 2 && t.actor == 0 {
				t.retries++
				t.due = time.Now().Add(time.Minute * time.Duration(t.retries))
				return "receipt", u.save(ctx, tx, t, "queued", r.Reason)
			}
		} else if r.Phase != "failed" || t.Status != "applying" || (!original && r.Reason != "download_interrupted") {
			return "", invalid
		}
		return "receipt", u.save(ctx, tx, t, "failed", shortReason(r.Reason))
	case "staged":
		if original && t.Status == "reconciling" && !t.commitPermitted {
			return "cancel", u.save(ctx, tx, t, "failed", "update_timeout")
		}
		if !original || (t.Status != "downloading" && t.Status != "applying") {
			return "", invalid
		}
		reason, err := u.denial(ctx, tx, t)
		if err != nil {
			return "", err
		}
		if reason == "" && time.Now().After(t.due) {
			reason = "update_timeout"
		}
		if reason != "" {
			return "cancel", u.save(ctx, tx, t, "cancelled", reason)
		}
		if t.Status == "applying" {
			return "apply", nil
		}
		t.Received = t.Size
		t.due = time.Now().Add(2 * time.Minute)
		return "apply", u.save(ctx, tx, t, "applying", "")
	case "trial":
		if !target || (t.Status != "applying" && t.Status != "committing") {
			return "cancel", nil
		}
		reason, err := u.denial(ctx, tx, t)
		if err != nil {
			return "", err
		}
		if reason == "" && (time.Now().After(t.due) || h.Update.State != "available") {
			reason = "trial_failed"
		}
		if reason != "" {
			return "cancel", u.save(ctx, tx, t, "reconciling", reason)
		}
		if t.Status == "committing" {
			return "commit", nil
		}
		return "commit", u.save(ctx, tx, t, "committing", "")
	case "committed":
		if !target || !t.commitPermitted || (t.Status != "committing" && t.Status != "reconciling") {
			return "", invalid
		}
		result, err := tx.ExecContext(ctx, `UPDATE agents SET agent_version=$2,agent_os=$3,agent_arch=$4,agent_install_method=$5,agent_hello_at=now() WHERE id=$1 AND revoked_at IS NULL AND host_id=$6`, t.agent, t.To, h.Os, t.arch, t.method, t.host)
		if err != nil {
			return "", err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return "", invalid
		}
		return "receipt", u.save(ctx, tx, t, "succeeded", "")
	case "rolled_back":
		if !t.matchesSource(h) || t.Status == "downloading" {
			return "", invalid
		}
		return "receipt", u.save(ctx, tx, t, "rolled_back", shortReason(r.Reason))
	}
	return "", invalid
}

func (s *Server) FetchAgentUpdate(req *agentv1.UpdateFetch, stream agentv1.AgentChannel_FetchAgentUpdateServer) error {
	ctx := stream.Context()
	a := agentFromContext(ctx)
	u := s.hub.updates
	denied := status.Error(codes.PermissionDenied, "no active update")
	if a == nil || u == nil || !updateTLS(ctx, a.ID) {
		return denied
	}
	c, ok := s.hub.Conn(a.ID)
	if !ok || c.updateInfo == nil || req.Instance != c.executionInstance {
		return denied
	}
	t, err := scanUpdate(u.db.QueryRowContext(ctx, "SELECT "+taskColumns+` FROM agent_update_tasks
 WHERE id=$1 AND agent_id=$2 AND host_id=$3 AND attempt=$4 AND instance=$5 AND status='downloading' AND due_at>now()`, req.TaskId, a.ID, a.HostID, req.Attempt, req.Instance))
	if err != nil {
		return denied
	}
	target, ok := u.target(c)
	m := u.installer.Manifest()
	if !ok || !t.matchesSource(c.updateInfo) || !t.matchesPackage(target) || t.commit != m.Commit || t.To != m.Version {
		return denied
	}
	if !c.fetching.CompareAndSwap(false, true) {
		return status.Error(codes.AlreadyExists, "archive transfer in progress")
	}
	defer c.fetching.Store(false)
	file, opened, err := u.installer.OpenArtifact(target.Filename)
	if errors.Is(err, agentinstall.ErrUnavailable) {
		return status.Error(codes.DataLoss, "archive verification failed")
	}
	if err != nil {
		return status.Error(codes.Unavailable, "archive unavailable")
	}
	defer file.Close()
	if !t.matchesPackage(opened) {
		return status.Error(codes.DataLoss, "archive does not match update task")
	}
	for offset := int64(0); offset < t.Size; {
		if current, _ := s.hub.Conn(a.ID); current != c || time.Now().After(t.due) {
			return denied
		}
		chunk := make([]byte, min(256<<10, t.Size-offset))
		if _, err = io.ReadFull(file, chunk); err != nil {
			return status.Error(codes.DataLoss, "short archive")
		}
		if err = stream.Send(&agentv1.UpdateChunk{Offset: offset, Data: chunk}); err != nil {
			return err
		}
		offset += int64(len(chunk))
	}
	return nil
}
