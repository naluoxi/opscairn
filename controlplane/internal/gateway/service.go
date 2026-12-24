// Package gateway supplies administrator-bound internal paths to authorized
// resource services. It never exposes an arbitrary-address proxy to clients.
package gateway

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"golang.org/x/crypto/ssh"
)

var ErrInvalid = errors.New("网关路径无效：请选择直连网关，目标须为明确的 IP 和端口")

type Path struct {
	SSH   idgen.ID `json:"ssh_connection_id"`
	Agent idgen.ID `json:"agent_host_id"`
}

func (p Path) Direct() bool {
	return p.SSH == 0 && p.Agent == 0
}

type Choice struct {
	Path
	Name      string `json:"name"`
	Available bool   `json:"available"`
}

type Service struct {
	db     *sql.DB
	access *authz.Service
	audit  *auth.Service
	hub    *agentapi.Hub
	ssh    func(context.Context, idgen.ID) (*ssh.Client, error)
	slots  chan struct{}
}

func New(db *sql.DB, access *authz.Service, audit *auth.Service, hub *agentapi.Hub, connector func(context.Context, idgen.ID) (*ssh.Client, error)) *Service {
	return &Service{db: db, access: access, audit: audit, hub: hub, ssh: connector, slots: make(chan struct{}, 64)}
}

func pathColumn(kind string) (string, error) {
	switch kind {
	case "ssh":
		return "ssh_target_id", nil
	case "database":
		return "database_target_id", nil
	default:
		return "", ErrInvalid
	}
}

func (s *Service) Get(ctx context.Context, kind string, id idgen.ID) (Path, error) {
	if kind == "rdp" || kind == "vnc" {
		var p Path
		err := s.db.QueryRowContext(ctx, "SELECT COALESCE(ssh_gateway_id,0),COALESCE(agent_gateway_host_id,0) FROM "+kind+"_desktops WHERE id=$1", id).Scan(&p.SSH, &p.Agent)
		return p, err
	}
	column, err := pathColumn(kind)
	if err != nil {
		return Path{}, err
	}
	var p Path
	err = s.db.QueryRowContext(ctx, "SELECT COALESCE(ssh_gateway_id,0),COALESCE(agent_gateway_host_id,0) FROM gateway_paths WHERE "+column+"=$1", id).Scan(&p.SSH, &p.Agent)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return p, err
}

// Save is called inside the target configuration transaction, after its own
// administrator check. Path edits and target edits commit or roll back together.
func (s *Service) Save(ctx context.Context, tx *sql.Tx, kind string, id idgen.ID, p Path, address string, port int) error {
	column, err := pathColumn(kind)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(140017056)"); err != nil {
		return err
	}
	if err = s.validate(ctx, tx, p, address, port); err != nil {
		return err
	}
	if p.SSH == id && kind == "ssh" {
		return ErrInvalid
	}
	if !p.Direct() && kind == "ssh" {
		var used bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM gateway_paths WHERE ssh_gateway_id=$1)", id).Scan(&used); err != nil {
			return err
		}
		if used {
			return errors.New("此连接已作为 SSH 网关，不能再绑定上游网关")
		}
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM gateway_paths WHERE "+column+"=$1", id); err != nil {
		return err
	}
	if p.Direct() {
		return nil
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO gateway_paths("+column+",ssh_gateway_id,agent_gateway_host_id) VALUES($1,NULLIF($2::bigint,0),NULLIF($3::bigint,0))", id, p.SSH, p.Agent)
	return err
}

type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Service) validate(ctx context.Context, q querier, p Path, address string, port int) error {
	if p.Direct() {
		return nil
	}
	if (p.SSH != 0 && p.Agent != 0) || p.SSH < 0 || p.Agent < 0 || net.ParseIP(address) == nil || port < 1 || port > 65535 {
		return ErrInvalid
	}
	var valid bool
	if p.SSH != 0 {
		err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ssh_connections c JOIN hosts h ON h.id=c.host_id
WHERE c.id=$1 AND h.removed_at IS NULL AND NOT EXISTS(SELECT 1 FROM gateway_paths p WHERE p.ssh_target_id=c.id))`, p.SSH).Scan(&valid)
		if err != nil {
			return err
		}
	} else {
		err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM agents a JOIN hosts h ON h.id=a.host_id WHERE a.host_id=$1 AND a.revoked_at IS NULL AND h.removed_at IS NULL)", p.Agent).Scan(&valid)
		if err != nil {
			return err
		}
	}
	if !valid {
		return ErrInvalid
	}
	return nil
}

func (s *Service) Choices(ctx context.Context, user *auth.User) ([]Choice, error) {
	admin, err := s.access.IsAdmin(ctx, user)
	if err != nil || !admin {
		return nil, authz.ErrDenied
	}
	out := []Choice{}
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,h.name || ' / ' || c.name FROM ssh_connections c JOIN hosts h ON h.id=c.host_id
WHERE h.removed_at IS NULL AND NOT EXISTS(SELECT 1 FROM gateway_paths p WHERE p.ssh_target_id=c.id) ORDER BY h.name,c.name`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		c := Choice{Available: true}
		if err := rows.Scan(&c.SSH, &c.Name); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rows, err = s.db.QueryContext(ctx, `SELECT h.id,h.name,a.id FROM hosts h JOIN LATERAL
(SELECT id FROM agents WHERE host_id=h.id AND revoked_at IS NULL ORDER BY created_at DESC,id DESC LIMIT 1) a ON true WHERE h.removed_at IS NULL ORDER BY h.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c Choice
		var agent string
		if err := rows.Scan(&c.Agent, &c.Name, &agent); err != nil {
			return nil, err
		}
		c.Available = s.hub != nil && s.hub.SupportsTunnel(agent) && !s.hub.Updating(agent)
		out = append(out, c)
	}
	return out, rows.Err()
}

// ProbeDial is only for administrator configuration and identity probes.
func (s *Service) ProbeDial(ctx context.Context, user *auth.User, p Path, address string, port int) (net.Conn, error) {
	admin, err := s.access.IsAdmin(ctx, user)
	if err != nil || !admin {
		return nil, authz.ErrDenied
	}
	if err := s.validate(ctx, s.db, p, address, port); err != nil {
		return nil, err
	}
	if p.Direct() {
		return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(address, strconv.Itoa(port)))
	}
	detail := auth.AuditDetail{}
	return s.dialAudited(ctx, user, "gateway.probe", fmt.Sprint(p), p, &detail, address, port)
}

// CheckDatabaseAdmission checks a new operation on an already authorized,
// pinned connection. The flow watcher must continue to permit cleanup and
// in-flight replies while new operations are blocked.
func (s *Service) CheckDatabaseAdmission(ctx context.Context, actor *auth.User, id idgen.ID) error {
	if actor == nil || actor.ID <= 0 {
		return authz.ErrDenied
	}
	p, err := s.Get(ctx, "database", id)
	if err != nil || p.Agent == 0 {
		return err
	}
	if s.hub == nil {
		return ErrInvalid
	}
	agent, err := s.agent(ctx, p.Agent)
	if err != nil {
		return err
	}
	if !s.hub.Updating(agent) {
		return nil
	}
	detail := auth.AuditDetail{
		ActorType: "user", ActorID: actor.ID, ResourceType: "gateway",
		HostID: p.Agent, AgentID: agent, AuthenticationType: "agent_identity",
	}
	return s.denyUpdating(ctx, actor, "gateway.open", gatewayTarget("database", id), detail)
}

func (s *Service) target(ctx context.Context, user *auth.User, kind string, id idgen.ID, address string, port int, binding string) (string, Path, error) {
	var allowed bool
	var err error
	var savedAddress string
	var savedPort int
	var signature string
	var p Path
	lookupKind := kind
	if kind == "ssh-execution" {
		lookupKind = "ssh"
	}
	if lookupKind == "ssh" {
		var host idgen.ID
		// Read the saved route together with its trust version. An update
		// between two queries must not redirect a previously selected target.
		err = s.db.QueryRowContext(ctx, `SELECT c.host_id,c.address,c.port,row_to_json(c)::text,
COALESCE(p.ssh_gateway_id,0),COALESCE(p.agent_gateway_host_id,0)
FROM ssh_connections c LEFT JOIN gateway_paths p ON p.ssh_target_id=c.id
WHERE c.id=$1 AND ($2='' OR c.trust_version::text=$2)`, id, binding).
			Scan(&host, &savedAddress, &savedPort, &signature, &p.SSH, &p.Agent)
		if err == nil {
			allowed, err = s.access.CanUseSSH(ctx, user, host, id)
		}
	} else if kind == "rdp" || kind == "vnc" {
		var host idgen.ID
		err = s.db.QueryRowContext(ctx, "SELECT host_id,address,port,version::text FROM "+kind+"_desktops WHERE id=$1", id).Scan(&host, &savedAddress, &savedPort, &signature)
		if err == nil {
			action := authz.RDPDesktop
			if kind == "vnc" {
				action = authz.VNCDesktop
			}
			allowed, err = s.access.CanUseDesktop(ctx, user, host, id, action)
		}
	} else if kind == "database" {
		err = s.db.QueryRowContext(ctx, "SELECT address,port,row_to_json(c)::text FROM database_connections c WHERE id=$1 AND NOT archived", id).Scan(&savedAddress, &savedPort, &signature)
		if err == nil {
			allowed, err = s.access.CanAccessDatabase(ctx, user, id, false)
		}
	} else {
		return "", Path{}, ErrInvalid
	}
	if err != nil {
		return "", Path{}, err
	}
	if !allowed {
		return "", Path{}, authz.ErrDenied
	}
	if savedAddress != address || savedPort != port {
		return "", Path{}, ErrInvalid
	}
	if lookupKind != "ssh" {
		p, err = s.Get(ctx, lookupKind, id)
		if err != nil {
			return "", p, err
		}
	}
	if err := s.validate(ctx, s.db, p, address, port); err != nil {
		return "", p, err
	}
	if p.SSH != 0 {
		var gatewaySignature string
		err = s.db.QueryRowContext(ctx, "SELECT row_to_json(c)::text FROM ssh_connections c WHERE id=$1", p.SSH).Scan(&gatewaySignature)
		signature += gatewaySignature
	}
	if p.Agent != 0 {
		var agent string
		agent, err = s.agent(ctx, p.Agent)
		signature += agent
	}
	return signature + fmt.Sprint(p), p, err
}

// The execution signature binds the authorized SSH connection and its saved path.
func (s *Service) SSHExecutionSignature(ctx context.Context, actor *auth.User, id idgen.ID, address string, port int) (string, error) {
	signature, _, err := s.target(ctx, actor, "ssh-execution", id, address, port, "")
	return signature, err
}

func (s *Service) DialSSHExecution(ctx context.Context, actor *auth.User, id idgen.ID, address string, port int) (net.Conn, error) {
	return s.Dial(ctx, actor, "ssh-execution", id, address, port)
}

// Dial accepts only the exact endpoint of a currently authorized saved resource.
// The watcher closes an existing flow on revoked access or changed configuration.
func (s *Service) Dial(ctx context.Context, user *auth.User, kind string, id idgen.ID, address string, port int) (net.Conn, error) {
	return s.dialSaved(ctx, user, kind, id, address, port, "")
}

// DialBoundSSH also requires the trust version selected by the SSH client.
func (s *Service) DialBoundSSH(ctx context.Context, user *auth.User, id idgen.ID, address string, port int, binding string) (net.Conn, error) {
	if binding == "" {
		return nil, ErrInvalid
	}
	return s.dialSaved(ctx, user, "ssh", id, address, port, binding)
}

func (s *Service) dialSaved(ctx context.Context, user *auth.User, kind string, id idgen.ID, address string, port int, binding string) (net.Conn, error) {
	signature, p, err := s.target(ctx, user, kind, id, address, port, binding)
	if err != nil {
		return nil, err
	}
	if p.Direct() {
		return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(address, strconv.Itoa(port)))
	}
	detail := auth.AuditDetail{}
	if kind == "rdp" || kind == "vnc" {
		var name string
		if err := s.db.QueryRowContext(ctx, "SELECT h.name FROM "+kind+"_desktops d JOIN hosts h ON h.id=d.host_id WHERE d.id=$1", id).Scan(&name); err != nil {
			return nil, err
		}
		if kind == "vnc" {
			detail.ResourceContext = "VNC · " + name
		} else {
			detail.ResourceContext = "RDP · " + name
		}
	} else if kind == "database" {
		var name string
		if err := s.db.QueryRowContext(ctx, "SELECT name FROM database_connections WHERE id=$1", id).Scan(&name); err != nil {
			return nil, err
		}
		detail.ResourceContext = "数据库 · " + name
	} else {
		var name string
		if err := s.db.QueryRowContext(ctx, "SELECT name FROM ssh_connections WHERE id=$1", id).Scan(&name); err != nil {
			return nil, err
		}
		detail.ResourceContext = "SSH · " + name
	}
	conn, err := s.dialAudited(ctx, user, "gateway.open", gatewayTarget(kind, id), p, &detail, address, port)
	if err != nil {
		return nil, err
	}
	next, _, err := s.target(ctx, user, kind, id, address, port, binding)
	if err != nil || next != signature {
		conn.Close()
		return nil, errors.New("建立通道期间授权或路径已变化")
	}
	wrapped := &watchedConn{Conn: conn, done: make(chan struct{})}
	go func() {
		defer func() {
			// Close first; slow/unavailable end-audit must never extend access.
			wrapped.Close()
			auditCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			detail.Outcome = "unknown"
			if err := s.audit.AuditEvent(auditCtx, user.Username, "gateway.close", gatewayTarget(kind, id), detail); err != nil {
				log.Printf("[gateway] close audit failed kind=%s resource_id=%d", kind, id)
			}
		}()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-wrapped.done:
				return
			case <-ticker.C:
				checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				next, _, err := s.target(checkCtx, user, kind, id, address, port, binding)
				cancel()
				if err != nil || next != signature {
					return
				}
			}
		}
	}()
	return wrapped, nil
}

type watchedConn struct {
	net.Conn
	done chan struct{}
	once sync.Once
}

func (c *watchedConn) Close() error {
	c.once.Do(func() {
		close(c.done)
		c.Conn.Close()
	})
	return nil
}
func (c *watchedConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Close()
}

func (s *Service) agent(ctx context.Context, host idgen.ID) (string, error) {
	var agent string
	err := s.db.QueryRowContext(ctx, "SELECT a.id FROM agents a JOIN hosts h ON h.id=a.host_id WHERE a.host_id=$1 AND a.revoked_at IS NULL AND h.removed_at IS NULL ORDER BY a.created_at DESC,a.id DESC LIMIT 1", host).Scan(&agent)
	return agent, err
}
