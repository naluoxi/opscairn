package main

import (
	"context"
	"log"
	"os"

	"golang.org/x/sys/windows/svc"
)

func runAsService(run func(context.Context)) bool {
	if len(os.Args) < 3 || os.Args[1] != "-windows-service" {
		return false
	}
	name := os.Args[2]
	os.Args = append(os.Args[:1], os.Args[3:]...)
	if err := svc.Run(name, windowsAgentService{run: run}); err != nil {
		log.Fatal(err)
	}
	return true
}

type windowsAgentService struct {
	run func(context.Context)
}

func (s windowsAgentService) Execute(args []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serviceArgs = args
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.run(ctx)
	}()
	running := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	changes <- running
	for {
		select {
		case <-done:
			return false, 0
		case <-serviceSwitch:
			changes <- svc.Status{State: svc.StopPending, WaitHint: 30000}
			cancel()
			<-done
			return false, 0
		case request, ok := <-requests:
			if !ok || request.Cmd == svc.Stop || request.Cmd == svc.Shutdown {
				markWindowsStop()
				changes <- svc.Status{State: svc.StopPending, WaitHint: 30000}
				cancel()
				<-done
				return false, 0
			}
			if request.Cmd == svc.Interrogate {
				changes <- running
			}
		}
	}
}
