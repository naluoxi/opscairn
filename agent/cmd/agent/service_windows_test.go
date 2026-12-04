package main

import (
	"context"
	"testing"
	"time"

	"golang.org/x/sys/windows/svc"
)

func TestWindowsServiceStopCancelsAgent(t *testing.T) {
	requests := make(chan svc.ChangeRequest, 1)
	changes := make(chan svc.Status, 4)
	exited := make(chan uint32, 1)
	agentStopped := make(chan struct{})
	handler := windowsAgentService{run: func(ctx context.Context) {
		<-ctx.Done()
		close(agentStopped)
	}}
	go func() {
		_, code := handler.Execute(nil, requests, changes)
		exited <- code
	}()
	deadline := time.After(5 * time.Second)
	check := func(want svc.State) {
		t.Helper()
		select {
		case got := <-changes:
			if got.State != want {
				t.Fatalf("service state %v, want %v", got.State, want)
			}
		case <-deadline:
			t.Fatalf("service never reached state %v", want)
		}
	}
	check(svc.StartPending)
	check(svc.Running)
	requests <- svc.ChangeRequest{Cmd: svc.Stop}
	check(svc.StopPending)
	select {
	case code := <-exited:
		if code != 0 {
			t.Fatalf("service stopped with exit code %d", code)
		}
		select {
		case <-agentStopped:
		default:
			t.Fatal("service returned before the Agent shut down")
		}
	case <-deadline:
		t.Fatal("service did not stop")
	}
}
