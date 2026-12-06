package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"golang.org/x/oauth2"
)

const githubSettingsAAD = "auth-login-settings:github-client-secret"

var (
	ErrLoginSettingsInvalid  = errors.New("登录认证配置无效")
	ErrLoginSettingsConflict = errors.New("登录认证配置已变更，请重新加载")
	ErrLoginSettingsDenied   = errors.New("仅管理员可以管理登录认证配置")
)

type LoginSettings struct {
	Passkey         config.Passkey `json:"passkey"`
	GitHub          config.GitHub  `json:"github"`
	GitHubHasSecret bool           `json:"github_has_secret"`
	Version         idgen.Long     `json:"version"`
}

type LoginSettingsUpdate struct {
	Passkey         *config.Passkey `json:"passkey"`
	GitHub          *config.GitHub  `json:"github"`
	GitHubSecret    *string         `json:"github_client_secret"`
	ExpectedVersion idgen.Long      `json:"expected_version"`
	Reauthentication
}

type loginQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type loginSettingsRow struct {
	LoginSettings
	ciphertext []byte
}

type loginProviders struct {
	cfg           config.Auth
	version       idgen.Long
	passkeys      *webauthn.WebAuthn
	github        *oauth2.Config
	githubUserURL string
}

func readLoginSettings(ctx context.Context, q loginQuery, lock string) (loginSettingsRow, error) {
	var row loginSettingsRow
	var value []byte
	err := q.QueryRowContext(ctx, "SELECT value,github_secret,version FROM auth_login_settings WHERE singleton"+lock).
		Scan(&value, &row.ciphertext, &row.Version)
	if err != nil {
		return row, err
	}
	var providers struct {
		Passkey *config.Passkey `json:"passkey"`
		GitHub  *config.GitHub  `json:"github"`
	}
	if json.Unmarshal(value, &providers) != nil || providers.Passkey == nil || providers.GitHub == nil {
		return row, ErrLoginSettingsInvalid
	}
	row.Passkey, row.GitHub = *providers.Passkey, *providers.GitHub
	row.GitHubHasSecret = len(row.ciphertext) != 0
	return row, nil
}

func (row loginSettingsRow) publicValues() ([]byte, error) {
	if row.Passkey.Origins == nil {
		row.Passkey.Origins = []string{}
	}
	return json.Marshal(struct {
		Passkey config.Passkey `json:"passkey"`
		GitHub  config.GitHub  `json:"github"`
	}{row.Passkey, row.GitHub})
}

func (row loginSettingsRow) configure(startup config.Auth, vault *credential.Vault) (loginProviders, error) {
	startup.Passkey, startup.GitHub = row.Passkey, row.GitHub
	if row.GitHubHasSecret {
		if vault == nil {
			return loginProviders{}, credential.ErrUnavailable
		}
		plain, err := vault.Open(githubSettingsAAD, row.ciphertext)
		if err != nil {
			return loginProviders{}, err
		}
		defer clear(plain)
		startup.GitHub.ClientSecret = string(plain)
	}
	if err := startup.ValidateExternalLogin(); err != nil {
		return loginProviders{}, fmt.Errorf("%w：%v", ErrLoginSettingsInvalid, err)
	}
	providers, err := buildLoginProviders(startup, vault)
	providers.version = row.Version
	return providers, err
}

// InitializeLoginSettings runs before the Panel opens any listener. Import and
// audit commit together, and the winning row takes precedence on every replica.
func (s *Service) InitializeLoginSettings(ctx context.Context, startup config.Auth, vault *credential.Vault, legacy func() (config.Auth, error)) error {
	if err := s.ConfigureSecurity(startup, vault); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Serialize first initialization, including the case where another Panel
	// arrives with a missing or invalid legacy configuration.
	if _, err := tx.ExecContext(ctx, "LOCK TABLE auth_login_settings IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return err
	}
	row, err := readLoginSettings(ctx, tx, "")
	if errors.Is(err, sql.ErrNoRows) {
		cfg, err := legacy()
		if err != nil {
			return err
		}
		row.Passkey, row.GitHub, row.Version = cfg.Passkey, cfg.GitHub, 1
		secret := row.GitHub.ClientSecret
		row.GitHub.ClientSecret = ""
		if secret != "" {
			if vault == nil {
				return credential.ErrUnavailable
			}
			plain := []byte(secret)
			row.ciphertext = vault.Seal(githubSettingsAAD, plain)
			clear(plain)
			row.GitHubHasSecret = true
		}
		if _, err := row.configure(startup, vault); err != nil {
			return err
		}
		value, err := row.publicValues()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO auth_login_settings(value,github_secret,version) VALUES ($1,$2,1)", string(value), row.ciphertext); err != nil {
			return err
		}
		if err := s.auditLoginSettings(ctx, tx, "system", "system", 0, "auth.login_settings.initialize", row.Version); err != nil {
			return err
		}
	} else {
		if err != nil {
			return err
		}
		if _, err := row.configure(startup, vault); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.loginSettingsDB = true
	return nil
}

func (s *Service) currentLogin(ctx context.Context, q loginQuery, lock string) (loginProviders, error) {
	if !s.loginSettingsDB {
		return loginProviders{cfg: s.security, passkeys: s.passkeys, github: s.github, githubUserURL: s.githubUserURL}, nil
	}
	row, err := readLoginSettings(ctx, q, lock)
	if err != nil {
		return loginProviders{}, ErrSecurityUnavailable
	}
	providers, err := row.configure(s.security, s.vault)
	if err != nil {
		return loginProviders{}, ErrSecurityUnavailable
	}
	return providers, nil
}

func (s *Service) GetLoginSettings(ctx context.Context, actor idgen.ID) (LoginSettings, error) {
	var admin bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND enabled AND role='admin')", actor).Scan(&admin); err != nil {
		return LoginSettings{}, err
	}
	if !admin {
		return LoginSettings{}, ErrLoginSettingsDenied
	}
	row, err := readLoginSettings(ctx, s.db, "")
	return row.LoginSettings, err
}

func (s *Service) UpdateLoginSettings(ctx context.Context, actor idgen.ID, session string, input LoginSettingsUpdate) (LoginSettings, error) {
	if input.Passkey == nil || input.GitHub == nil || input.ExpectedVersion <= 0 ||
		input.GitHubSecret != nil && len(*input.GitHubSecret) > 4096 {
		return LoginSettings{}, ErrLoginSettingsInvalid
	}
	if err := s.limitInlineProof(ctx, actor, input.Reauthentication); err != nil {
		return LoginSettings{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return LoginSettings{}, err
	}
	defer tx.Rollback()
	row, err := readLoginSettings(ctx, tx, " FOR UPDATE")
	if err != nil {
		return LoginSettings{}, err
	}
	admin, err := s.sessionAccount(ctx, tx, actor, session)
	if err != nil {
		return LoginSettings{}, err
	}
	if admin.Role != "admin" {
		return LoginSettings{}, ErrLoginSettingsDenied
	}
	if row.Version != input.ExpectedVersion {
		return LoginSettings{}, ErrLoginSettingsConflict
	}
	if err := s.verifyAction(ctx, tx, admin, session, actionScope(saveLoginSettings, session, fmt.Sprint(input.ExpectedVersion)), input.Reauthentication); err != nil {
		return LoginSettings{}, err
	}
	row.Passkey, row.GitHub = *input.Passkey, *input.GitHub
	if input.GitHubSecret != nil {
		row.ciphertext = nil
		row.GitHubHasSecret = *input.GitHubSecret != ""
		if row.GitHubHasSecret {
			if !s.security.CookieSecure || s.security.Disabled {
				return LoginSettings{}, fmt.Errorf("%w：保存 Client Secret 需要 HTTPS 与 Secure Cookie", ErrLoginSettingsInvalid)
			}
			if s.vault == nil {
				return LoginSettings{}, fmt.Errorf("%w：需要配置凭据主密钥", ErrLoginSettingsInvalid)
			}
			plain := []byte(*input.GitHubSecret)
			row.ciphertext = s.vault.Seal(githubSettingsAAD, plain)
			clear(plain)
		}
	}
	if _, err := row.configure(s.security, s.vault); err != nil {
		return LoginSettings{}, err
	}
	value, err := row.publicValues()
	if err != nil {
		return LoginSettings{}, err
	}
	if err := tx.QueryRowContext(ctx, `
UPDATE auth_login_settings SET value=$1,github_secret=$2,version=version+1,updated_at=clock_timestamp()
WHERE singleton RETURNING version`, string(value), row.ciphertext).Scan(&row.Version); err != nil {
		return LoginSettings{}, err
	}
	if err := s.auditLoginSettings(ctx, tx, admin.Username, "user", admin.ID, "auth.login_settings.update", row.Version); err != nil {
		return LoginSettings{}, err
	}
	if err := securityCommit(tx); err != nil {
		return LoginSettings{}, err
	}
	return row.LoginSettings, nil
}

func (s *Service) auditLoginSettings(ctx context.Context, tx *sql.Tx, username, actorType string, actor idgen.ID, action string, version idgen.Long) error {
	return s.AuditEventInTx(ctx, tx, username, action, "auth.login_settings", AuditDetail{
		ActorType: actorType, ActorID: actor, Outcome: "succeeded",
		ResourceType: "system_setting", ResourceName: "登录认证配置", Revision: version,
	})
}
