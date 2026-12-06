package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/github"
)

var (
	ErrSecondFactor        = errors.New("需要二次验证")
	ErrStepUpRequired      = errors.New("请验证身份后继续")
	ErrAdminRequired       = errors.New("需要管理员权限")
	ErrFactor              = errors.New("验证失败或已过期，请重新开始")
	ErrRateLimited         = errors.New("验证过于频繁，请稍后重试")
	ErrSecurityUnconfirmed = errors.New("认证提交结果未确认")
	ErrSecurityDenied      = errors.New("不允许重置该账号的验证因素")
	ErrPasskeysRemain      = errors.New("请先逐个吊销全部 Passkey")
	ErrSecurityUnavailable = errors.New("认证功能未配置")
)

const flowTTL = 5 * time.Minute

type account struct {
	User
	Version      int64
	Secret       []byte
	Step         int64
	Handle       []byte
	PasswordHash string
	Changed      time.Time
	Credentials  []webauthn.Credential
}

func (u *account) WebAuthnID() []byte                         { return u.Handle }
func (u *account) WebAuthnName() string                       { return u.Username }
func (u *account) WebAuthnDisplayName() string                { return u.Username }
func (u *account) WebAuthnCredentials() []webauthn.Credential { return u.Credentials }

type flow struct {
	UserID  idgen.ID
	Version int64
	Session string
	Payload []byte
	Created time.Time
	Expires time.Time
}

type Reauthentication struct {
	Password string `json:"password"`
	OTP      string `json:"otp"`
}

type SecurityStatus struct {
	TOTP             bool          `json:"totp"`
	TOTPAvailable    bool          `json:"totp_available"`
	PasskeyAvailable bool          `json:"passkey_available"`
	RPID             string        `json:"rp_id"`
	Origins          []string      `json:"origins"`
	GitHubAvailable  bool          `json:"github_available"`
	GitHubLogin      string        `json:"github_login"`
	Passkeys         []PasskeyView `json:"passkeys"`
}
type PasskeyView struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	RPID     string     `json:"rp_id"`
	Created  time.Time  `json:"created_at"`
	LastUsed *time.Time `json:"last_used_at"`
}

func (s *Service) ConfigureSecurity(cfg config.Auth, vault *credential.Vault) error {
	s.security, s.vault = cfg, vault
	var enrolled bool
	if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM users WHERE totp_secret IS NOT NULL AND removed_at IS NULL)").Scan(&enrolled); err != nil {
		return err
	}
	if enrolled && (vault == nil || cfg.Disabled || !cfg.CookieSecure) {
		return fmt.Errorf("%w：已有 TOTP 账号，须保持真实认证、Secure Cookie 和原凭据主密钥", ErrSecurityUnavailable)
	}
	providers, err := buildLoginProviders(cfg, vault)
	s.passkeys, s.github, s.githubUserURL = providers.passkeys, providers.github, providers.githubUserURL
	return err
}

func buildLoginProviders(cfg config.Auth, vault *credential.Vault) (loginProviders, error) {
	providers := loginProviders{cfg: cfg}
	if cfg.Passkey.Enabled {
		w, err := webauthn.New(&webauthn.Config{
			RPID: cfg.Passkey.RPID, RPDisplayName: "OpsCairn", RPOrigins: cfg.Passkey.Origins,
			AuthenticatorSelection: protocol.AuthenticatorSelection{ResidentKey: protocol.ResidentKeyRequirementRequired, UserVerification: protocol.VerificationRequired},
			AttestationPreference:  protocol.PreferNoAttestation,
		})
		if err != nil {
			return providers, fmt.Errorf("%w：Passkey 配置无效", ErrLoginSettingsInvalid)
		}
		providers.passkeys = w
	}
	if cfg.GitHub.Enabled {
		if vault == nil {
			return providers, ErrSecurityUnavailable
		}
		providers.github = &oauth2.Config{ClientID: cfg.GitHub.ClientID, ClientSecret: cfg.GitHub.ClientSecret, RedirectURL: cfg.GitHub.CallbackURL, Endpoint: github.Endpoint}
		providers.githubUserURL = "https://api.github.com/user"
	}
	return providers, nil
}

// RateLimit uses shared PostgreSQL state, not process-local counters. Keys never
// contain raw addresses or OTP values. Attempts are counted before verification.
func (s *Service) RateLimit(ctx context.Context, key string, limit int) error {
	var attempts int
	err := s.db.QueryRowContext(ctx, `INSERT INTO auth_rate_limits(id,started_at,attempts)
VALUES($1,clock_timestamp(),1) ON CONFLICT(id) DO UPDATE SET
attempts=CASE WHEN auth_rate_limits.started_at<clock_timestamp()-interval '5 minutes' THEN 1 ELSE auth_rate_limits.attempts+1 END,
started_at=CASE WHEN auth_rate_limits.started_at<clock_timestamp()-interval '5 minutes' THEN clock_timestamp() ELSE auth_rate_limits.started_at END RETURNING attempts`, secrets.Hash(key)).Scan(&attempts)
	if err != nil {
		return err
	}
	if attempts > limit {
		return ErrRateLimited
	}
	return nil
}

func (s *Service) loadAccount(ctx context.Context, tx *sql.Tx, id idgen.ID, allowDisabled ...bool) (*account, error) {
	u := &account{}
	includeDisabled := len(allowDisabled) > 0 && allowDisabled[0]
	err := tx.QueryRowContext(ctx, `SELECT id,username,nickname,created_at,role,enabled,security_version,totp_secret,totp_last_step,webauthn_handle,password_hash,security_changed_at
FROM users WHERE id=$1 AND removed_at IS NULL AND (enabled OR $2) FOR UPDATE`, id, includeDisabled).Scan(&u.ID, &u.Username, &u.Nickname, &u.CreatedAt, &u.Role, &u.Enabled, &u.Version, &u.Secret, &u.Step, &u.Handle, &u.PasswordHash, &u.Changed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrFactor
	}
	return u, err
}

func (s *Service) sessionAccount(ctx context.Context, tx *sql.Tx, id idgen.ID, token string) (*account, error) {
	u, err := s.loadAccount(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	var valid bool
	// Check expiry after acquiring the lock so a concurrent logout or a long
	// lock wait cannot leave a sensitive operation using a stale session.
	err = tx.QueryRowContext(ctx, `WITH locked AS MATERIALIZED (
    SELECT expires_at FROM sessions WHERE id=$1 AND user_id=$2 AND revoked_at IS NULL FOR UPDATE
) SELECT EXISTS(SELECT 1 FROM locked WHERE expires_at>clock_timestamp())`, secrets.Hash(token), id).Scan(&valid)
	if err != nil {
		return nil, err
	}
	if !valid || token == "" {
		return nil, ErrFactor
	}
	return u, nil
}

func (s *Service) reauthenticate(ctx context.Context, tx *sql.Tx, u *account, proof Reauthentication, requireTOTP bool) error {
	if len(u.Secret) > 0 {
		return s.verifyOTP(ctx, tx, u, proof.OTP)
	}
	if requireTOTP || len(proof.Password) > 72 || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(proof.Password)) != nil {
		return ErrFactor
	}
	return nil
}

// Only the two administrative mutations opt into recent authentication.
// Explicit proofs from older clients still go through the usual verification.
func (s *Service) verifyAdminAction(ctx context.Context, tx *sql.Tx, u *account, session string, proof Reauthentication) error {
	var recent bool
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(strong_auth_at>clock_timestamp()-interval '15 minutes',false)
FROM sessions WHERE id=$1 AND user_id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp()`,
		secrets.Hash(session), u.ID).Scan(&recent)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrFactor
	}
	if err != nil {
		return err
	}
	if proof == (Reauthentication{}) {
		if recent && len(u.Secret) > 0 {
			return nil
		}
		return ErrStepUpRequired
	}
	if err := s.reauthenticate(ctx, tx, u, proof, false); err != nil {
		return err
	}
	if len(u.Secret) > 0 {
		return s.recordStepUp(ctx, tx, u, session, "totp")
	}
	return nil
}

func (s *Service) recordStepUp(ctx context.Context, tx *sql.Tx, u *account, session, method string) error {
	result, err := tx.ExecContext(ctx, `UPDATE sessions SET strong_auth_at=clock_timestamp(),strong_auth_method=$3
WHERE id=$1 AND user_id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp()`, secrets.Hash(session), u.ID, method)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrFactor
	}
	return s.securityAudit(ctx, tx, &u.User, "auth.step_up", method)
}

func (s *Service) newFlow(ctx context.Context, tx *sql.Tx, purpose string, user idgen.ID, session string, payload []byte) (string, error) {
	token := secrets.RandomHex(32)
	if payload == nil {
		payload = []byte{}
	}
	var uid any
	if user > 0 {
		uid = user
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO auth_flows(id,purpose,user_id,security_version,session_id,payload,expires_at)
VALUES($1,$2,$3,COALESCE((SELECT security_version FROM users WHERE id=$3),0),$4,$5,clock_timestamp()+interval '5 minutes')`, secrets.Hash(token), purpose, uid, session, payload)
	// Opportunistic bounded lifetime cleanup also handles abandoned ceremonies.
	if err == nil {
		_, err = tx.ExecContext(ctx, `DELETE FROM auth_flows WHERE expires_at<clock_timestamp(); DELETE FROM auth_rate_limits WHERE started_at<clock_timestamp()-interval '1 day'`)
	}
	return token, err
}

// Consume before validation, so invalid signatures and rolled-back side effects
// cannot restore a challenge. DELETE is atomic across Panels and lock waits are
// followed by a live-clock expiry check in RETURNING.
func (s *Service) takeFlow(ctx context.Context, token, purpose string) (*flow, error) {
	if len(token) != 64 {
		return nil, ErrFactor
	}
	f := &flow{}
	var valid bool
	err := s.db.QueryRowContext(ctx, `DELETE FROM auth_flows WHERE id=$1 AND purpose=$2
RETURNING COALESCE(user_id,0),security_version,session_id,payload,created_at,expires_at,expires_at>clock_timestamp()`, secrets.Hash(token), purpose).Scan(&f.UserID, &f.Version, &f.Session, &f.Payload, &f.Created, &f.Expires, &valid)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !valid {
		return nil, ErrFactor
	}
	return f, err
}

func (s *Service) checkFlowAccount(ctx context.Context, tx *sql.Tx, f *flow) (*account, error) {
	u, err := s.loadAccount(ctx, tx, f.UserID)
	if err != nil {
		return nil, err
	}
	if u.Version != f.Version || s.flowExpired(ctx, tx, f) {
		return nil, ErrFactor
	}
	return u, nil
}

func (s *Service) securityAudit(ctx context.Context, tx *sql.Tx, u *User, action, change string) error {
	return s.AuditEventInTx(ctx, tx, u.Username, action, strconv.FormatInt(int64(u.ID), 10), AuditDetail{
		ActorID: u.ID, ActorType: "user", Outcome: "succeeded", ChangeKind: change,
		ResourceType: "user", ResourceName: u.Username, UserName: u.Username,
	})
}

func (s *Service) SecurityFailure(ctx context.Context, actor *User, action string, cause error, targets ...idgen.ID) error {
	name := "unknown"
	detail := AuditDetail{ActorType: "unknown", Outcome: "failed", ReasonCode: "storage_error", ResourceType: "user"}
	if actor != nil {
		name = actor.Username
		detail.ActorType = "user"
		detail.ActorID = actor.ID
		detail.UserName = actor.Username
		detail.ResourceName = actor.Username
	}
	if errors.Is(cause, ErrFactor) || errors.Is(cause, ErrInvalidCredentials) {
		detail.ReasonCode = "authentication_failed"
	}
	if errors.Is(cause, ErrSecurityUnavailable) {
		detail.ReasonCode = "credential_unavailable"
	}
	if errors.Is(cause, ErrAuditUnavailable) {
		detail.ReasonCode = "audit_unavailable"
	}
	if errors.Is(cause, ErrSecurityUnconfirmed) {
		detail.Outcome = "unknown"
	}
	if errors.Is(cause, ErrSecurityDenied) || errors.Is(cause, ErrAdminRequired) {
		detail.Outcome = "denied"
		detail.ReasonCode = "access_denied"
	}
	if errors.Is(cause, ErrRateLimited) {
		detail.ReasonCode = "rate_limited"
	}
	target := ""
	if actor != nil {
		target = fmt.Sprint(actor.ID)
	}
	if len(targets) > 0 {
		target = fmt.Sprint(targets[0])
		detail.ResourceName = ""
		detail.UserName = ""
		_ = s.db.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1", targets[0]).Scan(&detail.ResourceName)
		detail.UserName = detail.ResourceName
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return errors.Join(cause, s.AuditEvent(auditCtx, name, action+".failed", target, detail))
}

func (s *Service) invalidateSecurity(ctx context.Context, tx *sql.Tx, u *account, action string) error {
	if err := s.RevokeAccountAuthenticationInTx(ctx, tx, u.ID); err != nil {
		return err
	}
	return s.securityAudit(ctx, tx, &u.User, action, "authentication_changed")
}

// RevokeAccountAuthenticationInTx invalidates sessions and pending authentication
// for an account already locked by the caller in tx.
func (s *Service) RevokeAccountAuthenticationInTx(ctx context.Context, tx *sql.Tx, user idgen.ID) error {
	if _, err := tx.ExecContext(ctx, `UPDATE users SET security_version=security_version+1,security_changed_at=clock_timestamp() WHERE id=$1`, user); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET revoked_at=clock_timestamp() WHERE user_id=$1 AND revoked_at IS NULL`, user); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_flows WHERE user_id=$1`, user); err != nil {
		return err
	}
	return nil
}

func (s *Service) createSecurityLogin(ctx context.Context, tx *sql.Tx, u *account, strongMethod string) (string, error) {
	if err := recordLoginLocale(ctx, tx, &u.User); err != nil {
		return "", err
	}
	token := secrets.RandomHex(32)
	if _, err := tx.ExecContext(ctx, `INSERT INTO sessions(id,user_id,expires_at,strong_auth_at,strong_auth_method)
VALUES($1,$2,$3,CASE WHEN $4::text<>'' THEN clock_timestamp() END,NULLIF($4,''))`,
		secrets.Hash(token), u.ID, time.Now().Add(s.sessionTTL), strongMethod); err != nil {
		return "", err
	}
	if err := s.securityAudit(ctx, tx, &u.User, "auth.login", "session_created"); err != nil {
		return "", err
	}
	return token, nil
}

func (s *Service) Status(ctx context.Context, id idgen.ID) (*SecurityStatus, error) {
	login, err := s.currentLogin(ctx, s.db, "")
	if err != nil {
		return nil, err
	}
	out := &SecurityStatus{TOTPAvailable: s.vault != nil && s.security.CookieSecure && !s.security.Disabled, PasskeyAvailable: login.passkeys != nil, RPID: login.cfg.Passkey.RPID, Origins: login.cfg.Passkey.Origins, GitHubAvailable: login.github != nil, Passkeys: []PasskeyView{}}
	err = s.db.QueryRowContext(ctx, `SELECT totp_secret IS NOT NULL,COALESCE((SELECT login FROM account_github WHERE user_id=users.id),'') FROM users WHERE id=$1 AND enabled`, id).Scan(&out.TOTP, &out.GitHubLogin)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,rp_id,created_at,last_used_at FROM account_passkeys WHERE user_id=$1 ORDER BY created_at,id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p PasskeyView
		if err := rows.Scan(&p.ID, &p.Name, &p.RPID, &p.Created, &p.LastUsed); err != nil {
			return nil, err
		}
		out.Passkeys = append(out.Passkeys, p)
	}
	return out, rows.Err()
}

func totpAAD(id idgen.ID) string { return fmt.Sprintf("account-totp:%d", id) }

func (s *Service) LoginOptions(ctx context.Context) (map[string]bool, error) {
	login, err := s.currentLogin(ctx, s.db, "")
	return map[string]bool{"passkey": login.passkeys != nil, "github": login.github != nil}, err
}
func (s *Service) PendingStatus(ctx context.Context, token string) (bool, bool) {
	login, _ := s.currentLogin(ctx, s.db, "")
	var valid, passkey bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM auth_flows f JOIN users u ON u.id=f.user_id
WHERE f.id=$1 AND f.purpose='mfa' AND f.expires_at>clock_timestamp() AND u.enabled AND u.totp_secret IS NOT NULL AND u.security_version=f.security_version),
EXISTS(SELECT 1 FROM auth_flows f JOIN account_passkeys p ON p.user_id=f.user_id WHERE f.id=$1 AND p.rp_id=$2)`, secrets.Hash(token), login.cfg.Passkey.RPID).Scan(&valid, &passkey)
	return err == nil && valid, err == nil && valid && passkey && login.passkeys != nil
}
func (s *Service) CancelFlows(ctx context.Context, tokens ...string) error {
	for _, token := range tokens {
		if len(token) != 64 {
			continue
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM auth_flows WHERE id=$1`, secrets.Hash(token)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) VerifyPasswordChangeFactor(ctx context.Context, tx *sql.Tx, id idgen.ID, code string) error {
	u, err := s.loadAccount(ctx, tx, id)
	if err != nil {
		return err
	}
	if len(u.Secret) == 0 {
		return nil
	}
	return s.verifyOTP(ctx, tx, u, code)
}

func (s *Service) flowExpired(ctx context.Context, tx *sql.Tx, f *flow) bool {
	var valid bool
	err := tx.QueryRowContext(ctx, `SELECT $1::timestamptz>clock_timestamp()`, f.Expires).Scan(&valid)
	return err != nil || !valid
}

// A lost commit acknowledgement is not proof of rollback. Keep this signal in
// failure audits and API handling without exposing driver/provider diagnostics.
func securityCommit(tx *sql.Tx) error {
	if err := tx.Commit(); err != nil {
		return errors.Join(ErrSecurityUnconfirmed, err)
	}
	return nil
}
