package systemsettings

import (
	"context"
	"encoding/json"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

// Proxy changes must not change the OAuth issuer revision or revoke grants.
const cimdProxyKey = "mcp.cimd_proxy"

type CIMDProxyView struct {
	Proxy   *outboundproxy.View `json:"proxy,omitempty"`
	Version idgen.Long          `json:"version"`
}

type CIMDProxyInput struct {
	Proxy   *outboundproxy.Input `json:"proxy"`
	Version *idgen.Long          `json:"version"`
}

func (s *Service) readCIMDProxy(ctx context.Context) ([]byte, idgen.Long, error) {
	setting, err := s.read(ctx, cimdProxyKey)
	if err != nil {
		return nil, 0, err
	}
	var encrypted []byte
	if err := json.Unmarshal(setting.Value, &encrypted); err != nil {
		return nil, 0, err
	}
	return encrypted, setting.Version, nil
}

func (s *Service) CIMDProxyConfig(ctx context.Context) (outboundproxy.Config, error) {
	encrypted, _, err := s.readCIMDProxy(ctx)
	if err != nil {
		return outboundproxy.Config{}, err
	}
	return outboundproxy.Open(s.vault, cimdProxyKey, encrypted)
}

func (s *Service) CIMDProxy(ctx context.Context, actor *auth.User) (CIMDProxyView, error) {
	if err := s.CheckAdmin(ctx, actor); err != nil {
		return CIMDProxyView{}, err
	}
	encrypted, version, err := s.readCIMDProxy(ctx)
	if err != nil {
		return CIMDProxyView{}, err
	}
	cfg, err := outboundproxy.Open(s.vault, cimdProxyKey, encrypted)
	return CIMDProxyView{Proxy: cfg.View(), Version: version}, err
}

func (s *Service) SaveCIMDProxy(ctx context.Context, actor *auth.User, in CIMDProxyInput) (CIMDProxyView, error) {
	if err := s.CheckAdmin(ctx, actor); err != nil {
		return CIMDProxyView{}, err
	}
	if in.Version == nil || *in.Version < 0 || in.Proxy == nil {
		return CIMDProxyView{}, ErrInvalid
	}
	encrypted, version, err := s.readCIMDProxy(ctx)
	if err != nil {
		return CIMDProxyView{}, err
	}
	if *in.Version != version {
		return CIMDProxyView{}, ErrConflict
	}
	encrypted, err = outboundproxy.Update(s.vault, cimdProxyKey, encrypted, in.Proxy)
	if err != nil {
		return CIMDProxyView{}, err
	}
	cfg, err := outboundproxy.Open(s.vault, cimdProxyKey, encrypted)
	if err != nil {
		return CIMDProxyView{}, err
	}
	value, err := json.Marshal(encrypted)
	if err != nil {
		return CIMDProxyView{}, err
	}
	saved, err := s.putValidated(ctx, actor, cimdProxyKey, value, version, 0)
	return CIMDProxyView{Proxy: cfg.View(), Version: saved.Version}, err
}
