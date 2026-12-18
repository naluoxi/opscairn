package systemsettings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

const gitHubDownloadKey = "github.download"
const gitHubDownloadSelect = "SELECT value,version FROM system_settings WHERE key=$1"

type GitHubDownloadView struct {
	GHProxy string              `json:"gh_proxy"`
	Proxy   *outboundproxy.View `json:"proxy,omitempty"`
	Version idgen.Long          `json:"version"`
}

type GitHubDownloadInput struct {
	GHProxy *string              `json:"gh_proxy"`
	Proxy   *outboundproxy.Input `json:"proxy"`
	Version *idgen.Long          `json:"version"`
}

type gitHubDownloadStored struct {
	GHProxy   string `json:"gh_proxy"`
	Encrypted []byte `json:"encrypted,omitempty"`
}

func gitHubDownloadRow(row scanner) (gitHubDownloadStored, idgen.Long, error) {
	var raw []byte
	var version idgen.Long
	var entry gitHubDownloadStored
	err := row.Scan(&raw, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return entry, 0, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &entry)
	}
	return entry, version, err
}

func (s *Service) gitHubDownloadConfig(ctx context.Context) (string, outboundproxy.Config, idgen.Long, error) {
	entry, version, err := gitHubDownloadRow(s.db.QueryRowContext(ctx, gitHubDownloadSelect, gitHubDownloadKey))
	if err != nil {
		return "", outboundproxy.Config{}, 0, err
	}
	proxy, err := outboundproxy.Open(s.vault, gitHubDownloadKey, entry.Encrypted)
	return entry.GHProxy, proxy, version, err
}

func (s *Service) CheckGitHubAdmin(ctx context.Context, actor *auth.User) error {
	if actor == nil {
		return authz.ErrDenied
	}
	var admin bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND enabled AND role='admin')", actor.ID).Scan(&admin)
	if err != nil {
		return err
	}
	if !admin {
		return authz.ErrDenied
	}
	return nil
}

func (s *Service) GitHubDownload(ctx context.Context, actor *auth.User) (GitHubDownloadView, error) {
	if err := s.CheckGitHubAdmin(ctx, actor); err != nil {
		return GitHubDownloadView{}, err
	}
	prefix, proxy, version, err := s.gitHubDownloadConfig(ctx)
	return GitHubDownloadView{GHProxy: prefix, Proxy: proxy.View(), Version: version}, err
}

func (s *Service) SaveGitHubDownload(ctx context.Context, actor *auth.User, in GitHubDownloadInput) (GitHubDownloadView, error) {
	if actor == nil {
		return GitHubDownloadView{}, authz.ErrDenied
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return GitHubDownloadView{}, err
	}
	defer tx.Rollback()
	var username string
	err = tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND enabled AND role='admin' FOR SHARE", actor.ID).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		return GitHubDownloadView{}, authz.ErrDenied
	}
	if err != nil {
		return GitHubDownloadView{}, err
	}
	if in.Version == nil || *in.Version < 0 {
		return GitHubDownloadView{}, ErrInvalid
	}
	entry, version, err := gitHubDownloadRow(tx.QueryRowContext(ctx, gitHubDownloadSelect+" FOR UPDATE", gitHubDownloadKey))
	if err != nil {
		return GitHubDownloadView{}, err
	}
	proxy, err := s.applyGitHubInput(&entry, version, in)
	if err != nil {
		return GitHubDownloadView{}, err
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return GitHubDownloadView{}, err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO system_settings(key,value,version,updated_by) VALUES($1,$2::jsonb,1,$3)
ON CONFLICT(key) DO UPDATE SET value=excluded.value,version=system_settings.version+1,updated_by=excluded.updated_by,updated_at=now()
WHERE system_settings.version=$4 RETURNING version`, gitHubDownloadKey, string(raw), actor.ID, version).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return GitHubDownloadView{}, ErrConflict
	}
	if err != nil {
		return GitHubDownloadView{}, err
	}
	detail := auth.AuditDetail{
		ActorType: "user", ActorID: actor.ID, Outcome: "succeeded",
		ResourceType: "system_setting", ResourceName: "GitHub 下载", Revision: version,
	}
	if err := s.audit.AuditEventInTx(ctx, tx, username, "system.setting.update", gitHubDownloadKey, detail); err != nil {
		return GitHubDownloadView{}, err
	}
	return GitHubDownloadView{GHProxy: entry.GHProxy, Proxy: proxy.View(), Version: version}, tx.Commit()
}

// Apply proxy changes in memory for both a connection test and a save.
// An omitted password can only be reused for the same endpoint and account.
func (s *Service) applyGitHubInput(entry *gitHubDownloadStored, version idgen.Long, in GitHubDownloadInput) (outboundproxy.Config, error) {
	if in.Version == nil || version != *in.Version {
		return outboundproxy.Config{}, ErrConflict
	}
	var err error
	if in.GHProxy != nil {
		entry.GHProxy, err = normalizeGHProxy(*in.GHProxy)
		if err != nil {
			return outboundproxy.Config{}, err
		}
	}
	entry.Encrypted, err = outboundproxy.Update(s.vault, gitHubDownloadKey, entry.Encrypted, in.Proxy)
	if err != nil {
		return outboundproxy.Config{}, err
	}
	proxy, err := outboundproxy.Open(s.vault, gitHubDownloadKey, entry.Encrypted)
	if err != nil {
		return outboundproxy.Config{}, err
	}
	return proxy, nil
}
