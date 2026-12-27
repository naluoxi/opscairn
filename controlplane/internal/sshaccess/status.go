package sshaccess

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"golang.org/x/crypto/ssh"
)

//go:embed status-linux.sh
var linuxStatusCommand string

const statusOutputLimit = 1 << 20

// StatusSession is separate from the user's interactive terminal. Its lifetime
// is one bounded sample request and it is registered for connection revocation.
type StatusSession struct {
	closer                       *fileCloser
	service                      *Service
	actor                        *auth.User
	host, connection, credential idgen.ID
	authenticationType           string
	snapshot                     auth.AuditDetail
}

func (s *Service) statusAudit(ctx context.Context, actor *auth.User, detail auth.AuditDetail, outcome string) error {
	switch outcome {
	case "requested":
		detail.Outcome = "requested"
	case "completed":
		detail.Outcome = "succeeded"
	default:
		detail.Outcome = "failed"
		if detail.ReasonCode == "" {
			detail.ReasonCode = "operation_failed"
		}
	}
	return s.audit.AuditEvent(ctx, actor.Username, "ssh.status."+outcome, strconv.FormatInt(int64(detail.ConnectionID), 10), detail)
}

func (s *Service) OpenStatus(ctx context.Context, actor *auth.User, host, id idgen.ID) (result *StatusSession, openErr error) {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	if err := s.authorizeSSH(ctx, actor, host, id); err != nil {
		return nil, err
	}
	if s.vault == nil {
		return nil, errors.New("凭据服务不可用")
	}
	var c Connection
	var credentialID idgen.ID
	var encrypted []byte
	var credentialName, hostName string
	err := s.db.QueryRowContext(ctx, `SELECT c.address,c.port,c.username,c.host_key_sha256,c.host_key_algorithm,k.id,k.kind,k.ciphertext,c.name,k.name,h.name
FROM ssh_connections c JOIN credentials k ON k.id=c.credential_id JOIN hosts h ON h.id=c.host_id WHERE c.id=$1 AND c.host_id=$2`, id, host).
		Scan(&c.Address, &c.Port, &c.Username, &c.HostKeySHA256, &c.HostKeyAlgorithm, &credentialID, &c.AuthType, &encrypted, &c.Name, &credentialName, &hostName)
	if err != nil {
		return nil, ErrNotFound
	}
	c.ID, c.HostID = id, host
	snapshot := connectionAudit(actor, c, credentialID, credentialName, hostName)
	sessionID := uuid.NewString()
	snapshot.OperationID = "ssh.status:" + sessionID
	if err := s.statusAudit(ctx, actor, snapshot, "requested"); err != nil {
		return nil, errors.New("SSH 状态请求审计失败，未开始采集")
	}
	defer func() {
		if openErr != nil {
			if errors.Is(openErr, agentapi.ErrAgentUpdating) {
				snapshot.ReasonCode = "agent_updating"
			}
			auditCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := s.statusAudit(auditCtx, actor, snapshot, "failed_or_interrupted"); err != nil {
				openErr = errors.New("SSH 状态失败且结果审计不可用")
			}
		}
	}()
	plain, err := s.vault.Open(strconv.FormatInt(int64(credentialID), 10), encrypted)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	var secret secretData
	if err := json.Unmarshal(plain, &secret); err != nil {
		return nil, errors.New("SSH 凭据格式无效")
	}
	method, err := secret.authMethod(c.AuthType)
	if err != nil {
		return nil, err
	}
	var dial dialFunc
	if s.gateway != nil {
		dial = func(ctx context.Context, address string, port int) (net.Conn, error) {
			return s.gateway.Dial(ctx, actor, "ssh", id, address, port)
		}
	}
	conn, stop, err := boundedDial(ctx, c.Address, c.Port, dial)
	if err != nil {
		return nil, err
	}
	cc, chans, reqs, err := ssh.NewClientConn(conn, net.JoinHostPort(c.Address, strconv.Itoa(c.Port)), &ssh.ClientConfig{
		User: c.Username, Auth: []ssh.AuthMethod{method}, HostKeyAlgorithms: negotiatedHostKeyAlgorithms(c.HostKeyAlgorithm),
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if ssh.FingerprintSHA256(key) != c.HostKeySHA256 {
				return &HostKeyChange{Previous: c.HostKeySHA256, HostKey: HostKey{SHA256: ssh.FingerprintSHA256(key), Algorithm: key.Type()}}
			}
			return nil
		},
	})
	if err != nil {
		stop()
		conn.Close()
		return nil, errors.New("SSH 握手失败，请检查连接与服务器身份")
	}
	client := ssh.NewClient(cc, chans, reqs)
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		stop()
		client.Close()
		return nil, err
	}

	closer := &fileCloser{done: make(chan struct{}), client: client, stop: stop, remove: func() {
		s.mu.Lock()
		delete(s.active[id], sessionID)
		if len(s.active[id]) == 0 {
			delete(s.active, id)
		}
		s.mu.Unlock()
	}}
	s.mu.Lock()
	if s.active[id] == nil {
		s.active[id] = make(map[string]io.Closer)
	}
	s.active[id][sessionID] = closer
	s.mu.Unlock()
	context.AfterFunc(ctx, func() { closer.Close() })
	return &StatusSession{closer: closer, service: s, actor: actor, host: host, connection: id, credential: credentialID, authenticationType: c.AuthType, snapshot: snapshot}, nil
}

func (s *StatusSession) Close() { s.closer.Close() }

func (s *StatusSession) Sample(ctx context.Context) (result *Status, err error) {
	defer func() {
		auditCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		outcome := "completed"
		if err != nil {
			outcome = "failed_or_interrupted"
		}
		if auditErr := s.service.statusAudit(auditCtx, s.actor, s.snapshot, outcome); auditErr != nil {
			result = nil
			err = errors.New("SSH 状态结果审计失败，采集已停止")
		}
	}()
	before, err := readStatusSample(ctx, s.closer.client)
	if err != nil {
		return nil, err
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.closer.done:
		return nil, errors.New("SSH 连接已关闭")
	case <-timer.C:
	}
	after, err := readStatusSample(ctx, s.closer.client)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if err = s.service.authorizeSSH(ctx, s.actor, s.host, s.connection); err != nil {
		return nil, err
	}
	return statusFromSamples(before, after, s.connection)
}

type limitedStatusBuffer struct{ bytes.Buffer }

func (b *limitedStatusBuffer) Write(p []byte) (int, error) {
	if len(p) > statusOutputLimit-b.Len() {
		return 0, errors.New("SSH 状态输出超过上限")
	}
	return b.Buffer.Write(p)
}

func readStatusSample(ctx context.Context, client *ssh.Client) (*linuxSample, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	session, err := client.NewSession()
	if err != nil {
		return nil, errors.New("无法打开 SSH 状态通道")
	}
	defer session.Close()
	// Closing the whole dedicated client releases NewSession/Run on cancellation.
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	var output limitedStatusBuffer
	session.Stdout = &output
	session.Stderr = io.Discard
	if err = session.Run(linuxStatusCommand); err != nil {
		var exit *ssh.ExitError
		if errors.As(err, &exit) && exit.ExitStatus() == 42 {
			return nil, errors.New("当前 SSH 状态仅支持 Linux")
		}
		return nil, errors.New("SSH 状态采集失败")
	}
	return parseLinuxSample(output.String())
}
