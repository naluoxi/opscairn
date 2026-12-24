package sshaccess

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/sshexec"
	"golang.org/x/crypto/ssh"
)

// BoundSession carries one non-PTY request on one pinned SSH connection.
// It never exposes the upstream client, arbitrary requests or credentials.
type BoundSession struct {
	client   *ssh.Client
	ch       ssh.Channel
	requests <-chan *ssh.Request
}

func (s *Service) OpenBoundSession(ctx context.Context, actor *auth.User, host, id idgen.ID, binding string, check func(context.Context) error) (*BoundSession, error) {
	client, err := s.boundClient(ctx, actor, host, id, binding, "ssh.session", check)
	if err != nil {
		return nil, err
	}
	timer := time.AfterFunc(connectTimeout, func() { client.Close() })
	ch, requests, err := client.OpenChannel("session", nil)
	if !timer.Stop() || err != nil {
		client.Close()
		if err == nil {
			err = context.DeadlineExceeded
		}
		return nil, err
	}
	return &BoundSession{client: client, ch: ch, requests: requests}, nil
}

// StartSFTP forwards only the named subsystem. No shell fallback is permitted.
func (s *BoundSession) StartSFTP() error {
	return s.start("subsystem", ssh.Marshal(struct{ Subsystem string }{"sftp"}))
}

func (s *BoundSession) StartShell() error {
	return s.start("shell", nil)
}

func (s *BoundSession) Start(command string) error {
	if !sshexec.ValidCommand(command) {
		return ErrInvalid
	}
	return s.start("exec", ssh.Marshal(struct{ Command string }{command}))
}

func (s *BoundSession) start(kind string, payload []byte) error {
	timer := time.AfterFunc(connectTimeout, func() { s.Close() })
	ok, err := s.ch.SendRequest(kind, true, payload)
	if !timer.Stop() {
		return context.DeadlineExceeded
	}
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("SSH session request rejected")
	}
	return nil
}

func (s *BoundSession) Write(p []byte) (int, error) { return s.ch.Write(p) }
func (s *BoundSession) CloseWrite() error           { return s.ch.CloseWrite() }
func (s *BoundSession) Close() error                { return s.client.Close() }

// Read both streams concurrently: stdout and stderr share the SSH receive
// window. Drain queued data even when the exit notification arrives first.
func (s *BoundSession) CopyOutput(stdout, stderr io.Writer) (uint32, error) {
	var wg sync.WaitGroup
	var outErr, errErr error
	pump := func(dst io.Writer, src io.Reader) error {
		_, err := io.Copy(dst, src)
		if err != nil {
			s.Close()
		}
		return err
	}
	wg.Go(func() { outErr = pump(stdout, s.ch) })
	wg.Go(func() { errErr = pump(stderr, s.ch.Stderr()) })
	var result struct{ Code uint32 }
	var gotStatus bool
	var statusErr error
	for req := range s.requests {
		switch req.Type {
		case "exit-status":
			if gotStatus || ssh.Unmarshal(req.Payload, &result) != nil {
				statusErr = errors.New("invalid SSH exit status")
			}
			gotStatus = true
		case "exit-signal":
			statusErr = errors.New("SSH session terminated by signal")
		default:
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}
	wg.Wait()
	if err := errors.Join(outErr, errErr, statusErr); err != nil {
		return 0, err
	}
	if !gotStatus {
		return 0, io.ErrUnexpectedEOF
	}
	return result.Code, nil
}
