package main

import (
	"context"
	"os"
	"path/filepath"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

// All mutations of the updater live on the Connect receive loop. A failed
// transport can discard download progress, but never replay an apply permit.
func (u *linuxUpdater) blocked() bool {
	if u.record == nil {
		return false
	}
	switch u.record.Phase {
	case "downloading", "staged", "trial", "committing":
		return true
	default:
		return false
	}
}

func (u *linuxUpdater) awaitingReceipt() bool {
	return u.record != nil && u.record.Phase == "committed"
}

func (u *linuxUpdater) hello() *agentv1.UpdateReport {
	report := u.report()
	report.State = u.state()
	return report
}

func (u *linuxUpdater) report() *agentv1.UpdateReport {
	u.seq++
	report := &agentv1.UpdateReport{Commit: buildCommit, BinarySha256: u.digest, Sequence: u.seq}
	if u.record != nil {
		report.TaskId = u.record.Target.TaskId
		report.Attempt = u.record.Target.Attempt
		report.Phase = u.record.Phase
		report.Reason = u.record.Reason
		report.Received = u.received
	}
	return report
}

func (u *linuxUpdater) fail(reason string) {
	u.record.Phase, u.record.Reason = "failed", reason
	if u.persist() != nil {
		u.invalid = true
	}
	u.release()
}

func (u *linuxUpdater) disconnected() {
	if u.record != nil && u.record.Phase == "downloading" {
		u.fail("download_interrupted")
	}
}

// The new instance receives a fresh permit, but its build and the actor's
// choice to interrupt active work must still match the accepted offer.
func sameUpdateTarget(a, b *agentv1.UpdateCommand) bool {
	return a.FromVersion == b.FromVersion && a.Version == b.Version && a.Commit == b.Commit &&
		a.Os == b.Os && a.Arch == b.Arch && a.Sha256 == b.Sha256 && a.Size == b.Size &&
		a.BinarySha256 == b.BinarySha256 && a.BinarySize == b.BinarySize && a.Manual == b.Manual
}

func (u *linuxUpdater) command(ctx context.Context, cmd *agentv1.UpdateCommand, s *updateSession) {
	if cmd == nil || cmd.TaskId == "" || cmd.Attempt == "" || cmd.Instance != s.instance || s.instance == "" || ctx.Err() != nil {
		return
	}
	if u.record != nil && (cmd.TaskId != u.record.Target.TaskId || cmd.Attempt != u.record.Target.Attempt) {
		return
	}
	if cmd.Action == "receipt" || cmd.Action == "cancel" {
		if u.record == nil {
			return
		}
		if u.blocked() {
			if cmd.Action != "cancel" {
				return
			}
			if u.record.Phase == "trial" {
				os.Exit(1)
			}
		}
		u.cleanupRecovered()
		u.release()
		if err := os.Remove(u.journal); err != nil && !os.IsNotExist(err) {
			u.invalid = true
		}
		if syncDirectory(filepath.Dir(u.journal)) != nil {
			u.invalid = true
		}
		u.record = nil
		return
	}
	if cmd.ExpiresUnix <= time.Now().Unix() || u.record != nil && !sameUpdateTarget(cmd, u.record.Target) {
		return
	}
	switch cmd.Action {
	case "offer":
		if u.record == nil {
			u.offer(ctx, cmd, s)
			return
		}
	case "apply":
		if u.record == nil || u.record.Phase != "staged" {
			return
		}
		u.apply(ctx, cmd, s)
	case "commit":
		if u.record == nil || u.record.Phase != "trial" {
			return
		}
		u.commit(ctx, cmd)
	default:
		return
	}
	s.send(ctx, u.report())
}

func (u *linuxUpdater) offer(ctx context.Context, cmd *agentv1.UpdateCommand, s *updateSession) {
	reject := func(phase, reason string) {
		report := u.report()
		report.TaskId, report.Attempt = cmd.TaskId, cmd.Attempt
		report.Phase, report.Reason = phase, reason
		s.send(ctx, report)
	}
	if status := u.state(); status != "available" {
		reject("failed", status)
		return
	}
	if !validTarget(cmd) || cmd.BinarySha256 == u.digest {
		reject("failed", "invalid_target")
		return
	}
	if !cmd.Manual && s.busy() {
		reject("busy", "active_sessions")
		return
	}
	lock, err := updateLock(updateLockPath(), 0)
	if err != nil {
		reject("busy", "install_in_progress")
		return
	}
	u.lock = lock
	if _, err := os.Lstat(u.journal); !os.IsNotExist(err) || !u.ready() {
		u.release()
		reject("failed", "update_unresolved")
		return
	}
	os.Remove(u.candidate)
	u.record = &updateRecord{Revision: 1, AgentID: u.agentID, Method: installMethod, OldDigest: u.digest, Target: cmd, Phase: "downloading"}
	u.received = 0
	if err := u.persist(); err != nil {
		u.fail("storage_failed")
		s.send(ctx, u.report())
		return
	}
	s.send(ctx, u.report())
	job, cancel := context.WithDeadline(ctx, time.Unix(cmd.ExpiresUnix, 0))
	u.downloadCancel = cancel
	done := make(chan struct{})
	u.downloadDone = done
	go func() {
		defer close(done)
		reason := downloadUpdate(job, s.client, cmd, u.candidate, func(n int64) {
			select {
			case s.downloads <- downloadEvent{target: cmd, received: n}:
			default:
			}
		})
		select {
		case s.downloads <- downloadEvent{target: cmd, done: true, reason: reason}:
		case <-job.Done():
		}
	}()
}

func (u *linuxUpdater) advance(ctx context.Context, s *updateSession, event *downloadEvent) {
	if u.record == nil {
		if installMethod != "" && !u.invalid && time.Now().After(u.cleanupAt) {
			u.cleanupAt = time.Now().Add(time.Hour)
			u.expireBackup()
		}
		return
	}
	if event == nil {
		if (u.record.Phase == "staged" || u.record.Phase == "downloading") && time.Now().Unix() >= u.record.Target.ExpiresUnix {
			u.fail("download_interrupted")
			s.send(ctx, u.report())
		}
		return
	}
	if u.record.Phase != "downloading" || u.record.Target != event.target {
		return
	}
	if !event.done {
		u.received = event.received
	} else if event.reason != "" {
		u.fail(event.reason)
	} else {
		u.received = event.target.Size
		u.record.Phase = "staged"
		if err := u.persist(); err != nil {
			u.fail("storage_failed")
		}
	}
	s.send(ctx, u.report())
}

func (u *linuxUpdater) apply(ctx context.Context, cmd *agentv1.UpdateCommand, s *updateSession) {
	target := u.record.Target
	if target.Instance != s.instance || !target.Manual && s.busy() {
		u.fail("active_sessions")
		return
	}
	u.holdRenewal()
	if !u.ready() || checkUpdateIdentity(u.options.statePath, u.agentID) != nil {
		u.fail("installation_changed")
		return
	}
	digest, err := fileDigest(u.candidate)
	if err != nil || digest != target.BinarySha256 || !rootManaged(u.candidate, false) {
		u.fail("checksum_mismatch")
		return
	}
	if u.backup() != nil {
		u.fail("backup_failed")
		return
	}
	if ctx.Err() != nil || cmd.ExpiresUnix <= time.Now().Unix() {
		u.fail("permit_expired")
		return
	}
	u.record.Phase = "trial"
	if err := u.persist(); err != nil {
		u.fail("storage_failed")
		return
	}
	if target.Manual {
		s.interrupt()
	}
	if cmd.ExpiresUnix <= time.Now().Unix() {
		u.fail("permit_expired")
		return
	}
	if err := u.switchProgram(); err != nil {
		u.fail("switch_failed")
	}
}

func (u *linuxUpdater) commit(ctx context.Context, cmd *agentv1.UpdateCommand) {
	if !u.ready() || u.guard == nil || !guardAlive(u.guard) {
		os.Exit(1)
	}
	candidate, err := os.Stat(u.candidate)
	running, runErr := os.Stat("/proc/self/exe")
	if err != nil || runErr != nil || !os.SameFile(candidate, running) || !rootManaged(u.candidate, false) {
		os.Exit(1)
	}
	if digest, err := fileDigest(u.live); err != nil || digest != u.record.OldDigest {
		os.Exit(1)
	}
	u.record.Phase = "committing"
	if err := u.persist(); err != nil {
		os.Exit(1)
	}
	if ctx.Err() != nil || cmd.ExpiresUnix <= time.Now().Unix() || !guardAlive(u.guard) {
		os.Exit(1)
	}
	if err := os.Rename(u.candidate, u.live); err != nil {
		os.Exit(1)
	}
	// Once rename succeeds, never claim a rollback. Restart from the
	// installed path and reconcile the digest if durability is uncertain.
	if syncDirectory(filepath.Dir(u.live)) != nil {
		os.Exit(1)
	}
	u.touchBackup()
	u.record.Phase = "committed"
	if err := u.persist(); err != nil {
		os.Exit(1)
	}
	u.releaseGuard()
	u.release()
}
