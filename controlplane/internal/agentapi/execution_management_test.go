package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/execution"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

func TestManagementExecutionRequiresCapabilityBeforeDispatch(t *testing.T) {
	hub := NewHub()
	instance := strings.Repeat("a", 48)
	conn := &agentConn{agentID: "one", executionCapable: true, backgroundCapable: true,
		executionInstance: instance, outCh: make(chan *agentv1.ControlMessage, 1), stop: make(chan struct{})}
	hub.RegisterConn(conn)
	request := execution.Request{Action: "manage", Instance: instance, Session: strings.Repeat("b", 32),
		Management: &execution.ManagementRequest{ID: "manage-1", Kind: "file_read", File: &execution.FileRequest{Path: "/tmp/ordinary"}}}
	if _, err := hub.ExchangeExecution(context.Background(), "one", request); !errors.Is(err, ErrExecutionUnsupported) {
		t.Fatalf("old Agent accepted native management: %v", err)
	}
	select {
	case <-conn.outCh:
		t.Fatal("unsupported native operation reached the old Agent")
	default:
	}
}

// Exercise the real RPC stream and one-use admission. The peer supplies only a
// retained receipt; this verifies transport without executing a target command.
func TestManagementLostReplyUsesReceiptWithoutResendingPayload(t *testing.T) {
	for _, kind := range []string{"private_shell", "file_read", "file_edit"} {
		t.Run(kind, func(t *testing.T) {
			checkLostManagementReply(t, kind, true)
		})
	}
	t.Run("file_read_missing_receipt", func(t *testing.T) {
		checkLostManagementReply(t, "file_read", false)
	})
}

func checkLostManagementReply(t *testing.T, kind string, known bool) {
	hub := NewHub()
	instance, session := strings.Repeat("a", 48), strings.Repeat("b", 32)
	conn := &agentConn{agentID: "one", executionCapable: true, managementCapable: true,
		executionInstance: instance, outCh: make(chan *agentv1.ControlMessage, 4), stop: make(chan struct{})}
	hub.RegisterConn(conn)
	client := tunnelClient(t, hub, "one")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	peerErrors := make(chan error, 1)
	go func() {
		for index := 0; index < 2; index++ {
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
			if request.Instance != instance || request.Session != session || request.Management == nil || request.Management.ID != "native-1" {
				peer.Close()
				peerErrors <- errors.New("native identity changed")
				return
			}
			if index == 0 {
				if request.Action != "manage" || request.Management.Kind != kind || (kind == "private_shell" && request.Management.Command == "") || (kind != "private_shell" && request.Management.File == nil) {
					peer.Close()
					peerErrors <- errors.New("initial native payload missing")
					return
				}
				peer.Close()
				continue
			}
			if request.Action != "manage_result" || request.Management.Kind != "" || request.Management.Command != "" || request.Management.CWD != "" || request.Management.File != nil {
				peer.Close()
				peerErrors <- errors.New("native payload was replayed")
				return
			}
			result := &execution.ManagementResponse{ID: "native-1", Status: "completed", OutcomeKnown: known}
			if !known {
				result.Status, result.ErrorCode = "unknown", "management_receipt_missing"
			}
			err = json.NewEncoder(peer).Encode(execution.Response{Instance: instance, Session: session, Management: result})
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
	request := execution.Request{Action: "manage", Instance: instance, Session: session,
		Management: &execution.ManagementRequest{ID: "native-1", Kind: "private_shell", CWD: "/tmp", Command: "generate-and-capture"}}
	if kind != "private_shell" {
		request.Management = &execution.ManagementRequest{ID: "native-1", Kind: kind, File: &execution.FileRequest{Path: "/tmp/ordinary"}}
	}
	response, err := hub.ExchangeExecution(ctx, "one", request)
	if kind != "file_read" {
		if err == nil {
			t.Fatal("lost reply was reported as a confirmed outcome")
		}
		request.Action, request.Management = "manage_result", &execution.ManagementRequest{ID: "native-1"}
		response, err = hub.ExchangeExecution(ctx, "one", request)
	}
	if !known {
		if err == nil || response.Management != nil {
			t.Fatal("missing receipt did not preserve the transport failure")
		}
	} else if err != nil || response.Management == nil || !response.Management.OutcomeKnown || response.Management.Status != "completed" {
		t.Fatalf("retained native receipt failed: %+v err=%v", response, err)
	}
	if err := <-peerErrors; err != nil {
		t.Fatal(err)
	}
}
