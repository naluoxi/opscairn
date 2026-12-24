package main

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"sync"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/sshexec"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

// This stream belongs to the SSH channel. It never enters the resumable
// execution manager, a PTY or a command receipt cache.
func runSSHExec(parent context.Context, client agentv1.AgentChannelClient, ticket *agentv1.FileOpen) {
	if !ticket.GetSshExec() || ticket.GetNativeOperations() || ticket.GetSessionId() == "" || ticket.GetToken() == "" {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stream, err := client.Execution(ctx)
	if err != nil {
		return
	}
	if err := stream.Send(&agentv1.TunnelFrame{SessionId: ticket.SessionId, Token: ticket.Token, Opened: true, SshExec: true}); err != nil {
		return
	}
	conn := tcpstream.New(ctx, cancel, stream)
	defer conn.Close()
	// An admitted but unused ticket must not hold a slot indefinitely.
	if conn.SetReadDeadline(time.Now().Add(15*time.Second)) != nil {
		return
	}
	kind, data, err := sshexec.Read(conn)
	if err != nil || !(kind == sshexec.StartShell || kind == sshexec.Start && sshexec.ValidCommand(string(data))) {
		return
	}
	if conn.SetReadDeadline(time.Time{}) != nil || ctx.Err() != nil {
		return
	}
	process, err := startSSHExec(string(data))
	clear(data)
	if err != nil {
		return
	}
	process.run(ctx, conn)
}

type sshChild struct {
	wait func() (uint32, error)
	kill func()
}

type sshExecProcess struct {
	sshChild
	stdin, stdout, stderr *os.File
}

// Own both ends of each OS pipe explicitly. Waiting for the process must not
// close the output readers before the last bytes have reached the SSH client.
func startSSHExec(command string) (*sshExecProcess, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var child, parent [3]*os.File
	for i := range child {
		r, w, err := os.Pipe()
		if err != nil {
			for _, f := range parent[:i] {
				f.Close()
			}
			return nil, err
		}
		if i == 0 {
			child[i], parent[i] = r, w
		} else {
			child[i], parent[i] = w, r
		}
		defer child[i].Close()
	}
	p := &sshExecProcess{stdin: parent[0], stdout: parent[1], stderr: parent[2]}
	p.sshChild, err = launchSSHExec(home, command, child)
	if err != nil {
		p.closePipes()
		return nil, err
	}
	p.kill = sync.OnceFunc(p.kill)
	return p, nil
}

func (p *sshExecProcess) closePipes() {
	p.stdin.Close()
	p.stdout.Close()
	p.stderr.Close()
}

type sshExecSender struct {
	conn *tcpstream.Conn
	mu   sync.Mutex
}

func (s *sshExecSender) send(kind sshexec.Kind, data []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sshexec.Write(s.conn, kind, data) != nil {
		s.conn.Close()
		return false
	}
	return true
}

func (p *sshExecProcess) run(ctx context.Context, conn *tcpstream.Conn) {
	defer p.closePipes()
	stop := context.AfterFunc(ctx, func() {
		p.kill()
		p.closePipes()
	})
	defer stop()
	s := &sshExecSender{conn: conn}
	if !s.send(sshexec.Started, nil) {
		p.kill()
		_, _ = p.wait()
		return
	}

	input := make(chan []byte, sshexec.InputWindow)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		readSSHExecInput(conn, input)
	}()
	defer func() {
		conn.Close()
		<-readerDone
	}()

	feeding, stopInput := context.WithCancel(ctx)
	var pumps sync.WaitGroup
	pumps.Go(func() { s.feed(feeding, input, p.stdin) })
	pumps.Go(func() { s.output(sshexec.Stdout, p.stdout) })
	pumps.Go(func() { s.output(sshexec.Stderr, p.stderr) })
	status, err := p.wait()
	// A child left in the group/job can otherwise retain the pipe handles.
	p.kill()
	stopInput()
	pumps.Wait()
	if err != nil || ctx.Err() != nil {
		return
	}
	if s.send(sshexec.Exit, binary.BigEndian.AppendUint32(nil, status)) {
		// Local write completion does not prove the peer received Exit.
		// The Panel closes the RPC after consuming the final status.
		<-conn.Done()
	}
}

// Keep receiving even after stdin EOF. Cancellation must be observable while
// a child blocks on its own pipes. A sender exceeding its credit is invalid.
func readSSHExecInput(conn *tcpstream.Conn, input chan []byte) {
	defer conn.Close()
	for {
		kind, data, err := sshexec.Read(conn)
		if err != nil || input == nil {
			return
		}
		switch kind {
		case sshexec.InputEOF:
			close(input)
			input = nil
		case sshexec.Stdin:
			select {
			case input <- data:
			default:
				return
			}
		default:
			return
		}
	}
}

func (s *sshExecSender) feed(ctx context.Context, input <-chan []byte, stdin *os.File) {
	defer stdin.Close()
	for {
		select {
		case data, ok := <-input:
			if !ok {
				return
			}
			// A child can close stdin early and still return output and status.
			if _, err := stdin.Write(data); err != nil || !s.send(sshexec.Consumed, nil) {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

func (s *sshExecSender) output(kind sshexec.Kind, r *os.File) {
	buf := make([]byte, sshexec.ChunkSize)
	for {
		n, err := r.Read(buf)
		if n > 0 && !s.send(kind, buf[:n]) {
			return
		}
		if err != nil {
			if err != io.EOF {
				s.conn.Close()
			}
			return
		}
	}
}
