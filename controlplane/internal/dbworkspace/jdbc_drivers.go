package dbworkspace

import (
	"context"
	"errors"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

var ErrJDBCAdmission = errors.New("此 JDBC 连接尚不可执行")

type JDBCDriver struct {
	ID          string   `json:"id"`
	Engine      string   `json:"engine"`
	Version     string   `json:"version"`
	Status      string   `json:"status"`
	Licenses    []string `json:"licenses"`
	Executable  bool     `json:"executable"`
	CanDownload bool     `json:"can_download"`
}

func (s *Service) WithJDBCDrivers(store *jdbcworker.Store) *Service {
	s.jdbcDrivers = store
	return s
}

func selectedJDBCRelease(engine, id string) (jdbcworker.DriverRelease, error) {
	for _, release := range jdbcworker.Catalog() {
		if release.ID == id && release.Engine == engine {
			return release, nil
		}
	}
	return jdbcworker.DriverRelease{}, ErrInvalid
}

func (s *Service) JDBCDrivers(ctx context.Context, actor *auth.User) ([]JDBCDriver, error) {
	if !s.Enabled() {
		return nil, ErrUnavailable
	}
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	items := []JDBCDriver{}
	for _, release := range jdbcworker.Catalog() {
		item := JDBCDriver{ID: release.ID, Engine: release.Engine, Version: release.Version, Status: "missing", Licenses: []string{}, CanDownload: s.jdbcDrivers != nil}
		for _, artifact := range release.Artifacts {
			item.Licenses = append(item.Licenses, artifact.License)
		}
		if s.jdbcDrivers != nil {
			if _, err := s.jdbcDrivers.Available(release.ID); err == nil {
				item.Status = "installed"
				item.Executable = s.jdbcManualEnabled(Connection{Engine: release.Engine, OracleMode: "thin", JDBCDriverID: release.ID})
			} else if errors.Is(err, jdbcworker.ErrDriverIntegrity) {
				item.Status = "damaged"
			}
		}
		items = append(items, item)
	}
	return items, nil
}

func (s *Service) validDriverAdmin(ctx context.Context, actor *auth.User, token string) bool {
	if actor == nil || actor.ID <= 0 || token == "" {
		return false
	}
	var valid bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
        SELECT 1 FROM sessions s JOIN users u ON u.id=s.user_id
        WHERE s.id=$1 AND u.id=$2 AND s.revoked_at IS NULL
        AND s.expires_at>now() AND u.enabled AND u.role='admin')`, secrets.Hash(token), actor.ID).Scan(&valid)
	return err == nil && valid
}

// InstallJDBCDriver handles only a maintained catalog ID. It does not open any
// target database, modify a connection, run a POM or restart a worker. The same
// explicit action can repair a damaged package without touching active handles.
func (s *Service) InstallJDBCDriver(ctx context.Context, actor *auth.User, token, id string) error {
	return s.InstallAuthorizedJDBCDriver(ctx, actor, id, func(ctx context.Context) error {
		if !s.validDriverAdmin(ctx, actor, token) {
			return authz.ErrDenied
		}
		return nil
	})
}

// InstallAuthorizedJDBCDriver uses a live session or scoped tool grant.
func (s *Service) InstallAuthorizedJDBCDriver(ctx context.Context, actor *auth.User, id string, check func(context.Context) error) (operationErr error) {
	valid := func(ctx context.Context) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if check == nil || check(ctx) != nil {
			return authz.ErrDenied
		}
		return nil
	}
	if !s.Enabled() || s.jdbcDrivers == nil {
		return ErrUnavailable
	}
	var release jdbcworker.DriverRelease
	for _, item := range jdbcworker.Catalog() {
		if item.ID == id {
			release = item
			break
		}
	}
	if release.ID == "" {
		return ErrInvalid
	}
	if valid(ctx) != nil {
		return authz.ErrDenied
	}
	select {
	case s.driverDownloads <- struct{}{}:
		defer func() { <-s.driverDownloads }()
	default:
		return ErrBusy
	}
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	detail := auth.AuditDetail{ActorType: "user", ActorID: actor.ID, ResourceType: "system_setting", ResourceName: release.ID, Outcome: "requested"}
	detail.OperationID = auth.AuditOperation(ctx)
	if detail.OperationID == "" {
		detail.OperationID = auth.NewAuditOperation("driver")
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "database.driver.install", release.ID, detail); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	defer func() {
		detail.Outcome = "succeeded"
		action := "database.driver.install"
		if operationErr != nil {
			detail.Outcome, detail.ReasonCode = "failed", "operation_failed"
			action += ".failed"
			if errors.Is(operationErr, authz.ErrDenied) {
				detail.Outcome, detail.ReasonCode = "denied", "access_denied"
				action = "database.driver.install.denied"
			}
		}
		auditCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := s.audit.AuditEvent(auditCtx, actor.Username, action, release.ID, detail); err != nil {
			operationErr = auth.ErrAuditUnavailable
		}
	}()
	work, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-finished:
				return
			case <-work.Done():
				return
			case <-ticker.C:
				if valid(work) != nil {
					cancel()
					return
				}
			}
		}
	}()
	if valid(work) != nil {
		return authz.ErrDenied
	}
	_, err = s.jdbcDrivers.InstallChecked(work, release.ID, valid)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if valid(ctx) != nil {
		return authz.ErrDenied
	}
	return err
}
