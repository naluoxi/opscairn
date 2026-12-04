package api

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/execution"
)

type executionTrackingListener struct {
	net.Listener
	mu          sync.Mutex
	connections []net.Conn
}

func (l *executionTrackingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.mu.Lock()
		l.connections = append(l.connections, c)
		l.mu.Unlock()
	}
	return c, err
}

func (l *executionTrackingListener) drop() {
	l.mu.Lock()
	connections := l.connections
	l.connections = nil
	l.mu.Unlock()
	for _, c := range connections {
		_ = c.Close()
	}
}

func TestExecutionRealAgentRetainsShellAcrossTCPDisconnect(t *testing.T) {
	f := newTerminalFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	instance, err := f.hub.ExecutionInstance(f.agentID)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session := strings.Repeat("a", 32)
	request := execution.Request{Action: "open", Instance: instance, Session: session, CWD: dir}
	response, err := f.hub.ExchangeExecution(ctx, f.agentID, request)
	if err != nil || response.Error != "" || !response.Result.StatePreserved {
		t.Fatalf("open: %+v %v", response, err)
	}
	request.Action, request.Sequence = "run", 1
	request.Command = "export OPSCAIRN_RECONNECT=retained; printf x >> count; printf ready > ready; sleep 1; printf finished"
	finished := make(chan error, 1)
	go func() { _, err := f.hub.ExchangeExecution(ctx, f.agentID, request); finished <- err }()
	waitTerminal(t, func() bool { _, err := os.Stat(filepath.Join(dir, "ready")); return err == nil })
	f.dropTransport()
	if err := <-finished; err == nil {
		t.Fatal("interrupted transport reported confirmed completion")
	}
	waitTerminal(t, func() bool {
		current, err := f.hub.ExecutionInstance(f.agentID)
		return err == nil && current == instance
	})
	request.Action, request.Command = "result", ""
	deadline := time.Now().Add(10 * time.Second)
	for {
		response, err = f.hub.ExchangeExecution(ctx, f.agentID, request)
		if err == nil && !response.Running && response.Error == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("recover: %+v %v", response, err)
		}
		time.Sleep(30 * time.Millisecond)
	}
	if response.Result.Stdout != "finished" || !response.Result.OutcomeKnown || !response.Result.StatePreserved {
		t.Fatalf("lost result: %+v", response)
	}
	request.Action, request.Sequence = "run", 2
	request.Command = "printf '%s' \"$OPSCAIRN_RECONNECT\""
	response, err = f.hub.ExchangeExecution(ctx, f.agentID, request)
	if err != nil || response.Error != "" || response.Result.Stdout != "retained" || response.Result.CWD != dir {
		t.Fatalf("state lost: %+v %v", response, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "count"))
	if err != nil || string(data) != "x" {
		t.Fatal("unknown command was replayed", err)
	}
	request.Instance = strings.Repeat("0", 48)
	if _, err := f.hub.ExchangeExecution(ctx, f.agentID, request); err == nil {
		t.Fatal("wrong process instance accepted")
	}
}
