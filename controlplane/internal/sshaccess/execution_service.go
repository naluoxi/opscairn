package sshaccess

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

type ExecutionTarget struct {
	ID          idgen.ID `json:"id"`
	HostID      idgen.ID `json:"host_id"`
	Name        string   `json:"name"`
	Username    string   `json:"username,omitempty"`
	Fingerprint string   `json:"fingerprint"`
}

func (s *Service) ExecutionTarget(ctx context.Context, actor *auth.User, host, id idgen.ID) (ExecutionTarget, error) {
	var target ExecutionTarget
	if err := s.authorizeSSH(ctx, actor, host, id); err != nil {
		return target, err
	}
	var err error
	var signature, address string
	var port int
	err = s.db.QueryRowContext(ctx, "SELECT id,host_id,name,username,address,port,row_to_json(c)::text FROM ssh_connections c WHERE id=$1 AND host_id=$2", id, host).
		Scan(&target.ID, &target.HostID, &target.Name, &target.Username, &address, &port, &signature)
	if err != nil {
		return target, ErrNotFound
	}
	target.Fingerprint, err = s.executionFingerprint(ctx, actor, id, address, port, signature)
	return target, err
}

func (s *Service) executionFingerprint(ctx context.Context, actor *auth.User, id idgen.ID, address string, port int, signature string) (string, error) {
	if s.gateway != nil {
		gatewaySignature, err := s.gateway.SSHExecutionSignature(ctx, actor, id, address, port)
		if err != nil {
			return "", err
		}
		signature += gatewaySignature
	}
	digest := sha256.Sum256([]byte(signature))
	return hex.EncodeToString(digest[:]), nil
}

// RunExecution is called by Operation only after a sealed policy decision. It
// rechecks the target binding, audits admission and owns a fresh SSH connection.
func (s *Service) RunExecution(ctx context.Context, actor *auth.User, target ExecutionTarget, cwd, command string) (execution.Result, error) {
	return s.RunExecutionObserved(ctx, actor, target, cwd, command, nil)
}

func (s *Service) RunExecutionObserved(ctx context.Context, actor *auth.User, target ExecutionTarget, cwd, command string, observe func(execution.Result)) (execution.Result, error) {
	result := execution.Result{ExitCode: -1, Notice: execution.SSHStateNotice}
	s.configMu.RLock()
	locked := true
	defer func() {
		if locked {
			s.configMu.RUnlock()
		}
	}()
	current, err := s.ExecutionTarget(ctx, actor, target.HostID, target.ID)
	if err != nil {
		return result, err
	}
	if current.Fingerprint != target.Fingerprint {
		return result, errors.New("SSH 目标或路径已变化，原批准失效")
	}
	if s.vault == nil {
		return result, errors.New("凭据服务不可用")
	}
	var c Connection
	var credential idgen.ID
	var encrypted []byte
	err = s.db.QueryRowContext(ctx, `SELECT c.address,c.port,c.username,c.host_key_sha256,c.host_key_algorithm,k.id,k.kind,k.ciphertext
FROM ssh_connections c JOIN credentials k ON k.id=c.credential_id WHERE c.id=$1 AND c.host_id=$2`, target.ID, target.HostID).
		Scan(&c.Address, &c.Port, &c.Username, &c.HostKeySHA256, &c.HostKeyAlgorithm, &credential, &c.AuthType, &encrypted)
	if err != nil {
		return result, ErrNotFound
	}
	detail := auth.UserAudit(actor.ID, "requested", "")
	detail.OperationID = auth.AuditOperation(ctx)
	if err := s.audit.AuditEvent(ctx, actor.Username, "ssh.execution.requested", fmt.Sprint(target.ID), detail); err != nil {
		return result, err
	}
	plain, err := s.vault.Open(strconv.FormatInt(int64(credential), 10), encrypted)
	if err != nil {
		return result, err
	}
	defer clear(plain)
	var secret secretData
	if json.Unmarshal(plain, &secret) != nil {
		return result, ErrInvalid
	}
	var dial dialFunc
	if s.gateway != nil {
		dial = func(ctx context.Context, address string, port int) (net.Conn, error) {
			return s.gateway.DialSSHExecution(ctx, actor, target.ID, address, port)
		}
	}
	// The sealed configuration has been copied. Long running commands must not
	// prevent configuration changes; Operation revalidates this fingerprint.
	s.configMu.RUnlock()
	locked = false
	return runIndependentSSHObserved(ctx, c, secret, cwd, command, dial, observe)
}
