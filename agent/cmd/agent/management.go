package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/agent/internal/aifile"
	"github.com/naluoxi/opscairn/proto/execution"
)

const maxManagementReceipts = 256

// Receipts retain identity and safe results, never requests or plaintext private output.
// They live for this Agent instance; capacity exhaustion never evicts an ID and
// turns an old, possibly executed request into a new operation.
type managementReceipt struct {
	session         string
	digest          []byte
	done            chan struct{}
	ctx             context.Context
	cancel          context.CancelFunc
	result          execution.ManagementResponse
	privateArtifact []byte
}

func managementDone(receipt *managementReceipt) bool {
	select {
	case <-receipt.done:
		return true
	default:
		return false
	}
}

func clearManagementArtifact(result *execution.ManagementResponse) {
	if result != nil {
		clear(result.PrivateArtifact)
		result.PrivateArtifact = nil
	}
}

func managementShape(request *execution.ManagementRequest) bool {
	if request == nil || request.ID == "" || len(request.ID) > 128 || strings.ContainsAny(request.ID, "\x00\r\n") {
		return false
	}
	switch request.Kind {
	case "file_read":
		return request.File != nil && request.Command == "" && request.CWD == "" && len(request.Secret) == 0 && request.File.Expected == nil && request.File.Content == ""
	case "file_edit":
		return request.File != nil && request.Command == "" && request.CWD == "" && len(request.Secret) == 0
	case "private_shell", "private_input":
		if request.Kind == "private_input" {
			if _, ok := execution.DecodePrivateInput(request.Secret); !ok {
				return false
			}
		} else if len(request.Secret) > 256 || strings.ContainsRune(string(request.Secret), 0) {
			return false
		}
		return request.File == nil && request.Command != "" && len(request.Command) <= 64*1024 &&
			!strings.ContainsRune(request.Command, 0) && filepath.IsAbs(request.CWD) && !strings.ContainsRune(request.CWD, 0)
	default:
		return false
	}
}

func (m *executionManager) handleManagement(request execution.Request) execution.Response {
	response := execution.Response{Instance: m.instance, Session: request.Session}
	id := ""
	if request.Management != nil {
		id = request.Management.ID
	}
	fail := func(code string) execution.Response {
		response.Management = &execution.ManagementResponse{ID: id, Status: "failed", ErrorCode: code, OutcomeKnown: true, ExitCode: -1}
		return response
	}
	unknown := func(code string) execution.Response {
		failed := fail(code)
		failed.Management.Status, failed.Management.OutcomeKnown = "unknown", false
		return failed
	}
	if request.Management == nil || id == "" || len(id) > 128 || strings.ContainsAny(id, "\x00\r\n") ||
		request.Sequence != 0 || request.ExecutionID != "" || request.Command != "" || request.CWD != "" ||
		request.WaitMS > execution.ManagementTimeoutMS {
		return fail("management_request_invalid")
	}
	if os.Geteuid() != 0 {
		return fail("management_root_required")
	}
	if request.Action == "manage_result" || request.Action == "manage_cancel" {
		if request.Management.Kind != "" || request.Management.File != nil || request.Management.Command != "" || request.Management.CWD != "" || len(request.Management.Secret) != 0 {
			return fail("management_request_invalid")
		}
	} else if !managementShape(request.Management) {
		return fail("management_request_invalid")
	}

	m.mu.Lock()
	item := m.sessions[request.Session]
	if item == nil {
		m.mu.Unlock()
		return fail("management_session_lost")
	}
	receipt := m.management[id]
	if receipt != nil {
		if receipt.session != request.Session {
			m.mu.Unlock()
			return unknown("management_request_changed")
		}
		if request.Action == "manage" {
			digest := m.managementDigest(request.Session, request.Management)
			if !hmac.Equal(receipt.digest, digest) {
				m.mu.Unlock()
				return unknown("management_request_changed")
			}
		}
	} else {
		if request.Action != "manage" {
			m.mu.Unlock()
			return unknown("management_receipt_missing")
		}
		if item.closed {
			m.mu.Unlock()
			return fail("management_session_lost")
		}
		if request.Management.Kind == "private_shell" || request.Management.Kind == "private_input" {
			cwd := item.cwd
			if item.job != nil && item.job.result.CWD != "" {
				cwd = item.job.result.CWD
			}
			if request.Management.CWD != cwd {
				m.mu.Unlock()
				return fail("management_cwd_changed")
			}
		}
		if item.management != nil && !managementDone(item.management) || item.job != nil && !executionJobDone(item.job) {
			m.mu.Unlock()
			return fail("management_session_busy")
		}
		if len(m.management) >= maxManagementReceipts {
			m.mu.Unlock()
			return fail("management_capacity_reached")
		}
		ctx, cancel := context.WithCancel(m.ctx)
		if request.Management.Kind != "private_shell" && request.Management.Kind != "private_input" {
			cancel()
			ctx, cancel = context.WithTimeout(m.ctx, time.Duration(execution.ManagementTimeoutMS)*time.Millisecond)
		}
		receipt = &managementReceipt{session: request.Session, digest: m.managementDigest(request.Session, request.Management),
			done: make(chan struct{}), ctx: ctx, cancel: cancel,
			result: execution.ManagementResponse{ID: id, Status: "running", ExitCode: -1}}
		m.management[id], item.management = receipt, receipt
		payload := *request.Management
		payload.Secret = append([]byte(nil), request.Management.Secret...)
		go m.runManagement(receipt, payload)
	}
	if request.Action == "manage_cancel" {
		receipt.cancel()
	}
	item.touched = time.Now()
	m.mu.Unlock()

	wait := request.WaitMS
	if request.Action == "manage" && wait == 0 {
		wait = execution.ManagementTimeoutMS
	}
	if wait > 0 {
		timer := time.NewTimer(time.Duration(wait) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-receipt.done:
		case <-timer.C:
		case <-m.ctx.Done():
		}
	}
	m.mu.Lock()
	result := receipt.result
	if !managementDone(receipt) && receipt.ctx.Err() != nil {
		result.ErrorCode = "management_deadline_exceeded"
	}
	if managementDone(receipt) && len(receipt.privateArtifact) != 0 {
		result.PrivateArtifact, _ = m.openPrivateArtifact(receipt)
		if result.PrivateArtifact == nil {
			result.Status, result.ErrorCode = "failed", "private_artifact_unavailable"
			if !result.OutcomeKnown {
				result.Status = "unknown"
			}
		}
	}
	m.mu.Unlock()
	response.Management, response.Running = &result, result.Status == "running"
	return response
}

func executionJobDone(job *executionJob) bool {
	select {
	case <-job.done:
		return true
	default:
		return false
	}
}

func (m *executionManager) managementDigest(session string, request *execution.ManagementRequest) []byte {
	encoded, _ := json.Marshal(request)
	defer clear(encoded)
	mac := hmac.New(sha256.New, m.managementKey[:])
	_, _ = mac.Write([]byte(session))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(encoded)
	return mac.Sum(nil)
}

func (m *executionManager) runManagement(receipt *managementReceipt, request execution.ManagementRequest) {
	defer receipt.cancel()
	defer clear(request.Secret)
	result := execution.ManagementResponse{ID: request.ID, Status: "completed", OutcomeKnown: true, ExitCode: -1}
	var err error
	if err = receipt.ctx.Err(); err != nil {
		result.ErrorCode = "management_cancelled"
		if err == context.DeadlineExceeded {
			result.ErrorCode = "management_deadline_exceeded"
		}
	} else {
		switch request.Kind {
		case "file_read":
			result.File, err = aifile.Read(request.File.Path)
			result.ErrorCode = aifile.ErrorCode(err)
		case "file_edit":
			result.File, err = aifile.EditContext(receipt.ctx, *request.File)
			result.ErrorCode = aifile.ErrorCode(err)
			if result.ErrorCode == "file_outcome_unknown" {
				result.OutcomeKnown = false
			}
		case "private_shell", "private_input":
			private := runIsolatedShell(receipt.ctx, request.CWD, request.Command, request.Secret, request.Kind == "private_input")
			result.PrivateArtifact, result.ExitCode = private.artifact, private.exitCode
			result.OutcomeKnown, result.ErrorCode = private.outcomeKnown, private.errorCode
			result.Cancelled = private.cancelled
		}
	}
	if err != nil || result.ErrorCode != "" {
		result.Status = "failed"
		if result.ErrorCode == "" {
			result.ErrorCode = "management_failed"
		}
	}
	if !result.OutcomeKnown {
		result.Status = "unknown"
	}
	var encrypted []byte
	if len(result.PrivateArtifact) != 0 {
		encrypted, err = m.sealPrivateArtifact(receipt, result.PrivateArtifact)
		if err != nil {
			result.Status, result.ErrorCode = "failed", "private_artifact_unavailable"
			if !result.OutcomeKnown {
				result.Status = "unknown"
			}
		}
	}
	clearManagementArtifact(&result)
	m.mu.Lock()
	receipt.result, receipt.privateArtifact = result, encrypted
	close(receipt.done)
	m.mu.Unlock()
}

func (m *executionManager) privateArtifactCipher() (cipher.AEAD, error) {
	mac := hmac.New(sha256.New, m.managementKey[:])
	_, _ = mac.Write([]byte("opscairn-private-artifact-v1"))
	key := mac.Sum(nil)
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (m *executionManager) sealPrivateArtifact(receipt *managementReceipt, plain []byte) ([]byte, error) {
	aead, err := m.privateArtifactCipher()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	aad := append([]byte(receipt.session+"\x00"), receipt.digest...)
	return aead.Seal(nonce, nonce, plain, aad), nil
}

func (m *executionManager) openPrivateArtifact(receipt *managementReceipt) ([]byte, error) {
	aead, err := m.privateArtifactCipher()
	if err != nil {
		return nil, err
	}
	data := receipt.privateArtifact
	if len(data) < aead.NonceSize() {
		return nil, os.ErrInvalid
	}
	aad := append([]byte(receipt.session+"\x00"), receipt.digest...)
	return aead.Open(nil, data[:aead.NonceSize()], data[aead.NonceSize():], aad)
}
