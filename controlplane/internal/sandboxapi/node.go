// Package sandboxapi owns the single optional execution node. Sandbox identities
// are never inserted into Agent inventory or accepted as asset credentials.
package sandboxapi

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
	"github.com/naluoxi/opscairn/proto/workspace"
	pb "github.com/naluoxi/opscairn/proto/workspace/v1"
)

var (
	ErrOffline = errors.New("AI Workspace 节点不可用")
	ErrUnknown = errors.New("AI Workspace 执行结果未确认")
)

type Service struct {
	pb.UnimplementedSandboxChannelServer
	db          *sql.DB
	audit       *auth.Service
	authorities *pki.AuthorityManager
	settings    *systemsettings.Service
	sequence    atomic.Uint64
	update      sync.Mutex
	mu          sync.Mutex
	node        *connection
}

func New(db *sql.DB, audit *auth.Service, authorities *pki.AuthorityManager, settings *systemsettings.Service) *Service {
	return &Service{db: db, audit: audit, authorities: authorities, settings: settings}
}

type Status struct {
	Registered bool                `json:"registered"`
	Online     bool                `json:"online"`
	Compatible bool                `json:"compatible"`
	Version    string              `json:"version"`
	Protocol   int                 `json:"protocol"`
	LastSeenAt *time.Time          `json:"last_seen_at,omitempty"`
	Resources  workspace.Resources `json:"resources"`
	Config     workspace.Config    `json:"config"`
}

func (s *Service) load(ctx context.Context) (Status, error) {
	var out Status
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT identity IS NOT NULL,version,protocol,last_seen_at,settings FROM ai_workspace_node WHERE singleton`).Scan(&out.Registered, &out.Version, &out.Protocol, &out.LastSeenAt, &raw)
	if err != nil {
		return out, err
	}
	out.Config = workspace.DefaultConfig()
	if json.Unmarshal(raw, &out.Config) != nil || !out.Config.Valid() {
		return out, systemsettings.ErrInvalid
	}
	out.Compatible = out.Protocol == workspace.Protocol
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := s.node; n != nil {
		out.Online = true
		out.Resources = n.resources
		out.LastSeenAt = new(n.seen)
	}
	return out, nil
}

func (s *Service) Status(ctx context.Context, actor *auth.User) (Status, error) {
	if err := s.settings.CheckAdmin(ctx, actor); err != nil {
		return Status{}, err
	}
	return s.load(ctx)
}

func (s *Service) change(ctx context.Context, actor *auth.User, action, query string, args ...any) error {
	if err := s.settings.CheckAdmin(ctx, actor); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var admin bool
	if err = tx.QueryRowContext(ctx, "SELECT enabled AND role='admin' FROM users WHERE id=$1 FOR SHARE", actor.ID).Scan(&admin); err != nil || !admin {
		return authz.ErrDenied
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows != 1 {
		return systemsettings.ErrConflict
	}
	if err = s.audit.AuditEventInTx(ctx, tx, actor.Username, action, "ai_workspace", auth.UserAudit(actor.ID, "succeeded", "")); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) Configure(ctx context.Context, actor *auth.User, c workspace.Config) (Status, error) {
	if !c.Valid() {
		return Status{}, systemsettings.ErrInvalid
	}
	s.update.Lock()
	defer s.update.Unlock()
	data, _ := json.Marshal(c)
	if err := s.change(ctx, actor, "ai.workspace.settings", "UPDATE ai_workspace_node SET settings=$1 WHERE singleton AND identity IS NOT NULL", data); err != nil {
		return Status{}, err
	}
	s.mu.Lock()
	if n := s.node; n != nil {
		s.configureLocked(n, c)
	}
	s.mu.Unlock()
	return s.load(ctx)
}

func (s *Service) Registration(ctx context.Context, actor *auth.User) (string, time.Time, error) {
	token := "sbx_" + secrets.RandomBase32(32)
	expires := time.Now().UTC().Add(15 * time.Minute)
	err := s.change(ctx, actor, "ai.workspace.registration", "UPDATE ai_workspace_node SET token_hash=$1,expires_at=$2 WHERE singleton", secrets.Hash(token), expires)
	if err != nil {
		return "", time.Time{}, err
	}
	return token, expires, nil
}

// Enroll binds a one-time token to a key generated locally on the node. A
// fresh token can renew that key, never transfer old volumes to another node.
func (s *Service) Enroll(ctx context.Context, in workspace.Enrollment) (workspace.Identity, error) {
	var out workspace.Identity
	key, err := x509.ParsePKIXPublicKey(in.PublicKey)
	pub, ok := key.(*ecdsa.PublicKey)
	if err != nil || !ok || pub.Curve != elliptic.P256() || len(in.Token) != 56 {
		return out, authz.ErrDenied
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	var name string
	err = tx.QueryRowContext(ctx, `UPDATE ai_workspace_node SET token_hash=NULL,expires_at=NULL,
 identity=COALESCE(identity,$2),key_hash=$3 WHERE singleton AND token_hash=$1 AND expires_at>now()
 AND (key_hash IS NULL OR key_hash=$3) RETURNING identity`, secrets.Hash(in.Token), workspace.IdentityPrefix+secrets.RandomHex(16), secrets.Hash(string(in.PublicKey))).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return out, authz.ErrDenied
	}
	if err != nil {
		return out, err
	}
	ca, bundle, err := s.authorities.EnrollmentMaterial(ctx)
	if err != nil {
		return out, err
	}
	cert, err := ca.IssueClientCertForKey(name, pub, time.Now())
	if err != nil {
		return out, err
	}
	if err = s.audit.AuditEventInTx(ctx, tx, name, "ai.workspace.enroll", "ai_workspace", auth.AuditDetail{Outcome: "succeeded"}); err != nil {
		return out, err
	}
	if err = tx.Commit(); err != nil {
		return out, err
	}
	return workspace.Identity{Certificate: cert, TrustBundle: bundle}, nil
}
