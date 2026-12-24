package sshgate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/gateterm"
	"github.com/naluoxi/opscairn/proto/sshexec"
	"golang.org/x/crypto/ssh"
)

func sessionRequest(kind string, payload []byte) (gateterm.SessionRequest, bool) {
	var r gateterm.SessionRequest
	if kind == "shell" {
		r.Kind = "shell"
		return r, len(payload) == 0
	}
	var arg struct{ Value string }
	if len(payload) > sshexec.MaxCommandBytes+4 || ssh.Unmarshal(payload, &arg) != nil {
		return r, false
	}
	switch kind {
	case "exec":
		r.Kind, r.Command = "exec", arg.Value
	case "subsystem":
		if arg.Value == "sftp" {
			r.Kind = "sftp"
		}
	default:
		return r, false
	}
	return r, r.Valid()
}

// Non-interactive clients cannot use a route picker or receive a banner.
// Never log the command, file names, payloads or errors from a remote shell.
func (p *peer) runSession(ctx context.Context, ch ssh.Channel, requests <-chan *ssh.Request, request *ssh.Request, t *Target, r gateterm.SessionRequest) {
	kind := "exec"
	if r.Kind == "sftp" {
		kind = "sftp"
	}
	action := "ssh_gateway." + kind
	note := "stream=" + uuid.NewString()
	if err := p.auditOpen(action+".open", note); err != nil {
		if request.WantReply {
			_ = request.Reply(false, nil)
		}
		return
	}
	start := time.Now()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Observe client closure even while dialing upstream or waiting for a
	// command that consumes no stdin. SSH EOF alone must only close stdin.
	closed := make(chan struct{})
	ready := make(chan struct{})
	go func() {
		defer close(closed)
		defer cancel()
		for req := range requests {
			if req.WantReply {
				select {
				case <-ready:
					if req.Reply(false, nil) != nil {
						return
					}
				default:
					// An overlapping request cannot receive a reply out of order.
					return
				}
			}
		}
	}()
	defer func() {
		_ = ch.Close()
		select {
		case <-closed:
		case <-time.After(3 * time.Second):
			p.close("channel_timeout")
		}
	}()
	target := gateterm.Target{HostID: t.HostID, ConnectionID: t.ConnectionID, Binding: t.Binding}
	session, err := p.s.runtime.term.OpenSession(ctx, &p.User, target, r, p.checkIdentity)
	if err != nil {
		if errors.Is(err, agentapi.ErrSFTPUnsupported) {
			_, _ = io.WriteString(ch.Stderr(), "Upgrade the selected Agent to use SFTP.\n")
		}
		if errors.Is(err, agentapi.ErrSSHExecUnsupported) {
			_, _ = io.WriteString(ch.Stderr(), "Upgrade the selected Agent to run SSH commands.\n")
		}
		if request.WantReply {
			_ = request.Reply(false, nil)
		}
		p.record(action+".close", "failed", note+" reason=start_failed")
		return
	}
	defer session.Close()
	if request.WantReply && request.Reply(true, nil) != nil {
		p.record(action+".close", "unknown", note+" reason=client_closed")
		return
	}
	close(ready)
	p.touch()
	input := make(chan int64, 1)
	go func() {
		n, err := io.Copy(activityWriter{session, p}, ch)
		if err == nil {
			_ = session.CloseWrite()
		}
		input <- n
	}()
	out := &sessionOutput{w: activityWriter{ch, p}}
	stderr := &sessionOutput{w: activityWriter{ch.Stderr(), p}}
	code, err := session.CopyOutput(out, stderr)
	outcome := "succeeded"
	if err != nil {
		code, outcome = 255, "unknown"
	} else if code != 0 {
		outcome = "failed"
	}
	_ = session.Close()
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{code}))
	_ = ch.Close()
	// A program can exit while the local caller still holds stdin open.
	var received int64
	select {
	case received = <-input:
	case <-time.After(3 * time.Second):
		p.close("channel_timeout")
		received = <-input
	}
	p.record(action+".close", outcome, fmt.Sprintf("%s exit=%d bytes_to_client=%d bytes_from_client=%d duration_ms=%d", note, code, out.n+stderr.n, received, time.Since(start).Milliseconds()))
}

type sessionOutput struct {
	w io.Writer
	n int64
}

func (o *sessionOutput) Write(data []byte) (int, error) {
	n, err := o.w.Write(data)
	o.n += int64(n)
	return n, err
}
