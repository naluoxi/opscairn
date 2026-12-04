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

const iconServiceKey = "ai.icon_service"

type IconServiceView struct {
	Proxy   *outboundproxy.View `json:"proxy,omitempty"`
	Version idgen.Long          `json:"version"`
}

type IconServiceInput struct {
	Proxy   *outboundproxy.Input `json:"proxy"`
	Version *idgen.Long          `json:"version"`
}

func iconServiceRow(row scanner) ([]byte, idgen.Long, error) {
	var raw, encrypted []byte
	var version idgen.Long
	err := row.Scan(&raw, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &encrypted)
	}
	return encrypted, version, err
}

const iconServiceSelect = "SELECT value,version FROM system_settings WHERE key=$1"

func (s *Service) iconServiceConfig(ctx context.Context) (outboundproxy.Config, idgen.Long, error) {
	encrypted, version, err := iconServiceRow(s.db.QueryRowContext(ctx, iconServiceSelect, iconServiceKey))
	if err != nil {
		return outboundproxy.Config{}, 0, err
	}
	proxy, err := outboundproxy.Open(s.vault, iconServiceKey, encrypted)
	return proxy, version, err
}

func (s *Service) IconServiceProxy(ctx context.Context) (outboundproxy.Config, error) {
	proxy, _, err := s.iconServiceConfig(ctx)
	return proxy, err
}

func (s *Service) IconService(ctx context.Context, actor *auth.User) (IconServiceView, error) {
	if actor == nil {
		return IconServiceView{}, authz.ErrDenied
	}
	var admin bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND enabled AND role='admin')", actor.ID).Scan(&admin); err != nil {
		return IconServiceView{}, err
	}
	if !admin {
		return IconServiceView{}, authz.ErrDenied
	}
	proxy, version, err := s.iconServiceConfig(ctx)
	return IconServiceView{Proxy: proxy.View(), Version: version}, err
}

func (s *Service) SaveIconService(ctx context.Context, actor *auth.User, input IconServiceInput) (IconServiceView, error) {
	if actor == nil {
		return IconServiceView{}, authz.ErrDenied
	}
	if input.Version == nil || *input.Version < 0 || input.Proxy == nil {
		return IconServiceView{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return IconServiceView{}, err
	}
	defer tx.Rollback()
	var username string
	if err := tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND enabled AND role='admin' FOR SHARE", actor.ID).Scan(&username); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = authz.ErrDenied
		}
		return IconServiceView{}, err
	}
	encrypted, version, err := iconServiceRow(tx.QueryRowContext(ctx, iconServiceSelect+" FOR UPDATE", iconServiceKey))
	if err != nil {
		return IconServiceView{}, err
	}
	if *input.Version != version {
		return IconServiceView{}, ErrConflict
	}
	encrypted, err = outboundproxy.Update(s.vault, iconServiceKey, encrypted, input.Proxy)
	if err != nil {
		return IconServiceView{}, err
	}
	proxy, err := outboundproxy.Open(s.vault, iconServiceKey, encrypted)
	if err != nil {
		return IconServiceView{}, err
	}
	raw, _ := json.Marshal(encrypted)
	err = tx.QueryRowContext(ctx, `INSERT INTO system_settings(key,value,version,updated_by) VALUES($1,$2::jsonb,1,$3)
ON CONFLICT(key) DO UPDATE SET value=excluded.value,version=system_settings.version+1,updated_by=excluded.updated_by,updated_at=now()
WHERE system_settings.version=$4 RETURNING version`, iconServiceKey, string(raw), actor.ID, version).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrConflict
	}
	if err != nil {
		return IconServiceView{}, err
	}
	detail := auth.AuditDetail{ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ResourceType: "system_setting", ResourceName: "图标服务", Revision: version}
	if err := s.audit.AuditEventInTx(ctx, tx, username, "system.setting.update", iconServiceKey, detail); err != nil {
		return IconServiceView{}, err
	}
	return IconServiceView{Proxy: proxy.View(), Version: version}, tx.Commit()
}
