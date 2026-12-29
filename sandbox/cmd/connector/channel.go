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
	Configure(workspace.Config)
	Resources() workspace.Resources
	Execute(context.Context, workspace.Request, func(workspace.Output)) (workspace.Result, error)
}

func connect(parent context.Context, client pb.SandboxChannelClient, m executor, marker string) error {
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

	var sendMu sync.Mutex
	send := func(event *pb.Event) {
		sendMu.Lock()
		defer sendMu.Unlock()
		if stream.Send(event) != nil {
			cancel()
		}
	}
	var revision uint64
	heartbeat := func() {
		r := m.Resources()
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
	finished := make(chan uint64)
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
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
			if msg.Id == 0 {
				return errors.New("missing request id")
			}
			switch body := msg.Body.(type) {
			case *pb.Control_ConfigureJson:
				var c workspace.Config
				if json.Unmarshal(body.ConfigureJson, &c) != nil || !c.Valid() {
					return errors.New("invalid Panel settings")
				}
				m.Configure(c)
				revision = msg.Id
				heartbeat()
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
				workers.Add(1)
				go func(id uint64) {
					defer workers.Done()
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
