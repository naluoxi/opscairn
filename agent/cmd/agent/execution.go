package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/agent/internal/shellsession"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/execution"
	"github.com/naluoxi/opscairn/proto/tcpstream"
)

type executionShell struct {
	shell      *shellsession.Session
	cwd        string
	touched    time.Time
	closed     bool
	job        *executionJob
	management *managementReceipt
}

type executionJob struct {
	id        string
	sequence  uint64
	command   string
	done      chan struct{}
	result    execution.Result
	err       error
	cancelled bool
}

// Owned by runSessionLoop, never by one Connect. A lost transport does not
// destroy the shell or replay a command; result retrieval is a separate action.
type executionManager struct {
	mu            sync.Mutex
	ctx           context.Context
	instance      string
	sessions      map[string]*executionShell
	managementKey [32]byte
	management    map[string]*managementReceipt
}

func newExecutionManager(ctx context.Context) *executionManager {
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		panic(err)
	}
	m := &executionManager{
		ctx: ctx, instance: hex.EncodeToString(nonce[:]),
		sessions: map[string]*executionShell{}, management: map[string]*managementReceipt{},
	}
	if _, err := rand.Read(m.managementKey[:]); err != nil {
		panic(err)
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				m.close()
				return
			case <-ticker.C:
				m.maintain(time.Now())
			}
		}
	}()
	return m
}

// Active jobs are renewed by controller polls, not by their own output. Losing
// that controller lease must not leave an unbounded, unauthorised process.
func (m *executionManager) maintain(now time.Time) {
	m.mu.Lock()
	var expired []*shellsession.Session
	for _, item := range m.sessions {
		if !item.closed && now.Sub(item.touched) > 10*time.Minute {
			item.closed = true
			if item.management != nil {
				item.management.cancel()
			}
			expired = append(expired, item.shell)
		}
	}
	m.mu.Unlock()
	for _, shell := range expired {
		shell.Close()
	}
}

func (m *executionManager) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, item := range m.sessions {
		item.closed = true
		if item.management != nil {
			item.management.cancel()
		}
		item.shell.Close()
	}
}

func (m *executionManager) handle(request execution.Request) execution.Response {
	response := execution.Response{Instance: m.instance, Session: request.Session, ExecutionID: request.ExecutionID}
	if request.Instance != m.instance || len(request.Session) != 32 || m.ctx.Err() != nil {
		response.Error = "execution instance changed or session invalid; state was not restored"
		return response
	}
	if _, err := hex.DecodeString(request.Session); err != nil {
		response.Error = "invalid session"
		return response
	}
	if request.WaitMS < 0 || request.WaitMS > execution.DefaultWaitMS || len(request.ExecutionID) > 128 || strings.ContainsRune(request.ExecutionID, 0) {
		response.Error = shellsession.ErrInvalid.Error()
		return response
	}
	if request.Action == "manage" || request.Action == "manage_result" || request.Action == "manage_cancel" {
		return m.handleManagement(request)
	}
	if request.Management != nil {
		response.Error = shellsession.ErrInvalid.Error()
		return response
	}
	m.mu.Lock()
	item := m.sessions[request.Session]
	if request.Action == "open" && item == nil {
		// Tombstones are bounded by the Agent lifetime; no ID is silently reused.
		if len(m.sessions) >= 64 {
			m.mu.Unlock()
			response.Error = "execution session capacity reached"
			return response
		}
		shell, err := shellsession.Open(m.ctx, request.CWD)
		if err != nil {
			m.mu.Unlock()
			response.Error = "execution shell could not be opened"
			return response
		}
		item = &executionShell{shell: shell, cwd: request.CWD, touched: time.Now()}
		m.sessions[request.Session] = item
	}
	if item == nil || (request.Action == "open" && (item.closed || item.cwd != request.CWD)) {
		m.mu.Unlock()
		response.Error = "execution session does not exist or parameters changed"
		return response
	}
	switch request.Action {
	case "open":
		item.touched = time.Now()
		response.Result.CWD, response.Result.StatePreserved = item.cwd, true
		m.mu.Unlock()
		return response
	case "close":
		item.closed = true
		if item.management != nil {
			item.management.cancel()
		}
		m.mu.Unlock()
		item.shell.Close()
		return response
	case "run", "result", "cancel":
		if request.Sequence == 0 {
			m.mu.Unlock()
			response.Error = shellsession.ErrOrder.Error()
			return response
		}
		if request.Action == "run" && item.management != nil && !managementDone(item.management) {
			m.mu.Unlock()
			response.Error = shellsession.ErrBusy.Error()
			return response
		}
	default:
		m.mu.Unlock()
		response.Error = shellsession.ErrInvalid.Error()
		return response
	}
	if request.ExecutionID == "" {
		request.ExecutionID = request.Session + ":" + strconv.FormatUint(request.Sequence, 10)
	}
	response.ExecutionID = request.ExecutionID
	job := item.job
	if job != nil && job.id == request.ExecutionID {
		if job.sequence != request.Sequence || (request.Action == "run" && job.command != request.Command) {
			m.mu.Unlock()
			response.Error = shellsession.ErrOrder.Error()
			return response
		}
	} else if request.Action != "run" {
		m.mu.Unlock()
		response.Error = shellsession.ErrOrder.Error()
		return response
	} else {
		if item.closed || len(request.Command) == 0 || len(request.Command) > shellsession.MaxCommandBytes || strings.ContainsRune(request.Command, 0) {
			m.mu.Unlock()
			response.Error = shellsession.ErrInvalid.Error()
			return response
		}
		previous := uint64(0)
		if job != nil {
			previous = job.sequence
			select {
			case <-job.done:
			default:
				m.mu.Unlock()
				response.Error = shellsession.ErrBusy.Error()
				return response
			}
		}
		if request.Sequence != previous+1 {
			m.mu.Unlock()
			response.Error = shellsession.ErrOrder.Error()
			return response
		}
		for _, other := range m.sessions {
			if other.job != nil && other.job.id == request.ExecutionID {
				m.mu.Unlock()
				response.Error = shellsession.ErrOrder.Error()
				return response
			}
		}
		job = &executionJob{id: request.ExecutionID, sequence: request.Sequence, command: request.Command, done: make(chan struct{})}
		item.job = job
		go m.runJob(item, job)
	}
	item.touched = time.Now()
	m.mu.Unlock()
	if request.Action == "cancel" {
		return m.cancelJob(request, item, job)
	}
	wait := request.WaitMS
	if request.Action == "run" && wait == 0 {
		wait = execution.DefaultWaitMS
	}
	return m.jobResponse(request.Session, item, job, wait)
}

func (m *executionManager) runJob(item *executionShell, job *executionJob) {
	result, err := item.shell.Execute(m.ctx, job.sequence, job.command)
	m.mu.Lock()
	job.result, job.err = result, err
	if !result.StatePreserved {
		item.closed = true
	}
	close(job.done)
	m.mu.Unlock()
}

func (m *executionManager) jobResponse(session string, item *executionShell, job *executionJob, waitMS int) execution.Response {
	if waitMS > 0 {
		timer := time.NewTimer(time.Duration(waitMS) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-job.done:
		case <-timer.C:
		case <-m.ctx.Done():
		}
	}
	response := execution.Response{Instance: m.instance, Session: session, ExecutionID: job.id}
	m.mu.Lock()
	defer m.mu.Unlock()
	response.Cancelled = job.cancelled
	select {
	case <-job.done:
		response.Result = job.result
		if item.closed {
			response.Result.StatePreserved = false
			response.Result.Notice = shellsession.ErrLost.Error()
		}
		if job.err != nil {
			response.Error = job.err.Error()
		}
	default:
		response.Result, _ = item.shell.Snapshot(job.sequence)
		response.Result.Sequence = job.sequence
		response.Result.OutcomeKnown, response.Result.StatePreserved = false, false
		response.Running = true
	}
	return response
}

func (m *executionManager) cancelJob(request execution.Request, item *executionShell, job *executionJob) execution.Response {
	m.mu.Lock()
	select {
	case <-job.done:
		if job.result.OutcomeKnown {
			m.mu.Unlock()
			return m.jobResponse(request.Session, item, job, 0)
		}
	default:
	}
	item.closed = true
	m.mu.Unlock()
	wait := request.WaitMS
	if wait == 0 {
		wait = execution.DefaultWaitMS
	}
	ctx, cancel := context.WithTimeout(m.ctx, time.Duration(wait)*time.Millisecond)
	defer cancel()
	err := item.shell.CloseAndWait(ctx)
	if err == nil {
		select {
		case <-job.done:
			m.mu.Lock()
			job.cancelled = true
			m.mu.Unlock()
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	response := m.jobResponse(request.Session, item, job, 0)
	if err != nil {
		response.Error = "execution cancellation has not been confirmed"
	}
	return response
}

// Two 16 KiB fields can occupy just over 256 KiB after JSON escaping and
// base64. A 64 KiB command can add 384 KiB before the path and envelope.
const maxExecutionRequestBytes = 1 << 20

func decodeExecutionRequest(r io.Reader, request *execution.Request) error {
	decoder := json.NewDecoder(io.LimitReader(r, maxExecutionRequestBytes))
	decoder.DisallowUnknownFields()
	return decoder.Decode(request)
}

func (m *executionManager) serve(ctx context.Context, client agentv1.AgentChannelClient, open *agentv1.FileOpen) {
	if open.GetSshExec() || open.GetSessionId() == "" || open.GetToken() == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute+10*time.Second)
	defer cancel()
	stream, err := client.Execution(ctx)
	if err != nil {
		return
	}
	if stream.Send(&agentv1.TunnelFrame{SessionId: open.SessionId, Token: open.Token, Opened: true}) != nil {
		return
	}
	conn := tcpstream.New(ctx, cancel, stream)
	defer conn.Close()
	var request execution.Request
	if decodeExecutionRequest(conn, &request) != nil {
		return
	}
	if request.Management != nil {
		defer clear(request.Management.Secret)
	}
	// Execution uses the Agent lifetime. Only the exchange depends on transport.
	response := m.handle(request)
	defer clearManagementArtifact(response.Management)
	if json.NewEncoder(conn).Encode(response) != nil {
		return
	}
	clearManagementArtifact(response.Management)
	// net.Pipe Write completion is not a remote receipt. Keep the RPC alive
	// until the controller consumed the response or disconnected.
	var receipt [1]byte
	_, _ = io.ReadFull(conn, receipt[:])
}
