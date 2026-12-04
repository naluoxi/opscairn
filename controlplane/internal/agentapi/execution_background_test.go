package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/execution"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

func TestExecutionBackgroundRequiresV2(t *testing.T) {
	hub := NewHub()
	instance := strings.Repeat("a", 48)
	conn := &agentConn{agentID: "one", executionCapable: true, executionInstance: instance, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	hub.RegisterConn(conn)
	_, err := hub.ExchangeExecution(context.Background(), "one", execution.Request{Action: "run", Instance: instance, Session: strings.Repeat("b", 32), ExecutionID: "41", Sequence: 1, Command: "true"})
	if !errors.Is(err, ErrExecutionUnsupported) {
		t.Fatalf("v1 admitted a background request: %v", err)
	}
	select {
	case <-conn.outCh:
		t.Fatal("unsupported request reached the old Agent")
	default:
	}
}

// The RPC stream is real gRPC/tcpstream. The controlled Agent retains one job
// after dropping its first reply; this test makes no real remote-shell claim.
func TestExecutionBackgroundLostReplyUsesResult(t *testing.T) {
	hub := NewHub()
	instance, session := strings.Repeat("a", 48), strings.Repeat("b", 32)
	conn := &agentConn{agentID: "one", executionCapable: true, backgroundCapable: true, executionInstance: instance, outCh: make(chan *agentv1.ControlMessage, 4), stop: make(chan struct{})}
	hub.RegisterConn(conn)
	client := tunnelClient(t, hub, "one")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var runs atomic.Int32
	peerErrors := make(chan error, 1)
	go func() {
		for i := 0; i < 2; i++ {
			var message *agentv1.ControlMessage
			select {
			case message = <-conn.outCh:
			case <-ctx.Done():
				peerErrors <- ctx.Err()
				return
			}
			open := message.GetExecutionOpen()
			peerCtx, stop := context.WithCancel(ctx)
			stream, err := client.Execution(peerCtx)
			if err != nil {
				stop()
				peerErrors <- err
				return
			}
			if err = stream.Send(&agentv1.TunnelFrame{SessionId: open.SessionId, Token: open.Token, Opened: true}); err != nil {
				stop()
				peerErrors <- err
				return
			}
			peer := tcpstream.New(peerCtx, stop, stream)
			var request execution.Request
			if err = json.NewDecoder(peer).Decode(&request); err != nil {
				peer.Close()
				peerErrors <- err
				return
			}
			if request.ExecutionID != "41" || request.Sequence != 1 || request.Instance != instance || request.Session != session {
				peer.Close()
				peerErrors <- errors.New("execution binding changed")
				return
			}
			if i == 0 {
				if request.Action != "run" {
					peer.Close()
					peerErrors <- errors.New("first request was not run")
					return
				}
				runs.Add(1)
				peer.Close() // Start was accepted, but its reply is lost.
				continue
			}
			if request.Action != "result" || request.Command != "" {
				peer.Close()
				peerErrors <- errors.New("run was replayed")
				return
			}
			err = json.NewEncoder(peer).Encode(execution.Response{Instance: instance, Session: session, ExecutionID: "41", Result: execution.Result{Sequence: 1, ExitCode: 0, OutcomeKnown: true, StatePreserved: true, Stdout: "retained"}})
			var ack [1]byte
			if err == nil {
				_, err = io.ReadFull(peer, ack[:])
				if err == nil && ack[0] != 1 {
					err = errors.New("invalid response receipt")
				}
			}
			peer.Close()
			if err != nil {
				peerErrors <- err
				return
			}
		}
		peerErrors <- nil
	}()
	request := execution.Request{Action: "run", Instance: instance, Session: session, ExecutionID: "41", Sequence: 1, Command: "one mutation", WaitMS: 1}
	if _, err := hub.ExchangeExecution(ctx, "one", request); err == nil {
		t.Fatal("lost reply was presented as a known outcome")
	}
	request.Action, request.Command, request.WaitMS = "result", "", 1000
	response, err := hub.ExchangeExecution(ctx, "one", request)
	if err != nil || !response.Result.OutcomeKnown || response.Result.Stdout != "retained" || runs.Load() != 1 {
		t.Fatalf("retained result failed or replay occurred: %+v runs=%d err=%v", response, runs.Load(), err)
	}
	if err := <-peerErrors; err != nil {
		t.Fatal(err)
	}
}
