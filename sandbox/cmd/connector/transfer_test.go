package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/workspace"
	pb "github.com/naluoxi/opscairn/proto/workspace/v1"
)

type transferWork struct{ renewalWork }

func (*transferWork) Execute(ctx context.Context, req workspace.Request, _ func(workspace.Output)) (workspace.Result, error) {
	if !req.ValidTransfer() {
		return workspace.Result{}, errors.New("invalid transfer")
	}
	if req.Import != nil {
		b, err := req.Import(ctx)
		if err != nil {
			return workspace.Result{}, err
		}
		if string(b) != "first" {
			return workspace.Result{}, errors.New("wrong file")
		}
		return workspace.Result{}, nil
	}
	return workspace.Result{}, req.Export(ctx, 6, []byte("second"))
}

// A stalled file must not block delivery to another call or prevent
// cancellation, even when the responding frames arrive out of order.
func TestConnectorFileMultiplexing(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c := &renewalClient{in: make(chan *pb.Control, 8), out: make(chan *pb.Event, 8)}
	marker := filepath.Join(t.TempDir(), "ready")
	done := make(chan error, 1)
	go func() { done <- connect(ctx, c, &transferWork{}, marker, &localIdentity{}) }()
	event := func() *pb.Event {
		t.Helper()
		select {
		case msg := <-c.out:
			return msg
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return nil
	}
	if event().GetHello().GetProtocol() != workspace.Protocol {
		t.Fatal("no hello")
	}
	config, _ := json.Marshal(workspace.DefaultConfig())
	c.in <- &pb.Control{Id: 1, Body: &pb.Control_ConfigureJson{ConfigureJson: config}}
	if event().GetResourcesJson() == nil {
		t.Fatal("no heartbeat")
	}
	start := func(id uint64, req workspace.Request) *pb.Event {
		raw, _ := json.Marshal(req)
		c.in <- &pb.Control{Id: id, Body: &pb.Control_RequestJson{RequestJson: raw}}
		msg := event()
		if msg.Id != id {
			t.Fatal("wrong job id")
		}
		return msg
	}
	finish := func(id uint64, code string) {
		msg := event()
		var res workspace.Result
		if id != msg.Id || json.Unmarshal(msg.GetResultJson(), &res) != nil || res.Code != code {
			t.Fatal("unexpected transfer outcome", msg.Id, res.Code)
		}
	}
	imp := workspace.Request{Tool: "workspace_import", Size: 5}
	if !start(2, imp).GetPullImport() {
		t.Fatal("missing pull")
	}
	chunk := start(3, workspace.Request{Tool: "workspace_export", Limit: 10}).GetExportChunk()
	if chunk.GetSize() != 6 || string(chunk.GetData()) != "second" {
		t.Fatal("missing chunk")
	}
	c.in <- &pb.Control{Id: 3, Body: &pb.Control_ExportAck{ExportAck: true}}
	finish(3, "")
	c.in <- &pb.Control{Id: 2, Body: &pb.Control_ImportData{ImportData: []byte("first")}}
	finish(2, "")
	if !start(4, imp).GetPullImport() {
		t.Fatal("missing pull")
	}
	c.in <- &pb.Control{Id: 4, Body: &pb.Control_Cancel{Cancel: true}}
	finish(4, "workspace_cancelled")
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
