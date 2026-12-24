package sshaccess

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"golang.org/x/crypto/ssh"
)

func (s *Service) WithGateway(service *gateway.Service) *Service {
	s.gateway = service
	return s
}

type dialFunc func(context.Context, string, int) (net.Conn, error)

func boundedDial(ctx context.Context, address string, port int, dial dialFunc) (net.Conn, func(), error) {
	if dial == nil {
		return boundedConn(ctx, address, port)
	}
	conn, err := dial(ctx, address, port)
	if err != nil {
		return nil, nil, err
	}
	if err := conn.SetDeadline(time.Now().Add(connectTimeout)); err != nil {
		conn.Close()
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	return conn, func() { stop() }, nil
}

func (s *Service) probePath(ctx context.Context, actor *auth.User, p gateway.Path, address string, port int, preferred string) (*HostKey, error) {
	if s.gateway == nil {
		if !p.Direct() {
			return nil, gateway.ErrInvalid
		}
		return Probe(ctx, address, port, preferred)
	}
	return probeWithDial(ctx, address, port, preferred, func(ctx context.Context, address string, port int) (net.Conn, error) {
		return s.gateway.ProbeDial(ctx, actor, p, address, port)
	})
}

// GatewayClient is injected only into the internal authorized gateway service.
// It authenticates a direct SSH connection without opening a shell session.
func (s *Service) GatewayClient(ctx context.Context, id idgen.ID) (*ssh.Client, error) {
	if s.vault == nil {
		return nil, ErrInvalid
	}
	var c Connection
	var encrypted []byte
	var credentialID idgen.ID
	err := s.db.QueryRowContext(ctx, `SELECT c.address,c.port,c.username,c.host_key_sha256,c.host_key_algorithm,k.id,k.kind,k.ciphertext
FROM ssh_connections c JOIN credentials k ON k.id=c.credential_id JOIN hosts h ON h.id=c.host_id
WHERE c.id=$1 AND h.removed_at IS NULL AND NOT EXISTS(SELECT 1 FROM gateway_paths p WHERE p.ssh_target_id=c.id)`, id).
		Scan(&c.Address, &c.Port, &c.Username, &c.HostKeySHA256, &c.HostKeyAlgorithm, &credentialID, &c.AuthType, &encrypted)
	if err != nil {
		return nil, err
	}
	if err := gateway.ReportCredential(ctx, id, credentialID, c.AuthType); err != nil {
		return nil, err
	}
	return s.pinnedClient(ctx, c, credentialID, encrypted, nil)
}

// pinnedClient does not open a session. Check the same host key before
// authentication whether the server is direct or behind a saved gateway.
func (s *Service) pinnedClient(ctx context.Context, c Connection, credentialID idgen.ID, encrypted []byte, dial dialFunc) (*ssh.Client, error) {
	plain, err := s.vault.Open(strconv.FormatInt(int64(credentialID), 10), encrypted)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	var secret secretData
	if err := json.Unmarshal(plain, &secret); err != nil {
		return nil, err
	}
	method, err := secret.authMethod(c.AuthType)
	if err != nil {
		return nil, err
	}
	conn, stop, err := boundedDial(ctx, c.Address, c.Port, dial)
	if err != nil {
		return nil, err
	}
	defer stop()
	cc, chans, reqs, err := ssh.NewClientConn(conn, net.JoinHostPort(c.Address, strconv.Itoa(c.Port)), &ssh.ClientConfig{
		User: c.Username, Auth: []ssh.AuthMethod{method}, HostKeyAlgorithms: negotiatedHostKeyAlgorithms(c.HostKeyAlgorithm),
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if ssh.FingerprintSHA256(key) != c.HostKeySHA256 {
				return errors.New("SSH 主机指纹变化")
			}
			return nil
		},
	})
	if err != nil {
		conn.Close()
		return nil, errors.New("SSH 握手或认证失败")
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		cc.Close()
		return nil, err
	}
	return ssh.NewClient(cc, chans, reqs), nil
}
