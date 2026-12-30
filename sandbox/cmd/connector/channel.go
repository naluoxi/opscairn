package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/proto/workspace"
	pb "github.com/naluoxi/opscairn/proto/workspace/v1"
)

type executor interface {
	Configure(workspace.Config) error
	Track(workspace.Request) func()
	Resources() workspace.Resources
	Execute(context.Context, workspace.Request, func(workspace.Output)) (workspace.Result, error)
}

func connect(parent context.Context, client pb.SandboxChannelClient, m executor, marker string, id *localIdentity) error {
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	stream, err := client.Connect(ctx)
	if err != nil {
		return err
	}
	if err = stream.Send(&pb.Event{Body: &pb.Event_Hello{Hello: &pb.Hello{Version: version, Protocol: workspace.Protocol}}}); err != nil {
		return err
	}

	renewed := make(chan struct{})
	workers.Add(1)
	go func() {
		defer workers.Done()
		id.maintain(ctx, client, renewed)
	}()
	var sendMu sync.Mutex
	send := func(event *pb.Event) {
		sendMu.Lock()
		defer sendMu.Unlock()
		if stream.Send(event) != nil {
			cancel()
		}
	}
	var revision uint64
	var pending *workspace.Config
	heartbeat := func() {
		// Retry only the latest policy. Losing a local settings write must
		// not cancel work already running on this channel.
		if pending != nil && m.Configure(*pending) == nil {
			pending = nil
		}
		r := m.Resources()
		r.ConfigPending = pending != nil
		if renewed == nil || r.ConfigPending {
			r.Ready = false
		}
		data, _ := json.Marshal(r)
		send(&pb.Event{Id: revision, Body: &pb.Event_ResourcesJson{ResourcesJson: data}})
		if r.Ready && ctx.Err() == nil {
			if os.WriteFile(marker, []byte(version+"\n"), 0600) != nil {
				log.Print("Cannot update connector readiness")
			}
		} else {
			os.Remove(marker)
		}
	}
	commands := make(chan *pb.Control)
	failures := make(chan error, 1)
	go func() {
		for {
			msg, err := stream.Recv()
			if err != nil {
				failures <- err
				return
			}
			select {
			case commands <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()
	jobs := map[uint64]context.CancelFunc{}
	drained := false
	finished := make(chan uint64)
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		// Reload the new client certificate only after the last accepted
		// request has returned. Never replay or cancel work for a renewal.
		if drained && len(jobs) == 0 {
			return errCertificateReplaced
		}
		select {
		case <-renewed:
			renewed = nil
			send(&pb.Event{Body: &pb.Event_Drain{Drain: true}})
		case <-ctx.Done():
			return ctx.Err()
		case err := <-failures:
			return err
		case id := <-finished:
			delete(jobs, id)
		case <-tick.C:
			if revision != 0 {
				heartbeat()
			}
		case msg := <-commands:
			if msg.GetDrained() && renewed == nil {
				drained = true
				continue
			}
			if msg.Id == 0 {
				return errors.New("missing request id")
			}
			switch body := msg.Body.(type) {
			case *pb.Control_ConfigureJson:
				var c workspace.Config
				if json.Unmarshal(body.ConfigureJson, &c) != nil || !c.Valid() {
					return errors.New("invalid Panel settings")
				}
				pending = &c
				revision = msg.Id
				heartbeat()
				if pending != nil {
					log.Print("Cannot persist workspace settings, retrying")
				}
			case *pb.Control_Cancel:
				if stop := jobs[msg.Id]; stop != nil {
					stop()
				}
			case *pb.Control_RequestJson:
				var req workspace.Request
				if revision == 0 || jobs[msg.Id] != nil || json.Unmarshal(body.RequestJson, &req) != nil || len(req.Data) > workspace.MaxFileBytes {
					return errors.New("invalid workspace request")
				}
				if len(jobs) >= 256 {
					send(resultEvent(msg.Id, workspace.Result{Code: "workspace_concurrency_limit", ExitCode: -1}))
					continue
				}
				run, stop := context.WithCancel(ctx)
				jobs[msg.Id] = stop
				// Register in receive order before the worker can race a later deletion.
				done := m.Track(req)
				workers.Add(1)
				go func(id uint64) {
					defer workers.Done()
					defer done()
					defer stop()
					defer clear(req.Data)
					res, err := m.Execute(run, req, func(output workspace.Output) {
						send(&pb.Event{Id: id, Body: &pb.Event_Output{Output: &pb.Output{Stream: output.Stream, Text: []byte(output.Text)}}})
					})
					switch {
					case errors.Is(err, context.Canceled):
						res = workspace.Result{Code: "workspace_cancelled", ExitCode: -1}
					case errors.Is(err, context.DeadlineExceeded):
						res = workspace.Result{Code: "workspace_timeout", ExitCode: -1}
					case err != nil:
						res = workspace.Result{Code: "workspace_outcome_unknown", ExitCode: -1}
					}
					send(resultEvent(id, res))
					clear(res.Data)
					select {
					case finished <- id:
					case <-ctx.Done():
					}
				}(msg.Id)
			default:
				return errors.New("unsupported workspace request")
			}
		}
	}
}

func resultEvent(id uint64, res workspace.Result) *pb.Event {
	data, err := json.Marshal(res)
	if err != nil || len(data) > 3<<20 {
		data = []byte(`{"code":"workspace_outcome_unknown","exit_code":-1}`)
	}
	return &pb.Event{Id: id, Body: &pb.Event_ResultJson{ResultJson: data}}
}
