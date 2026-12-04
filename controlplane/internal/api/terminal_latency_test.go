package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestTerminalLatencyAndResizeControl(t *testing.T) {
	f := newTerminalFixture(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.server.URL, "http")+"/api/ws/terminal?latency=1&agent="+f.agentID,
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {f.server.URL}, "Cookie": {f.cookie}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	_, data, err := ws.Read(ctx)
	if err != nil || !strings.Contains(string(data), "latency_ready") {
		t.Fatalf("missing explicit control handshake: %v", err)
	}
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":101,"rows":31}`)); err != nil {
		t.Fatal(err)
	}
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"latency_probe","nonce":42}`)); err != nil {
		t.Fatal(err)
	}
	// Probe replies and terminal output are forwarded independently.
	gotReady, gotLatency := false, false
	for !gotReady || !gotLatency {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if typ == websocket.MessageBinary {
			if string(data) != "ready\n" {
				t.Fatalf("unexpected terminal fixture output: %q", data)
			}
			gotReady = true
			continue
		}
		var response struct {
			Type string `json:"type"`
			OK   bool   `json:"ok"`
		}
		if err := json.Unmarshal(data, &response); err != nil || response.Type != "latency" || !response.OK {
			t.Fatal("probe did not wait for Agent reply")
		}
		gotLatency = true
	}
	gotResize, gotProbe := false, false
	for !gotResize || !gotProbe {
		select {
		case msg := <-f.messages:
			if msg.GetTerminalInput() != nil {
				t.Fatal("control message leaked into shell input")
			}
			if resize := msg.GetTerminalResize(); resize != nil {
				gotResize = resize.GetCols() == 101 && resize.GetRows() == 31
			}
			gotProbe = gotProbe || msg.GetTerminalProbe() != nil
		case <-ctx.Done():
			t.Fatal("missing remote controls")
		}
	}
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"unknown"}`)); err != nil {
		t.Fatal(err)
	}
	typ, data, err := ws.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("unknown control must close rather than enter the shell: type=%v data=%q err=%v", typ, data, err)
	}
}
