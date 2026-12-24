package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/sshexec"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

type sshExecServer struct {
	agentv1.UnimplementedAgentChannelServer
	accepted chan *tcpstream.Conn
}

func (s *sshExecServer) Execution(stream agentv1.AgentChannel_ExecutionServer) error {
	first, err := stream.Recv()
	if err != nil || !first.GetOpened() || !first.GetSshExec() || first.GetSessionId() != "session" || first.GetToken() != "test" {
		return sshexec.ErrProtocol
	}
	ctx, cancel := context.WithCancel(stream.Context())
	conn := tcpstream.New(ctx, cancel, stream)
	defer conn.Close()
	s.accepted <- conn
	<-conn.Done()
	return nil
}

func sshExecFixture(t *testing.T) (*tcpstream.Conn, <-chan struct{}) {
	t.Helper()
	server := &sshExecServer{accepted: make(chan *tcpstream.Conn, 1)}
	client := tunnelTestClient(t, server)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSSHExec(ctx, client, &agentv1.FileOpen{SessionId: "session", Token: "test", SshExec: true})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("Agent did not terminate the SSH command")
		}
	})
	select {
	case conn := <-server.accepted:
		t.Cleanup(func() { conn.Close() })
		deadline, _ := ctx.Deadline()
		conn.SetDeadline(deadline)
		return conn, done
	case <-ctx.Done():
		t.Fatal("Agent did not open the exec stream")
	}
	return nil, nil
}

// Run this same binary as a child to test real pipe and process-tree behavior
// without depending on the local PowerShell version or external utilities.
func TestSSHExecWorker(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	switch os.Args[len(os.Args)-1] {
	case "binary":
		input, err := io.ReadAll(os.Stdin)
		if err != nil {
			os.Exit(90)
		}
		if _, err := os.Stderr.Write([]byte{0xff, 0, 1, 13, 10}); err != nil {
			os.Exit(91)
		}
		if _, err := os.Stdout.Write(input); err != nil {
			os.Exit(92)
		}
		os.Exit(37)
	case "drain":
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			os.Exit(96)
		}
		fallthrough
	case "hold":
		child := exec.Command(os.Args[0], "-test.run=TestSSHExecWorker", "--", "listen")
		child.Stdout = os.Stdout
		_ = child.Run()
		os.Exit(93)
	case "listen":
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			os.Exit(94)
		}
		io.WriteString(os.Stdout, l.Addr().String()+"\n")
		time.Sleep(25 * time.Second)
		l.Close()
		os.Exit(95)
	}
}

func startSSHExecWorker(t *testing.T, conn *tcpstream.Conn, mode string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := "'" + strings.ReplaceAll(exe, "'", "'\\''") + "'"
	if runtime.GOOS == "windows" {
		command = `"` + exe + `"`
	}
	command += " -test.run=TestSSHExecWorker -- " + mode
	if err := sshexec.Write(conn, sshexec.Start, []byte(command)); err != nil {
		t.Fatal(err)
	}
	if kind, _, err := sshexec.Read(conn); err != nil || kind != sshexec.Started {
		t.Fatalf("missing start acknowledgement: %v", err)
	}
}

func TestSSHExecBinaryPipes(t *testing.T) {
	conn, _ := sshExecFixture(t)
	startSSHExecWorker(t, conn, "binary")
	input := bytes.Repeat([]byte{0x00, 0x03, 0x04, 0x0d, 0x0a, 0xff}, 95000)
	for rest := input; len(rest) > 0; {
		n := min(len(rest), sshexec.ChunkSize)
		if err := sshexec.Write(conn, sshexec.Stdin, rest[:n]); err != nil {
			t.Fatal(err)
		}
		rest = rest[n:]
		if kind, _, err := sshexec.Read(conn); err != nil || kind != sshexec.Consumed {
			t.Fatalf("missing input acknowledgement: %v", err)
		}
	}
	if err := sshexec.Write(conn, sshexec.InputEOF, nil); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	for {
		kind, data, err := sshexec.Read(conn)
		if err != nil {
			t.Fatal(err)
		}
		switch kind {
		case sshexec.Stdout:
			stdout.Write(data)
		case sshexec.Stderr:
			stderr.Write(data)
		case sshexec.Exit:
			if binary.BigEndian.Uint32(data) != 37 || !bytes.Equal(stdout.Bytes(), input) || !bytes.Equal(stderr.Bytes(), []byte{0xff, 0, 1, 13, 10}) {
				t.Fatalf("unexpected outputs or exit: stdout=%d stderr=%d status=%d", stdout.Len(), stderr.Len(), binary.BigEndian.Uint32(data))
			}
			return
		default:
			t.Fatalf("unexpected output type %d", kind)
		}
	}
}

func TestSSHExecDoesNotRequireInputEOF(t *testing.T) {
	conn, _ := sshExecFixture(t)
	command := "exit 23"
	if runtime.GOOS == "windows" {
		command = "exit /b 23"
	}
	if err := sshexec.Write(conn, sshexec.Start, []byte(command)); err != nil {
		t.Fatal(err)
	}
	if kind, _, err := sshexec.Read(conn); err != nil || kind != sshexec.Started {
		t.Fatalf("missing start acknowledgement: %v", err)
	}
	if kind, data, err := sshexec.Read(conn); err != nil || kind != sshexec.Exit || binary.BigEndian.Uint32(data) != 23 {
		t.Fatalf("missing exit status: %v", err)
	}
}

func TestSSHExecInvalidFirstFrame(t *testing.T) {
	for _, kind := range []sshexec.Kind{sshexec.Stdin, sshexec.Start} {
		conn, done := sshExecFixture(t)
		if err := sshexec.Write(conn, kind, []byte{0}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := sshexec.Read(conn); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatal("invalid command did not terminate the stream")
		}
		<-done
	}
}

func TestSSHExecCancelsProcessTree(t *testing.T) {
	for _, mode := range []string{"blocked_stdin", "after_eof", "duplicate_start"} {
		t.Run(mode, func(t *testing.T) {
			conn, done := sshExecFixture(t)
			if mode == "after_eof" {
				// The child starts its listener only after it has read EOF.
				startSSHExecWorker(t, conn, "drain")
				if err := sshexec.Write(conn, sshexec.InputEOF, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				startSSHExecWorker(t, conn, "hold")
			}
			kind, data, err := sshexec.Read(conn)
			if err != nil || kind != sshexec.Stdout {
				t.Fatalf("child process not ready: %v", err)
			}
			address := strings.TrimSpace(string(data))
			if !strings.HasPrefix(address, "127.0.0.1:") {
				t.Fatal("unexpected child address")
			}
			switch mode {
			case "blocked_stdin":
				for range sshexec.InputWindow {
					if err := sshexec.Write(conn, sshexec.Stdin, make([]byte, sshexec.ChunkSize)); err != nil {
						t.Fatal(err)
					}
				}
				conn.Close()
			case "after_eof":
				conn.Close()
			case "duplicate_start":
				if err := sshexec.Write(conn, sshexec.Start, []byte("exit 0")); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("blocked command survived cancellation")
			}
			deadline := time.Now().Add(2 * time.Second)
			for {
				if ln, err := net.Listen("tcp4", address); err == nil {
					ln.Close()
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("descendant retained its listening socket")
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}
