// Package auth 实现用户体系与会话认证（Phase 2，D024）。
//
// 认证边界：
//   - 口令用 bcrypt（低熵材料，与高熵令牌的 SHA-256 是两套场景）；
//   - 会话令牌 32 字节随机，库内只存哈希，Cookie 只放明文一次；
//   - 登录失败统一错误文案，不暴露「用户不存在」与「密码错误」的差别；
//   - 登录会话建立与登出撤销和审计同事务，失败使用独立审计记录。
package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"golang.org/x/oauth2"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"golang.org/x/crypto/bcrypt"
)

// ErrInvalidCredentials 是登录失败的对外统一错误。
var ErrInvalidCredentials = errors.New("用户名或密码错误")

// User 是平台用户；权限检查使用数据库中的当前状态。
type User struct {
	ID          idgen.ID
	Username    string
	Nickname    string
	Locale      string
	LocaleUnset bool
	Role        string
	Enabled     bool
	CreatedAt   time.Time
}

// Service 承载用户、会话与审计。
type Service struct {
	db              *sql.DB
	sessionTTL      time.Duration
	bcryptCost      int
	ids             *idgen.Generator
	security        config.Auth
	vault           *credential.Vault
	passkeys        *webauthn.WebAuthn
	github          *oauth2.Config
	githubUserURL   string
	loginSettingsDB bool
}

func NewService(db *sql.DB, sessionTTL time.Duration, bcryptCost int, ids *idgen.Generator) *Service {
	return &Service{db: db, sessionTTL: sessionTTL, bcryptCost: bcryptCost, ids: ids}
}

// CreateUser 创建用户并返回一次性明文初始密码（CLI 分发用）。
// 密码只在返回时出现一次，库内只存 bcrypt 哈希。
func (s *Service) CreateUser(ctx context.Context, username string) (*User, string, error) {
	return s.CreateUserWithRole(ctx, username, "user")
}

// CreateUserWithRole is the explicit local operator provisioning path.
func (s *Service) CreateUserWithRole(ctx context.Context, username, role string) (*User, string, error) {
	if role != "admin" && role != "user" {
		return nil, "", errors.New("角色必须是 admin 或 user")
	}
	password := secrets.RandomPassword()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), s.bcryptCost)
	if err != nil {
		return nil, "", fmt.Errorf("生成口令哈希失败: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	var u User
	err = tx.QueryRowContext(ctx,
		"INSERT INTO users (id, username, password_hash, role) VALUES ($1, $2, $3, $4) RETURNING id, username, created_at, role, enabled",
		s.ids.NewID(), username, string(hash), role).Scan(&u.ID, &u.Username, &u.CreatedAt, &u.Role, &u.Enabled)
	if err != nil {
		return nil, "", fmt.Errorf("创建用户失败: %w", err)
	}
	if err := s.AuditEventInTx(ctx, tx, "local-cli", "user.provision", fmt.Sprint(u.ID), AuditDetail{
		ActorType: "cli", Outcome: "succeeded", ChangeKind: "account_created", Context: role,
		ResourceType: "user", ResourceName: u.Username, UserName: u.Username,
	}); err != nil {
		return nil, "", err
	}
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}

	return &u, password, nil
}

// Users 列出全部用户（CLI 排查用）。
func (s *Service) Users(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, username, created_at, role, enabled FROM users WHERE removed_at IS NULL ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("查询用户失败: %w", err)
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.CreatedAt, &u.Role, &u.Enabled); err != nil {
			return nil, fmt.Errorf("扫描用户行失败: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// Bootstrap 是首启引导（D043）：用户表为空时创建 admin 并返回一次性密码。
// 并发启动时以 username 唯一约束兜底——没抢到的实例返回 created=false，
// 不打印密码（密码只由真正建号的那一方持有）。
func (s *Service) Bootstrap(ctx context.Context) (username, password string, created bool, err error) {
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&count); err != nil {
		return "", "", false, fmt.Errorf("count users for initial administrator setup: %w", err)
	}
	if count > 0 {
		return "", "", false, nil
	}

	password = secrets.RandomPassword()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), s.bcryptCost)
	if err != nil {
		return "", "", false, fmt.Errorf("hash the initial administrator password: %w", err)
	}
	var id idgen.ID
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", false, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `
INSERT INTO users (id, username, password_hash, role) VALUES ($1, 'admin', $2, 'admin')
ON CONFLICT (username) DO NOTHING
RETURNING id`, s.ids.NewID(), string(hash)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		// 另一个实例先建好了：本实例不持有有效密码，不打印。
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("create the initial administrator account: %w", err)
	}
	if err := s.AuditEventInTx(ctx, tx, "system", "user.bootstrap", fmt.Sprint(id), AuditDetail{
		ActorType: "system", Outcome: "succeeded", ChangeKind: "account_bootstrap",
		ResourceType: "user", ResourceName: "admin", UserName: "admin",
	}); err != nil {
		return "", "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", "", false, err
	}
	return "admin", password, true, nil
}

// Authenticate 校验口令并建立会话，返回一次性会话令牌明文。
func (s *Service) Authenticate(ctx context.Context, username, password string) (user *User, token string, err error) {
	commitAttempted := false
	defer func() {
		if err == nil || errors.Is(err, ErrSecondFactor) {
			return
		}
		actor := username
		if actor == "" || len(actor) > 128 {
			actor = "unknown"
		}
		reason := "storage_error"
		if errors.Is(err, ErrInvalidCredentials) {
			reason = "authentication_failed"
		} else if errors.Is(err, ErrAuditUnavailable) {
			reason = "audit_unavailable"
		}
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		outcome := "failed"
		if commitAttempted {
			outcome = "unknown"
		}
		if auditErr := s.AuditEvent(auditCtx, actor, "auth.login.failed", "", AuditDetail{
			ActorType: "unknown", Outcome: outcome, ReasonCode: reason,
			ResourceType: "user", ResourceName: attemptedLoginName(username), UserName: attemptedLoginName(username), ResourceContext: "尝试登录名",
		}); auditErr != nil {
			err = errors.Join(err, auditErr)
		}
	}()
	var u User
	var passwordHash string
	err = s.db.QueryRowContext(ctx,
		"SELECT id, username, password_hash, created_at, role, enabled FROM users WHERE username = $1 AND enabled",
		username).Scan(&u.ID, &u.Username, &passwordHash, &u.CreatedAt, &u.Role, &u.Enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrInvalidCredentials
	}
	if err != nil {
		return nil, "", fmt.Errorf("查询用户失败: %w", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)); err != nil {
		return nil, "", ErrInvalidCredentials
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	// Recheck both the login name and password after bcrypt. Hold the shared
	// user-row lock through session creation to serialize password resets and renames.
	var currentHash string
	err = tx.QueryRowContext(ctx, `SELECT id,username,nickname,password_hash,created_at,role,enabled
FROM users WHERE id=$1 AND username=$2 AND enabled FOR SHARE`, u.ID, username).
		Scan(&u.ID, &u.Username, &u.Nickname, &currentHash, &u.CreatedAt, &u.Role, &u.Enabled)
	if errors.Is(err, sql.ErrNoRows) || err == nil && currentHash != passwordHash {
		return nil, "", ErrInvalidCredentials
	}
	if err != nil {
		return nil, "", fmt.Errorf("复核登录用户失败: %w", err)
	}
	var enabled bool
	if err := tx.QueryRowContext(ctx, "SELECT totp_secret IS NOT NULL FROM users WHERE id=$1", u.ID).Scan(&enabled); err != nil {
		return nil, "", err
	}
	if enabled {
		pending, err := s.newFlow(ctx, tx, "mfa", u.ID, "", []byte(chosenLoginLocale(ctx)))
		if err != nil {
			return nil, "", err
		}
		if err := s.securityAudit(ctx, tx, &u, "auth.primary", "second_factor_required"); err != nil {
			return nil, "", err
		}
		commitAttempted = true
		if err := tx.Commit(); err != nil {
			return nil, "", err
		}
		return &u, pending, ErrSecondFactor
	}
	if err := recordLoginLocale(ctx, tx, &u); err != nil {
		return nil, "", err
	}
	token = secrets.RandomHex(32)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO sessions (id, user_id, expires_at) VALUES ($1, $2, $3)`,
		secrets.Hash(token), u.ID, time.Now().Add(s.sessionTTL)); err != nil {
		return nil, "", fmt.Errorf("创建会话失败: %w", err)
	}
	if err := s.AuditEventInTx(ctx, tx, u.Username, "auth.login", fmt.Sprint(u.ID), AuditDetail{
		ActorID: u.ID, ActorType: "user", Outcome: "succeeded", ChangeKind: "session_created",
		ResourceType: "user", ResourceName: u.Username, UserName: u.Username,
	}); err != nil {
		return nil, "", err
	}
	commitAttempted = true
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}
	return &u, token, nil
}

// ResolveSession 用会话令牌解析用户：过期/吊销即拒绝，并按剩余寿命
// 滑动续期（过半则整体延后，避免每次请求都写库）。
func (s *Service) ResolveSession(ctx context.Context, token string) (*User, error) {
	return s.resolveSession(ctx, token, true)
}

// InspectSession revalidates an already admitted observer without updating
// activity or extending the login lifetime for each streamed delta.
func (s *Service) InspectSession(ctx context.Context, token string) (*User, error) {
	return s.resolveSession(ctx, token, false)
}

func (s *Service) resolveSession(ctx context.Context, token string, recordActivity bool) (*User, error) {
	if token == "" {
		return nil, ErrInvalidCredentials
	}
	var (
		u         User
		expiresAt time.Time
	)
	err := s.db.QueryRowContext(ctx, `
SELECT u.id, u.username, u.nickname, u.created_at, u.role, u.enabled, s.expires_at, COALESCE(l.locale, $2), l.user_id IS NULL
  FROM sessions s JOIN users u ON u.id = s.user_id
  LEFT JOIN user_locale_preferences l ON l.user_id=u.id
 WHERE s.id = $1 AND s.revoked_at IS NULL AND u.enabled`, secrets.Hash(token), DefaultLocale).
		Scan(&u.ID, &u.Username, &u.Nickname, &u.CreatedAt, &u.Role, &u.Enabled, &expiresAt, &u.Locale, &u.LocaleUnset)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, fmt.Errorf("查询会话失败: %w", err)
	}
	if time.Now().After(expiresAt) {
		return nil, ErrInvalidCredentials
	}

	if !recordActivity {
		return &u, nil
	}

	if time.Until(expiresAt) < s.sessionTTL/2 {
		newExpiry := time.Now().Add(s.sessionTTL)
		if _, err := s.db.ExecContext(ctx,
			"UPDATE sessions SET expires_at = $2, last_seen_at = now() WHERE id = $1",
			secrets.Hash(token), newExpiry); err != nil {
			// 续期失败不阻断请求：本次鉴权已通过，下次再试。
			_ = err
		}
	} else {
		if _, err := s.db.ExecContext(ctx,
			"UPDATE sessions SET last_seen_at = now() WHERE id = $1", secrets.Hash(token)); err != nil {
			_ = err
		}
	}
	return &u, nil
}

// RevokeSession 注销会话（登出）。
func (s *Service) RevokeSession(ctx context.Context, token string) (err error) {
	var id idgen.ID
	var username string
	commitAttempted := false
	defer func() {
		if err == nil {
			return
		}
		detail := AuditDetail{ActorType: "unknown", Outcome: "failed", ReasonCode: "storage_error", ChangeKind: "session_revoked", ResourceType: "user", ResourceContext: "会话注销"}
		actor, target := "unknown", ""
		if id > 0 {
			actor, target, detail.ActorType, detail.ActorID = username, fmt.Sprint(id), "user", id
			detail.ResourceName, detail.UserName = username, username
		}
		if commitAttempted {
			detail.Outcome = "unknown"
		}
		if errors.Is(err, ErrAuditUnavailable) {
			detail.ReasonCode = "audit_unavailable"
		}
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if auditErr := s.AuditEvent(auditCtx, actor, "auth.logout.failed", target, detail); auditErr != nil {
			err = errors.Join(err, auditErr)
		}
	}()
	if token == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Resolve the actor from the actual session; the public logout route has
	// no authenticated actor middleware and must not trust request identity.
	err = tx.QueryRowContext(ctx, `UPDATE sessions s SET revoked_at=now()
FROM users u WHERE s.id=$1 AND s.revoked_at IS NULL AND s.expires_at>now() AND u.id=s.user_id AND u.enabled
RETURNING u.id,u.username`, secrets.Hash(token)).Scan(&id, &username)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("注销会话失败: %w", err)
	}
	if err := s.AuditEventInTx(ctx, tx, username, "auth.logout", fmt.Sprint(id), AuditDetail{
		ActorID: id, ActorType: "user", Outcome: "succeeded", ChangeKind: "session_revoked",
		ResourceType: "user", ResourceName: username, UserName: username,
	}); err != nil {
		return err
	}
	commitAttempted = true
	return tx.Commit()
}

// HashPassword uses the configured bcrypt policy for password changes.
func (s *Service) HashPassword(password string) ([]byte, error) {
	return bcrypt.GenerateFromPassword([]byte(password), s.bcryptCost)
}

// A failed login names an attempt, not a verified account. Oversized input is
// neither truncated into a name nor copied into audit detail.
func attemptedLoginName(username string) string {
	if len(username) > 128 {
		return ""
	}
	return username
}
