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
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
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
	Identity        string              `json:"identity,omitempty"`
	Registered      bool                `json:"registered"`
	Online          bool                `json:"online"`
	Compatible      bool                `json:"compatible"`
	Version         string              `json:"version"`
	Protocol        int                 `json:"protocol"`
	LastSeenAt      *time.Time          `json:"last_seen_at,omitempty"`
	Resources       workspace.Resources `json:"resources"`
	Config          workspace.Config    `json:"config"`
	ConfigRevision  idgen.Long          `json:"config_revision"`
	AppliedRevision *idgen.Long         `json:"applied_revision,omitempty"`
	AppliedConfig   *workspace.Config   `json:"applied_config,omitempty"`
}

func (s *Service) load(ctx context.Context) (Status, error) {
	var out Status
	var raw, applied []byte
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(identity,''),version,protocol,last_seen_at,settings,
 config_revision,applied_revision,applied_settings FROM ai_workspace_node WHERE singleton`).Scan(
		&out.Identity, &out.Version, &out.Protocol, &out.LastSeenAt, &raw,
		&out.ConfigRevision, &out.AppliedRevision, &applied)
	if err != nil {
		return out, err
	}
	out.Config = workspace.DefaultConfig()
	if json.Unmarshal(raw, &out.Config) != nil || !out.Config.Valid() {
		return out, systemsettings.ErrInvalid
	}
	if len(applied) != 0 {
		c := workspace.DefaultConfig()
		if json.Unmarshal(applied, &c) != nil || !c.Valid() {
			return out, systemsettings.ErrInvalid
		}
		out.AppliedConfig = &c
	}
	out.Registered = out.Identity != ""
	out.Compatible = out.Protocol == workspace.Protocol
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := s.node; n != nil && n.identity == out.Identity {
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

// A connected node still participates in CA rotation while draining, waiting
// for configuration or unable to accept new tasks.
func (s *Service) Connected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.node != nil
}

func (s *Service) change(ctx context.Context, actor *auth.User, action string, apply func(*sql.Tx, *auth.AuditDetail) error) error {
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
	detail := auth.UserAudit(actor.ID, "succeeded", "")
	if err = apply(tx, &detail); err != nil {
		return err
	}
	if err = s.audit.AuditEventInTx(ctx, tx, actor.Username, action, "ai_workspace", detail); err != nil {
		return err
	}
	return tx.Commit()
}

func updateNode(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows != 1 {
		return systemsettings.ErrConflict
	}
	return nil
}

// Revoke retires exactly the identity the administrator confirmed. New
// enrollment generates a new certificate subject even if the key is reused.
func (s *Service) Revoke(ctx context.Context, actor *auth.User, identity string) error {
	if identity == "" {
		return systemsettings.ErrInvalid
	}
	s.update.Lock()
	defer s.update.Unlock()
	err := s.change(ctx, actor, "ai.workspace.revoke", func(tx *sql.Tx, detail *auth.AuditDetail) error {
		detail.WorkspaceIdentity = identity
		if err := updateNode(ctx, tx, `UPDATE ai_workspace_node SET
 identity=NULL,key_hash=NULL,token_hash=NULL,expires_at=NULL,version='',protocol=0,last_seen_at=NULL,
 config_revision=config_revision+1,applied_revision=NULL,applied_settings=NULL,
 trust_revision=0,certificate_ca_id=NULL,certificate_not_after=NULL,
 renewal_previous=NULL,renewal_ca_id=NULL,renewal_pem=NULL WHERE singleton AND identity=$1`, identity); err != nil {
			return err
		}
		// Never forward a retired node's volume IDs or pending deletions to
		// its replacement. Chat history and exported attachments live separately.
		_, err := tx.ExecContext(ctx, "DELETE FROM ai_workspace_volumes")
		return err
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	if n := s.node; n != nil && n.identity == identity {
		s.node = nil
		n.close()
	}
	s.mu.Unlock()
	return nil
}

func (s *Service) Configure(ctx context.Context, actor *auth.User, c workspace.Config, revision idgen.Long) (Status, error) {
	if !c.Valid() || revision < 1 {
		return Status{}, systemsettings.ErrInvalid
	}
	s.update.Lock()
	defer s.update.Unlock()
	// A stale settings client must not reset network restrictions by omission.
	data, _ := json.Marshal(c)
	err := s.change(ctx, actor, "ai.workspace.settings", func(tx *sql.Tx, _ *auth.AuditDetail) error {
		return updateNode(ctx, tx, `UPDATE ai_workspace_node
 SET settings=$1,config_revision=config_revision+1
 WHERE singleton AND identity IS NOT NULL AND config_revision=$2
 AND ($3 OR NOT (settings ? 'network'))`, data, revision, c.Network != nil)
	})
	if err != nil {
		return Status{}, err
	}
	s.mu.Lock()
	if n := s.node; n != nil {
		s.configureLocked(n, c, revision+1)
	}
	s.mu.Unlock()
	return s.load(ctx)
}

func (s *Service) Registration(ctx context.Context, actor *auth.User) (string, time.Time, error) {
	token := "sbx_" + secrets.RandomBase32(32)
	expires := time.Now().UTC().Add(15 * time.Minute)
	err := s.change(ctx, actor, "ai.workspace.registration", func(tx *sql.Tx, _ *auth.AuditDetail) error {
		return updateNode(ctx, tx, "UPDATE ai_workspace_node SET token_hash=$1,expires_at=$2 WHERE singleton", secrets.Hash(token), expires)
	})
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
	ca, bundle, err := s.authorities.WorkspaceEnrollmentMaterial(ctx, tx)
	if err != nil {
		return out, err
	}
	var name string
	err = tx.QueryRowContext(ctx, `UPDATE ai_workspace_node SET token_hash=NULL,expires_at=NULL,
 trust_revision=0,certificate_ca_id=NULL,certificate_not_after=NULL,
 renewal_previous=NULL,renewal_ca_id=NULL,renewal_pem=NULL,
 identity=COALESCE(identity,$2),key_hash=$3 WHERE singleton AND token_hash=$1 AND expires_at>now()
 AND (key_hash IS NULL OR key_hash=$3) RETURNING identity`, secrets.Hash(in.Token), workspace.IdentityPrefix+secrets.RandomHex(16), secrets.Hash(string(in.PublicKey))).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return out, authz.ErrDenied
	}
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
