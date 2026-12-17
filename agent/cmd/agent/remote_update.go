package main

import (
	"context"
	"os"
	"sync"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

const updateCapability = "self-update-v1"

// Admission and update commands run on the same goroutine as all business
// opens. The only concurrent updater work is fetching a pinned package.
type remoteUpdater interface {
	hello() *agentv1.UpdateReport
	blocked() bool
	awaitingReceipt() bool
	command(context.Context, *agentv1.UpdateCommand, *updateSession)
	advance(context.Context, *updateSession, *downloadEvent)
	disconnected()
}

type downloadEvent struct {
	target   *agentv1.UpdateCommand
	received int64
	done     bool
	reason   string
}

type updateSession struct {
	downloads chan downloadEvent
	client    agentv1.AgentChannelClient
	instance  string
	output    chan<- *agentv1.AgentMessage
	busy      func() bool
	interrupt func()
}

func (s *updateSession) send(ctx context.Context, report *agentv1.UpdateReport) {
	select {
	case s.output <- &agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Update{Update: report}}:
	case <-ctx.Done():
	}
}

func (m *executionManager) busy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, shell := range m.sessions {
		if !shell.closed || shell.job != nil && !executionJobDone(shell.job) {
			return true
		}
	}
	for _, receipt := range m.management {
		if !managementDone(receipt) {
			return true
		}
	}
	return false
}

func (m *terminalManager) busy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions) != 0
}

// Certificate renewal replaces identity files and must not race a switch.
type updateOptions struct {
	statePath string
	disabled  bool
	identity  *os.File
	renewal   sync.Mutex
}
