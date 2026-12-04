package systemsettings

import (
	"context"
	"database/sql"
	"errors"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

const jdbcBinding = "system:jdbc-download-proxy"

type JDBCDownload struct {
	Repository string              `json:"repository"`
	Proxy      *outboundproxy.View `json:"proxy,omitempty"`
	Version    idgen.Long          `json:"version"`
}

type JDBCDownloadInput struct {
	Repository *string              `json:"repository"`
	Proxy      *outboundproxy.Input `json:"proxy"`
	Version    *idgen.Long          `json:"version"`
}

func (s *Service) WithVault(vault *credential.Vault) *Service { s.vault = vault; return s }

func (s *Service) loadDownload(ctx context.Context) (jdbcworker.DownloadConfig, idgen.Long, error) {
	var result jdbcworker.DownloadConfig
	var encrypted []byte
	var version idgen.Long
	err := s.db.QueryRowContext(ctx, "SELECT repository, encrypted_proxy, version FROM jdbc_download_settings WHERE singleton").Scan(&result.Repository, &encrypted, &version)
	if errors.Is(err, sql.ErrNoRows) {
		result.Repository = jdbcworker.MavenCentral
		return result, 0, nil
	}
	if err == nil {
		result.Proxy, err = outboundproxy.Open(s.vault, jdbcBinding, encrypted)
	}
	return result, version, err
}

func (s *Service) JDBCDownloadConfig(ctx context.Context) (jdbcworker.DownloadConfig, error) {
	config, _, err := s.loadDownload(ctx)
	return config, err
}

func (s *Service) JDBCDownload(ctx context.Context, actor *auth.User) (JDBCDownload, error) {
	if actor == nil {
		return JDBCDownload{}, authz.ErrDenied
	}
	var admin bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND enabled AND role='admin')", actor.ID).Scan(&admin)
	if err != nil {
		return JDBCDownload{}, err
	}
	if !admin {
		return JDBCDownload{}, authz.ErrDenied
	}
	config, version, err := s.loadDownload(ctx)
	return JDBCDownload{Repository: config.Repository, Proxy: config.Proxy.View(), Version: version}, err
}

func (s *Service) SaveJDBCDownload(ctx context.Context, actor *auth.User, in JDBCDownloadInput) (JDBCDownload, error) {
	if actor == nil {
		return JDBCDownload{}, authz.ErrDenied
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return JDBCDownload{}, err
	}
	defer tx.Rollback()
	var username string
	err = tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND enabled AND role='admin' FOR SHARE", actor.ID).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		return JDBCDownload{}, authz.ErrDenied
	}
	if err != nil {
		return JDBCDownload{}, err
	}
	if in.Version == nil || *in.Version < 0 {
		return JDBCDownload{}, ErrInvalid
	}
	var encrypted []byte
	var version idgen.Long
	repository := jdbcworker.MavenCentral
	err = tx.QueryRowContext(ctx, "SELECT repository, encrypted_proxy, version FROM jdbc_download_settings WHERE singleton FOR UPDATE").Scan(&repository, &encrypted, &version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return JDBCDownload{}, err
	}
	if *in.Version != version {
		return JDBCDownload{}, ErrConflict
	}
	if in.Repository != nil {
		repository, err = jdbcworker.RepositoryBase(*in.Repository)
		if err != nil {
			return JDBCDownload{}, err
		}
	}
	encrypted, err = outboundproxy.Update(s.vault, jdbcBinding, encrypted, in.Proxy)
	if err != nil {
		return JDBCDownload{}, err
	}
	proxy, err := outboundproxy.Open(s.vault, jdbcBinding, encrypted)
	if err != nil {
		return JDBCDownload{}, err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO jdbc_download_settings(singleton,repository,encrypted_proxy,version,updated_by)
VALUES(true,$1,$2,1,$3) ON CONFLICT(singleton) DO UPDATE SET repository=excluded.repository,encrypted_proxy=excluded.encrypted_proxy,
version=jdbc_download_settings.version+1,updated_by=excluded.updated_by,updated_at=now()
WHERE jdbc_download_settings.version=$4 RETURNING version`, repository, encrypted, actor.ID, version).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return JDBCDownload{}, ErrConflict
	}
	if err != nil {
		return JDBCDownload{}, err
	}
	detail := auth.AuditDetail{ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ResourceType: "system_setting", ResourceName: "JDBC 驱动下载", Revision: version}
	if err := s.audit.AuditEventInTx(ctx, tx, username, "system.setting.update", "jdbc.download", detail); err != nil {
		return JDBCDownload{}, err
	}
	return JDBCDownload{Repository: repository, Proxy: proxy.View(), Version: version}, tx.Commit()
}
