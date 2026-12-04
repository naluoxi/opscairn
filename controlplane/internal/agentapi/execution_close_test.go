package agentapi

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/execution"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

// Once the controller has consumed a bound result, failure while releasing the
// real RPC must not turn that known result back into an unknown execution.
func TestExecutionKnownResultSurvivesCleanupCancellation(t *testing.T) {
	for _, callerCancels := range []bool{false, true} {
		name := "agent_disconnect"
		if callerCancels {
			name = "caller_cancel"
		}
		t.Run(name, func(t *testing.T) {
			hub := NewHub()
			instance, session := strings.Repeat("a", 48), strings.Repeat("b", 32)
			agent := &agentConn{agentID: "one", executionCapable: true, backgroundCapable: true, executionInstance: instance, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
			hub.RegisterConn(agent)
			client := tunnelClient(t, hub, "one")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			callCtx, cancelCall := context.WithCancel(ctx)
			defer cancelCall()
			type exchangeResult struct {
				response execution.Response
				err      error
			}
			result := make(chan exchangeResult, 1)
			request := execution.Request{Action: "result", Instance: instance, Session: session, ExecutionID: "41", Sequence: 1}
			go func() {
				response, err := hub.ExchangeExecution(callCtx, "one", request)
				result <- exchangeResult{response: response, err: err}
			}()
			var open *agentv1.FileOpen
			select {
			case message := <-agent.outCh:
				open = message.GetExecutionOpen()
			case <-ctx.Done():
				t.Fatal("execution was not dispatched", ctx.Err())
			}
			peerCtx, stop := context.WithCancel(ctx)
			defer stop()
			stream, err := client.Execution(peerCtx)
			if err != nil {
				t.Fatal(err)
			}
			if err := stream.Send(&agentv1.TunnelFrame{SessionId: open.SessionId, Token: open.Token, Opened: true}); err != nil {
				t.Fatal(err)
			}
			peer := tcpstream.New(peerCtx, stop, stream)
			defer peer.Close()
			var received execution.Request
			if err := json.NewDecoder(peer).Decode(&received); err != nil || received.Action != "result" || received.ExecutionID != request.ExecutionID || received.Instance != instance || received.Session != session || received.Sequence != 1 || received.Command != "" {
				t.Fatalf("unexpected result query: %+v err=%v", received, err)
			}
			response := execution.Response{Instance: instance, Session: session, ExecutionID: "41", Result: execution.Result{Sequence: 1, ExitCode: 0, OutcomeKnown: true, StatePreserved: true, Stdout: "retained"}}
			if err := json.NewEncoder(peer).Encode(response); err != nil {
				t.Fatal(err)
			}
			var receipt [1]byte
			if _, err := io.ReadFull(peer, receipt[:]); err != nil || receipt[0] != 1 {
				t.Fatalf("controller did not consume the result: receipt=%v err=%v", receipt, err)
			}
			if callerCancels {
				// The peer deliberately keeps its RPC open. Cancellation must end
				// controller cleanup without requiring the Agent to close first.
				cancelCall()
			} else {
				peer.Close()
			}
			select {
			case got := <-result:
				if got.err != nil || got.response != response {
					t.Fatalf("cleanup discarded a known result: %+v err=%v", got.response, got.err)
				}
			case <-ctx.Done():
				t.Fatal("execution cleanup did not finish", ctx.Err())
			}
		})
	}
}
