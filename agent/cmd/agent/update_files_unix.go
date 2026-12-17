//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"golang.org/x/sys/unix"
)

type platformUpdate struct{}

func (u *serviceUpdater) reconcile() error {
	r := u.record
	switch u.digest {
	case r.OldDigest:
		switch r.Phase {
		case "trial", "committing":
			r.Phase, r.Reason = "rolled_back", "trial_interrupted"
		case "staged", "downloading":
			r.Phase, r.Reason = "failed", "download_interrupted"
		case "rolled_back", "failed":
			return nil
		default:
			return errors.New("unexpected previous binary")
		}
	case r.Target.BinarySha256:
		if version != r.Target.Version || buildCommit != r.Target.Commit ||
			(r.Phase != "committing" && r.Phase != "committed") {
			return errors.New("unconfirmed update")
		}
		if r.Phase == "committing" {
			u.touchBackup()
		}
		r.Phase, r.Reason = "committed", ""
	default:
		return errors.New("unrecognized binary")
	}
	return u.persist()
}

func (u *serviceUpdater) commit(ctx context.Context, cmd *agentv1.UpdateCommand) {
	if !u.ready() || u.guard == nil || !guardAlive(u.guard) {
		os.Exit(1)
	}
	candidate, err := os.Stat(u.candidate)
	running, runErr := os.Stat(runningExecutable())
	if err != nil || runErr != nil || !os.SameFile(candidate, running) || !u.validCandidate() {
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
	u.installCandidate()
}

func (u *serviceUpdater) installCandidate() {
	if err := os.Rename(u.candidate, u.commitPath()); err != nil {
		os.Exit(1)
	}
	// Once rename succeeds, never claim a rollback. Restart from the
	// installed path and reconcile the digest if durability is uncertain.
	if syncDirectory(filepath.Dir(u.commitPath())) != nil {
		os.Exit(1)
	}
	u.live = u.commitPath()
	u.touchBackup()
	u.record.Phase = "committed"
	if err := u.persist(); err != nil {
		os.Exit(1)
	}
	u.releaseGuard()
	u.release()
	if runtime.GOOS == "darwin" {
		// Darwin caches the executable path at startup. Re-enter through the
		// committed path before any helper can use the old candidate name.
		// The next hello reports the durable commit, even if launchd restarts us.
		unix.Exec(u.live, os.Args, os.Environ())
		os.Exit(1)
	}
}

func (u *serviceUpdater) touchBackup() {
	// A hard link inherits the original installation time. Retain the old
	// version for a full observation window starting at the actual commit.
	if ownedUpdateFile(u.previous) {
		now := time.Now()
		_ = os.Chtimes(u.previous, now, now)
	}
}

func (u *serviceUpdater) backup() error {
	tmp, err := os.CreateTemp(filepath.Dir(u.previous), ".opscairn-backup-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	tmp.Close()
	if err = os.Remove(name); err != nil {
		return err
	}
	defer os.Remove(name)
	if err = linkBackup(u.live, name); err != nil {
		if err = copyAgentBinary(u.live, name); err != nil {
			return err
		}
		if err = os.Chmod(name, 0755); err != nil {
			return err
		}
	}
	if digest, err := fileDigest(name); err != nil || digest != u.digest {
		return errors.New("backup checksum mismatch")
	}
	return replaceIdentityFile(name, u.previous)
}

func copyAgentBinary(source, dest string) error {
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err = io.Copy(out, src); err != nil {
		return err
	}
	return out.Sync()
}

// A crash drops the installer lock. Reacquire it before cleaning a
// rejected candidate so a concurrent manual installation wins.
func (u *serviceUpdater) cleanupRecovered() {
	if u.lock != nil || (u.record.Phase != "rolled_back" && u.record.Phase != "failed") ||
		!u.validCandidate() {
		return
	}
	lock, err := u.lockUpdate()
	if err != nil {
		return
	}
	defer lock.Close()
	u.removeTrialMarker()
	os.Remove(u.candidate)
}

func (u *serviceUpdater) expireBackup() {
	if !ownedUpdateFile(u.previous) {
		return
	}
	lock, err := u.lockUpdate()
	if err != nil {
		return
	}
	defer lock.Close()
	if _, err := os.Lstat(u.journal); !os.IsNotExist(err) {
		return
	}
	info, err := os.Lstat(u.previous)
	if err == nil && time.Since(info.ModTime()) >= 24*time.Hour {
		os.Remove(u.previous)
	}
}
