package sshaccess

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

var ErrTargetChanged = errors.New("SSH 连接配置已变化，请核对后重新发起复制")

type fileCloser struct {
	done   chan struct{}
	once   sync.Once
	client *ssh.Client
	stop   func()
	remove func()
}

func (f *fileCloser) Close() error {
	f.once.Do(func() {
		close(f.done)
		f.stop()
		f.client.Close()
		f.remove()
	})
	return nil
}

// OpenFiles uses the selected saved target, its pin and configured gateway.
// It does not fall back to another account, connection or shell commands.
func (s *Service) OpenFiles(ctx context.Context, actor *auth.User, host, id idgen.ID, listing bool) (*sftp.Client, io.Closer, error) {
	return s.OpenFilesWithAudit(ctx, actor, host, id, listing, "", nil)
}

// before runs with the actual credential selected, before it is used remotely.
func (s *Service) OpenFilesWithAudit(ctx context.Context, actor *auth.User, host, id idgen.ID, listing bool, expectedFingerprint string, before func(auth.AuditDetail) error) (*sftp.Client, io.Closer, error) {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	if err := s.authorizeSSH(ctx, actor, host, id); err != nil {
		return nil, nil, err
	}
	if s.vault == nil {
		return nil, nil, errors.New("凭据服务不可用")
	}
	var c Connection
	var credentialID idgen.ID
	var encrypted []byte
	var credentialName, hostName, signature string
	err := s.db.QueryRowContext(ctx, `SELECT c.address,c.port,c.username,c.host_key_sha256,c.host_key_algorithm,k.id,k.kind,k.ciphertext,c.name,k.name,h.name,CASE WHEN $3 THEN row_to_json(c)::text ELSE '' END
FROM ssh_connections c JOIN credentials k ON k.id=c.credential_id JOIN hosts h ON h.id=c.host_id WHERE c.id=$1 AND c.host_id=$2`, id, host, expectedFingerprint != "").
		Scan(&c.Address, &c.Port, &c.Username, &c.HostKeySHA256, &c.HostKeyAlgorithm, &credentialID, &c.AuthType, &encrypted, &c.Name, &credentialName, &hostName, &signature)
	if err != nil {
		return nil, nil, ErrNotFound
	}
	// Verify the same saved row whose address, account, credential ID and
	// pinned host key are used below, even when another Panel edits the row.
	if expectedFingerprint != "" {
		actual, err := s.executionFingerprint(ctx, actor, id, c.Address, c.Port, signature)
		if err != nil {
			return nil, nil, err
		}
		if actual != expectedFingerprint {
			return nil, nil, ErrTargetChanged
		}
	}
	if before != nil {
		c.ID, c.HostID = id, host
		if err := before(connectionAudit(actor, c, credentialID, credentialName, hostName)); err != nil {
			return nil, nil, err
		}
	}
	plain, err := s.vault.Open(strconv.FormatInt(int64(credentialID), 10), encrypted)
	if err != nil {
		return nil, nil, err
	}
	defer clear(plain)
	var secret secretData
	if err := json.Unmarshal(plain, &secret); err != nil {
		return nil, nil, errors.New("SSH 凭据格式无效")
	}
	method, err := secret.authMethod(c.AuthType)
	if err != nil {
		return nil, nil, err
	}
	var dial dialFunc
	if s.gateway != nil {
		dial = func(ctx context.Context, address string, port int) (net.Conn, error) {
			return s.gateway.Dial(ctx, actor, "ssh", id, address, port)
		}
	}
	conn, stop, err := boundedDial(ctx, c.Address, c.Port, dial)
	if err != nil {
		return nil, nil, err
	}
	if listing {
		conn = &fileReadLimit{Conn: conn, remaining: 16 << 20}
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
		return nil, nil, errors.New("SSH 握手失败，请检查连接与服务器身份")
	}
	client := ssh.NewClient(cc, chans, reqs)
	if err := conn.SetDeadline(time.Time{}); err != nil {
		stop()
		client.Close()
		return nil, nil, err
	}
	sessionID := uuid.NewString()
	closer := &fileCloser{done: make(chan struct{}), client: client, stop: stop, remove: func() {
		s.mu.Lock()
		delete(s.active[id], sessionID)
		if len(s.active[id]) == 0 {
			delete(s.active, id)
		}
		s.mu.Unlock()
	}}
	initializeTimer := time.AfterFunc(connectTimeout, func() { client.Close() })
	files, err := sftp.NewClient(client)
	initializeTimer.Stop()
	if err != nil {
		closer.Close()
		return nil, nil, errors.New("目标不支持 SFTP 或文件通道初始化失败")
	}
	s.mu.Lock()
	if s.active[id] == nil {
		s.active[id] = make(map[string]io.Closer)
	}
	s.active[id][sessionID] = closer
	s.mu.Unlock()
	context.AfterFunc(ctx, func() { closer.Close() })
	go closer.keepalive()
	return files, closer, nil
}

func (f *fileCloser) keepalive() {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	defer f.Close()
	for {
		select {
		case <-f.done:
			return
		case <-ticker.C:
			response := make(chan error, 1)
			go func() {
				_, _, err := f.client.SendRequest("keepalive@opscairn", true, nil)
				response <- err
			}()
			timeout := time.NewTimer(5 * time.Second)
			select {
			case err := <-response:
				timeout.Stop()
				if err != nil {
					return
				}
			case <-timeout.C:
				return
			case <-f.done:
				timeout.Stop()
				return
			}
		}
	}
}

// Cap total incoming enumeration bytes, not only individual SFTP packets.
// Transfer streams use the separate explicit per-file size limit instead.
type fileReadLimit struct {
	net.Conn
	remaining int64
}

func (c *fileReadLimit) Read(p []byte) (int, error) {
	if c.remaining <= 0 {
		return 0, errors.New("目录数据超过读取预算，请选择更具体的目录")
	}
	if int64(len(p)) > c.remaining {
		p = p[:int(c.remaining)]
	}
	n, err := c.Conn.Read(p)
	c.remaining -= int64(n)
	return n, err
}
