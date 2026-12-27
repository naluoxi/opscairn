package sshaccess

import (
	"context"
	"io"
	"net"
	"net/netip"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"golang.org/x/crypto/ssh"
)

// DialForwardTCP can only open a direct-tcpip channel to the exact endpoint
// authorized by grant. It never lends the authenticated SSH client to callers.
func (s *Service) DialForwardTCP(ctx context.Context, actor *auth.User, host, id idgen.ID, binding, address string, port int, grant func(context.Context, string, int) error) (net.Conn, error) {
	ip, err := netip.ParseAddr(address)
	if err != nil || ip.Zone() != "" || ip.Unmap().String() != address || port < 1 || port > 65535 || grant == nil {
		return nil, ErrInvalid
	}
	check := func(ctx context.Context) error { return grant(ctx, address, port) }
	client, err := s.boundClient(ctx, actor, host, id, binding, "ssh.forward", check)
	if err != nil {
		return nil, err
	}
	return gateway.DialDirectTCPIP(ctx, client, address, port)
}

// boundClient owns one upstream connection, pinned to a specific trust
// version. Callers expose only the authorized channel to the gateway.
func (s *Service) boundClient(ctx context.Context, actor *auth.User, host, id idgen.ID, binding, action string, check func(context.Context) error) (_ *ssh.Client, err error) {
	if actor == nil || actor.ID <= 0 || host <= 0 || id <= 0 || binding == "" || check == nil || s.gateway == nil || s.vault == nil || s.audit == nil {
		return nil, ErrDenied
	}
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	if err := s.authorizeSSH(ctx, actor, host, id); err != nil {
		return nil, err
	}
	if err := check(ctx); err != nil {
		return nil, err
	}
	var c Connection
	var credential idgen.ID
	var encrypted []byte
	var credentialName, hostName string
	err = s.db.QueryRowContext(ctx, `SELECT c.name,c.address,c.port,c.username,c.host_key_sha256,c.host_key_algorithm,k.id,k.kind,k.ciphertext,k.name,h.name
FROM ssh_connections c JOIN credentials k ON k.id=c.credential_id JOIN hosts h ON h.id=c.host_id
WHERE c.id=$1 AND c.host_id=$2 AND c.trust_version::text=$3 AND h.removed_at IS NULL`, id, host, binding).
		Scan(&c.Name, &c.Address, &c.Port, &c.Username, &c.HostKeySHA256, &c.HostKeyAlgorithm, &credential, &c.AuthType, &encrypted, &credentialName, &hostName)
	if err != nil {
		return nil, ErrNotFound
	}
	c.ID, c.HostID = id, host
	detail := connectionAudit(actor, c, credential, credentialName, hostName)
	detail.Outcome, detail.SessionID = "requested", uuid.NewString()
	detail.OperationID = auth.AuditOperation(ctx)
	auditCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = s.audit.AuditEvent(auditCtx, actor.Username, action+".requested", strconv.FormatInt(int64(id), 10), detail)
	cancel()
	if err != nil {
		return nil, auth.ErrAuditUnavailable
	}
	defer func() { s.recordCredentialFailure(actor, action, id, detail, &err) }()
	client, err := s.pinnedClient(ctx, c, credential, encrypted, func(ctx context.Context, address string, port int) (net.Conn, error) {
		return s.gateway.DialBoundSSH(ctx, actor, id, address, port, binding)
	})
	if err != nil {
		return nil, err
	}
	// Recheck after SSH authentication and before opening any channel.
	if err := s.authorizeSSH(ctx, actor, host, id); err != nil {
		client.Close()
		return nil, err
	}
	if err := check(ctx); err != nil {
		client.Close()
		return nil, err
	}
	s.mu.Lock()
	if s.active[id] == nil {
		s.active[id] = make(map[string]io.Closer)
	}
	s.active[id][detail.SessionID] = client
	s.mu.Unlock()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	go func() {
		_ = client.Wait()
		stop()
		s.mu.Lock()
		delete(s.active[id], detail.SessionID)
		if len(s.active[id]) == 0 {
			delete(s.active, id)
		}
		s.mu.Unlock()
	}()
	return client, nil
}
