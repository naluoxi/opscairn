// Package operation coordinates authorized structured operations. Service
// handles fixed metadata reads; ExecutionService owns sealed decisions, approval,
// execution sessions and durable results for AI execution tools.
package operation

import (
	"context"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type Service struct {
	access   *authz.Service
	audit    *auth.Service
	database *dbworkspace.Service
	docker   *dockerReader
}

func NewReadService(access *authz.Service, audit *auth.Service, database *dbworkspace.Service) *Service {
	return &Service{access: access, audit: audit, database: database}
}

func (s *Service) DatabaseMetadata(ctx context.Context, actor *auth.User, id idgen.ID, kind, schema, table string) (dbworkspace.Result, error) {
	return s.DatabaseMetadataForSession(ctx, actor, "", id, kind, schema, table)
}

func (s *Service) DatabaseMetadataForSession(ctx context.Context, actor *auth.User, token string, id idgen.ID, kind, schema, table string) (dbworkspace.Result, error) {
	return s.databaseMetadata(ctx, actor, token, nil, id, kind, schema, table)
}

// DatabaseMetadataDirect uses the same fixed catalog reads under a live
// resource-bound grant. The caller supplies no browser session credentials.
func (s *Service) DatabaseMetadataDirect(ctx context.Context, actor *auth.User, check func(context.Context) error, id idgen.ID, kind, schema, table string) (dbworkspace.Result, error) {
	if actor == nil || check == nil || check(ctx) != nil {
		return dbworkspace.Result{}, authz.ErrDenied
	}
	return s.databaseMetadata(ctx, actor, "", check, id, kind, schema, table)
}

func (s *Service) databaseMetadata(ctx context.Context, actor *auth.User, token string, check func(context.Context) error, id idgen.ID, kind, schema, table string) (dbworkspace.Result, error) {
	allowed, err := s.access.CanAccessDatabase(ctx, actor, id, false)
	if err != nil {
		return dbworkspace.Result{}, err
	}
	if !allowed {
		return dbworkspace.Result{}, authz.ErrDenied
	}
	if kind != "schemas" && kind != "tables" && kind != "columns" {
		return dbworkspace.Result{}, dbworkspace.ErrInvalid
	}
	if auth.AuditOperation(ctx) == "" {
		ctx = auth.WithAuditOperation(ctx, auth.NewAuditOperation("metadata"))
	}
	if err := s.audit.AuditEvent(ctx, actor.Username, "operation.database.metadata.read", fmt.Sprint(id), callAudit(ctx, actor.ID, "requested", "kind="+kind)); err != nil {
		return dbworkspace.Result{}, err
	}
	// Database Workspace owns credentials, gateways, fixed statements,
	// read-only transaction, quotas and its final permission recheck.
	if check != nil {
		return s.database.MetadataDirect(ctx, actor, check, id, kind, schema, table)
	}
	return s.database.MetadataForSession(ctx, actor, token, id, kind, schema, table)
}
