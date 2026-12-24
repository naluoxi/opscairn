package gateterm

import (
	"context"
	"io"
	"sync"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/proto/sshexec"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

// Session is a non-PTY SSH channel. CopyOutput drains stdout and stderr
// through the final exit status, independently of EOF on stdin.
type Session interface {
	io.WriteCloser
	CloseWrite() error
	CopyOutput(stdout, stderr io.Writer) (uint32, error)
}

type SessionRequest struct {
	Kind    string
	Command string
}

func (r SessionRequest) Valid() bool {
	switch r.Kind {
	case "shell", "sftp":
		return r.Command == ""
	case "exec":
		return sshexec.ValidCommand(r.Command)
	default:
		return false
	}
}

// OpenSession establishes the upstream transport without sending the
// command. begin revalidates both the caller and the selected route after
// the handshake. A failed or uncertain start must never be retried.
func (s *Service) OpenSession(ctx context.Context, actor *auth.User, target Target, req SessionRequest, validate func(context.Context) error) (Session, error) {
	if !req.Valid() {
		return nil, authz.ErrDenied
	}
	var remote Session
	var start func() error
	session, release, err := s.begin(ctx, actor, target, validate, func(ctx context.Context) error {
		if target.ConnectionID != 0 {
			if s.saved == nil {
				return authz.ErrDenied
			}
			upstream, err := s.saved.OpenBoundSession(ctx, actor, target.HostID, target.ConnectionID, target.Binding, validate)
			if err != nil {
				return err
			}
			remote = upstream
			switch req.Kind {
			case "sftp":
				start = upstream.StartSFTP
			case "shell":
				start = upstream.StartShell
			case "exec":
				start = func() error { return upstream.Start(req.Command) }
			}
			return nil
		}
		if s.hub == nil {
			return authz.ErrDenied
		}
		if req.Kind == "sftp" {
			conn, err := s.hub.OpenSFTP(ctx, target.Binding)
			if err != nil {
				return err
			}
			remote = agentFiles{conn}
			return nil
		}
		x, err := s.hub.OpenSSHExec(ctx, target.Binding)
		if err != nil {
			return err
		}
		remote = x
		if req.Kind == "shell" {
			start = x.StartShell
		} else {
			start = func() error { return x.Start(req.Command) }
		}
		return nil
	})
	if err != nil {
		if remote != nil {
			remote.Close()
		}
		return nil, err
	}
	stream := &leasedSession{Session: remote, release: release}
	context.AfterFunc(session, func() { stream.Close() })
	if start != nil {
		if err := start(); err != nil {
			stream.Close()
			return nil, err
		}
	}
	return stream, nil
}

type leasedSession struct {
	Session
	release func()
	once    sync.Once
	err     error
}

func (s *leasedSession) Close() error {
	s.once.Do(func() {
		s.release()
		s.err = s.Session.Close()
	})
	return s.err
}

type agentFiles struct{ *tcpstream.Conn }

func (f agentFiles) CopyOutput(stdout, _ io.Writer) (uint32, error) {
	_, err := io.Copy(stdout, f.Conn)
	return 0, err
}
