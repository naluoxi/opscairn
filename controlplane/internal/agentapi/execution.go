package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/naluoxi/opscairn/proto/execution"
)

var (
	ErrExecutionAgentOffline = errors.New("Agent 离线")
	ErrExecutionUnsupported  = errors.New("Agent 不支持执行会话")
	ErrExecutionInstance     = errors.New("Agent 进程已变化")
	ErrExecutionResponse     = errors.New("Agent 执行响应归属不匹配")
)

func (h *Hub) ExecutionInstance(agentID string) (string, error) {
	instance, _, err := h.ExecutionProfile(agentID)
	return instance, err
}

// ExecutionProfile reads the command dialect together with the bound Agent
// generation. Agents predating dialect negotiation use the original POSIX Shell.
func (h *Hub) ExecutionProfile(agentID string) (instance, shell string, err error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.upgrading[agentID] != "" {
		return "", "", ErrAgentUpdating
	}
	c := h.conns[agentID]
	if c == nil {
		return "", "", ErrExecutionAgentOffline
	}
	if !c.executionCapable {
		return "", "", ErrExecutionUnsupported
	}
	if c.powerShellCapable {
		shell = execution.PowerShell
	}
	return c.executionInstance, shell, nil
}

func (h *Hub) BackgroundExecutionInstance(agentID string) (string, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.upgrading[agentID] != "" {
		return "", ErrAgentUpdating
	}
	c := h.conns[agentID]
	if c == nil {
		return "", ErrExecutionAgentOffline
	}
	if !c.executionCapable || !c.backgroundCapable {
		return "", ErrExecutionUnsupported
	}
	return c.executionInstance, nil
}

func (h *Hub) ManagementExecutionInstance(agentID string) (string, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.upgrading[agentID] != "" {
		return "", ErrAgentUpdating
	}
	c := h.conns[agentID]
	if c == nil {
		return "", ErrExecutionAgentOffline
	}
	if !c.executionCapable || !c.managementCapable {
		return "", ErrExecutionUnsupported
	}
	return c.executionInstance, nil
}

func (h *Hub) PrivateInputInstance(agentID string) (string, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.upgrading[agentID] != "" {
		return "", ErrAgentUpdating
	}
	c := h.conns[agentID]
	if c == nil {
		return "", ErrExecutionAgentOffline
	}
	if !c.executionCapable || !c.managementCapable || !c.privateInputCapable || c.powerShellCapable {
		return "", ErrExecutionUnsupported
	}
	return c.executionInstance, nil
}

// ExchangeExecution is internal transport, not an authorization entry point.
// Unknown results must be queried with action=result, never resent as a run.
func (h *Hub) ExchangeExecution(ctx context.Context, agentID string, request execution.Request) (execution.Response, error) {
	response, err := h.exchangeExecution(ctx, agentID, request)
	if request.Action != "manage" || request.Management == nil || request.Management.Kind != "file_read" || ctx.Err() != nil {
		return response, err
	}
	if !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return response, err
	}
	// Recover the original snapshot, including for an undo preflight. A new
	// read could observe a different file. Never replay the operation.
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	receipt, lookupErr := h.exchangeExecution(lookup, agentID, execution.Request{
		Action: "manage_result", Instance: request.Instance, Session: request.Session,
		Management: &execution.ManagementRequest{ID: request.Management.ID},
	})
	if lookupErr != nil || !receipt.Management.OutcomeKnown {
		return execution.Response{}, err
	}
	return receipt, nil
}

func (h *Hub) exchangeExecution(ctx context.Context, agentID string, request execution.Request) (execution.Response, error) {
	var response execution.Response
	instance, err := h.ExecutionInstance(agentID)
	if err != nil {
		return response, err
	}
	if instance != request.Instance {
		return response, ErrExecutionInstance
	}
	if request.Action == "manage" || request.Action == "manage_result" || request.Action == "manage_cancel" || request.Management != nil {
		check := h.ManagementExecutionInstance
		if request.Management != nil && request.Management.Kind == "private_input" {
			check = h.PrivateInputInstance
		}
		managementInstance, err := check(agentID)
		if err != nil {
			return response, err
		}
		if managementInstance != request.Instance {
			return response, ErrExecutionInstance
		}
	}
	if request.ExecutionID != "" {
		backgroundInstance, err := h.BackgroundExecutionInstance(agentID)
		if err != nil {
			return response, err
		}
		if backgroundInstance != request.Instance {
			return response, ErrExecutionInstance
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute+10*time.Second)
	defer cancel()
	conn, err := h.openDataStreamKind(ctx, agentID, "", 0, false, true)
	if err != nil {
		return response, err
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return response, err
	}
	if err := json.NewDecoder(io.LimitReader(conn, execution.MaxWireBytes)).Decode(&response); err != nil {
		return response, err
	}
	if response.Instance != request.Instance || response.Session != request.Session {
		return execution.Response{}, ErrExecutionResponse
	}
	if request.ExecutionID != "" && response.ExecutionID != request.ExecutionID {
		return execution.Response{}, ErrExecutionResponse
	}
	if request.Management != nil && (response.Management == nil || response.Management.ID != request.Management.ID) {
		return execution.Response{}, ErrExecutionResponse
	}
	// Write only hands bytes to the local bridge. Keep the RPC alive until the
	// Agent consumes the receipt and closes it, bounded separately from execution.
	// Cleanup failure does not invalidate the response already received above.
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte{1}); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(conn, execution.MaxWireBytes))
	}
	return response, nil
}
