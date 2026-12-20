// Package enrollment 实现 D033 的注册流：后端预创建资产 → 签发一次性
// 令牌 → Agent 凭令牌注册并取得运行凭据。
//
// Agent 注册与运行身份：
//   - 令牌一次性、限时：消费后即失效，过期不可用；
//   - 校验失败对外只给通用错误，细节只进服务端日志，不泄露令牌状态；
//   - 令牌与运行凭据在库里只存 SHA-256 哈希，明文仅创建时返回一次；
//   - 注册绑定既有 Host，自报信息只作登记，不构成身份证据。
package enrollment

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

// ErrTokenInvalid 是所有注册令牌校验失败的对外统一错误。
// 不区分「不存在 / 已用过 / 已过期」，避免探测。
var ErrTokenInvalid = errors.New("注册令牌无效")

// ErrCredentialInvalid 是运行凭据校验失败的对外统一错误。
var ErrCredentialInvalid = errors.New("运行凭据无效")

var ErrAgentBound = errors.New("资产已有未撤销的 Agent，不能覆盖接入")
var ErrEnrollmentPending = errors.New("请先废弃现有安装命令")

// Host 是预创建的逻辑资产。
type Host struct {
	ID        idgen.ID
	Name      string
	CreatedAt time.Time
}

// Agent 是注册记录与运行身份。
type Agent struct {
	ID           string
	HostID       int64
	AgentVersion string
	LastSeenAt   *time.Time
	RevokedAt    *time.Time
	CreatedAt    time.Time
}

// EnrollReported 是 Agent 自报的登记信息，仅作参考。
type EnrollReported struct {
	Hostname string
	OS       string
	Arch     string
}

// Service 承载注册流所需的存储操作。
type MonitorObserver interface {
	MonitorInventoryChanged()
	RetireMetrics(agent string)
	InvalidateDashboardTraffic(host idgen.ID)
	MonitorSeen(agent string, at time.Time)
}

type Service struct {
	monitor     MonitorObserver
	db          *sql.DB
	tokenTTL    time.Duration
	ca          *pki.CA
	ids         *idgen.Generator
	audit       *auth.Service
	authorities *pki.AuthorityManager
}

// EnrollResult 是一次注册的完整产出：Agent 身份与运行凭据（双形式）。
type EnrollResult struct {
	Agent      *Agent
	Credential string // 令牌形式（明文过渡路径，Phase 1 后定去留）
	ClientCert string // 证书形式（mTLS，D040）
	ClientKey  string
	CACert     string
}

func NewService(db *sql.DB, tokenTTL time.Duration, ca *pki.CA, ids *idgen.Generator) *Service {
	audit := auth.NewService(db, time.Hour, 12, ids)
	return &Service{db: db, tokenTTL: tokenTTL, ca: ca, ids: ids, audit: audit, authorities: pki.NewAuthorityManager(db, audit)}
}

func (s *Service) WithMonitorObserver(observer MonitorObserver) {
	s.monitor = observer
}

func (s *Service) Authorities() *pki.AuthorityManager { return s.authorities }

// AddHost 预创建资产并签发首枚注册令牌（Komari 形式的入口）。
// 返回资产与令牌明文——明文只在这里出现一次。
func (s *Service) AddHost(ctx context.Context, name string) (_ *Host, _ string, _ time.Time, err error) {
	var host Host
	commitAttempted := false
	defer func() {
		if err != nil {
			outcome := "failed"
			if commitAttempted {
				outcome = "unknown"
			}
			err = s.recordFailure(ctx, "local-cli", "agent.enrollment_token.issue.failed", auth.AuditDetail{
				ActorType: "cli", HostID: host.ID, Outcome: outcome, ReasonCode: "storage_error",
				ResourceType: "asset", ResourceName: host.Name, HostName: host.Name, ResourceContext: "注册令牌",
			}, err)
		}
	}()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", time.Time{}, fmt.Errorf("开始事务失败: %w", err)
	}
	defer tx.Rollback()

	err = tx.QueryRowContext(ctx,
		"INSERT INTO hosts (id, name) VALUES ($1, $2) RETURNING id, name, created_at",
		s.ids.NewID(), name).Scan(&host.ID, &host.Name, &host.CreatedAt)
	if err != nil {
		return nil, "", time.Time{}, fmt.Errorf("创建资产失败: %w", err)
	}

	token, expiresAt, tokenID, err := issueToken(ctx, tx, s.ids, int64(host.ID), time.Now().Add(s.tokenTTL))
	if err != nil {
		return nil, "", time.Time{}, err
	}

	if err := s.audit.AuditEventInTx(ctx, tx, "local-cli", "agent.enrollment_token.issued", fmt.Sprint(tokenID), auth.AuditDetail{
		ActorType: "cli", HostID: host.ID, TokenID: tokenID, ExpiresAt: &expiresAt,
		Outcome: "succeeded", ChangeKind: "initial_issuance",
		ResourceType: "asset", ResourceName: host.Name, HostName: host.Name, ResourceContext: "注册令牌",
	}); err != nil {
		return nil, "", time.Time{}, err
	}
	commitAttempted = true
	if err := tx.Commit(); err != nil {
		return nil, "", time.Time{}, fmt.Errorf("提交失败: %w", err)
	}
	return &host, token, expiresAt, nil
}

// IssueToken 为既有资产补发注册令牌（重装 / 补登场景）。
func (s *Service) IssueToken(ctx context.Context, hostID int64) (string, time.Time, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("开始事务失败: %w", err)
	}
	defer tx.Rollback()

	// 确认资产存在，避免给不存在的 host_id 签发令牌。
	var hostName string
	if err := tx.QueryRowContext(ctx, "SELECT name FROM hosts WHERE id=$1 AND removed_at IS NULL FOR UPDATE", hostID).Scan(&hostName); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", time.Time{}, fmt.Errorf("资产 %d 不存在", hostID)
		}
		return "", time.Time{}, fmt.Errorf("查询资产失败: %w", err)
	}
	if err := unboundHost(ctx, tx, hostID); err != nil {
		return "", time.Time{}, err
	}

	token, expiresAt, tokenID, err := issueToken(ctx, tx, s.ids, hostID, time.Now().Add(s.tokenTTL))
	if err != nil {
		return "", time.Time{}, err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, "local-cli", "agent.enrollment_token.issued", fmt.Sprint(tokenID), auth.AuditDetail{
		ActorType: "cli", HostID: idgen.ID(hostID), TokenID: tokenID, ExpiresAt: &expiresAt,
		Outcome: "succeeded", ChangeKind: "token_reissue",
		ResourceType: "asset", ResourceName: hostName, HostName: hostName, ResourceContext: "注册令牌",
	}); err != nil {
		return "", time.Time{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", time.Time{}, fmt.Errorf("提交失败: %w", err)
	}
	return token, expiresAt, nil
}

// Enroll 校验令牌并完成注册：绑定既有 Host、生成 agent_id 与运行凭据。
// 运行凭据双形式（Q010 的 Phase 1 验证对象）：令牌（Bearer，明文传输用）
// 与客户端证书（CN = agent_id，mTLS 用）。
// 幂等边界：同一令牌第二次调用必然失败（一次性），Agent 重启改用本地
// 保存的凭据，不走本方法。
func (s *Service) Enroll(ctx context.Context, token string, reported EnrollReported) (_ *EnrollResult, err error) {
	detail := auth.AuditDetail{ActorType: "unknown", Outcome: "failed", ReasonCode: "storage_error", ResourceType: "asset", ResourceContext: "注册令牌"}
	commitAttempted := false
	failureAction := "agent.enrollment.failed"
	defer func() {
		if err == nil {
			return
		}
		if errors.Is(err, ErrTokenInvalid) {
			failureAction, detail.Outcome, detail.ReasonCode = "agent.enrollment_token.rejected", "denied", "token_invalid"
		}
		if commitAttempted {
			detail.Outcome = "unknown"
		}
		err = s.recordFailure(ctx, "enrollment", failureAction, detail, err)
	}()
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, ErrTokenInvalid
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("开始事务失败: %w", err)
	}
	defer tx.Rollback()

	var hostID int64
	err = tx.QueryRowContext(ctx, `
SELECT id,host_id FROM enrollment_tokens WHERE token_hash = $1
   AND used_at IS NULL
   AND revoked_at IS NULL
   AND expires_at > now()
`, hashSecret(token)).Scan(&detail.TokenID, &hostID)
	if errors.Is(err, sql.ErrNoRows) {
		// 不存在、已用过或已过期，对外同一错误。
		return nil, ErrTokenInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("校验令牌失败: %w", err)
	}

	if err := tx.QueryRowContext(ctx, "SELECT name FROM hosts WHERE id=$1 AND removed_at IS NULL FOR UPDATE", hostID).Scan(&detail.HostName); err != nil {
		return nil, fmt.Errorf("查询注册资产失败: %w", err)
	}
	if err := unboundHost(ctx, tx, hostID); err != nil {
		return nil, ErrTokenInvalid
	}
	// Issuance and registration lock Host before Token. Recheck after that
	// lock so a concurrent replacement cannot consume an invalidated token.
	consumed, err := tx.ExecContext(ctx, `UPDATE enrollment_tokens SET used_at=now()
WHERE id=$1 AND used_at IS NULL AND revoked_at IS NULL AND expires_at>now()`, detail.TokenID)
	if err != nil {
		return nil, err
	}
	if count, _ := consumed.RowsAffected(); count != 1 {
		return nil, ErrTokenInvalid
	}
	detail.ResourceName = detail.HostName
	agentID := uuid.NewString()
	detail.HostID, detail.AgentID = idgen.ID(hostID), agentID
	credential := newCredential()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO agents (id, host_id, credential_hash, agent_os, agent_arch)
VALUES ($1, $2, $3, $4, $5)`,
		agentID, hostID, hashSecret(credential), platformValue(reported.OS), platformValue(reported.Arch)); err != nil {
		return nil, fmt.Errorf("创建 Agent 记录失败: %w", err)
	}

	if err := s.audit.AuditEventInTx(ctx, tx, "enrollment", "agent.enrollment_token.consumed", fmt.Sprint(detail.TokenID), auth.AuditDetail{
		ActorType: "system", Outcome: "succeeded", HostID: detail.HostID, TokenID: detail.TokenID,
		AgentID: agentID, ChangeKind: "token_consumed", AuthenticationType: "agent_identity",
		ResourceType: "asset", ResourceName: detail.HostName, HostName: detail.HostName, ResourceContext: "注册令牌",
	}); err != nil {
		return nil, err
	}
	commitAttempted = true
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交失败: %w", err)
	}

	commitAttempted = false

	if s.monitor != nil {
		s.monitor.MonitorInventoryChanged()
	}

	// Token consumption and identity creation are already committed. Certificate
	// issuance is a separate stage; failure must never invite token replay.
	failureAction = "pki.client_certificate.failed"
	detail.ActorType, detail.ReasonCode, detail.CertificateKind = "system", "certificate_issue_failed", "client"
	detail.ResourceType, detail.ResourceContext, detail.AgentName = "agent", "所属资产", detail.HostName
	if s.ca == nil {
		return nil, errors.New("客户端证书服务不可用")
	}
	signer, trustBundle, err := s.authorities.EnrollmentMaterial(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取在役证书阶段失败: %w", err)
	}
	clientCert, clientKey, err := signer.IssueClientCert(agentID)
	if err != nil {
		return nil, fmt.Errorf("签发客户端证书失败: %w", err)
	}

	block, _ := pem.Decode([]byte(clientCert))
	if block == nil {
		return nil, errors.New("签发证书格式无效")
	}
	certificate, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, errors.New("签发证书格式无效")
	}
	fingerprint := sha256.Sum256(certificate.Raw)
	detail.PublicFingerprint, detail.CertificateSerial = hex.EncodeToString(fingerprint[:]), certificate.SerialNumber.Text(16)
	detail.CertificateNotAfter = &certificate.NotAfter
	detail.Outcome, detail.ReasonCode, detail.ChangeKind = "succeeded", "", "client_certificate_issued"
	failureAction = "agent.enrollment.failed"
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.audit.AuditEvent(auditCtx, "enrollment", "pki.client_certificate.issued", agentID, detail); err != nil {
		detail.Outcome, detail.ReasonCode = "unknown", "audit_unavailable"
		return nil, err
	}

	agent := &Agent{ID: agentID, HostID: hostID, CreatedAt: time.Now()}
	return &EnrollResult{
		Agent:      agent,
		Credential: credential,
		ClientCert: clientCert,
		ClientKey:  clientKey,
		CACert:     trustBundle,
	}, nil
}

// AuthenticateByID 用 mTLS 客户端证书的 CN 解析 Agent 身份。
// 与 Authenticate 的差别只在凭据来源：证书链已由 TLS 层校验，
// 这里只做存在性与吊销检查。
func (s *Service) AuthenticateByID(ctx context.Context, agentID string) (*Agent, error) {
	return s.lookupAgent(ctx, agentID)
}

// ActiveBindings rechecks existing connections. It does not authorize new
// operations, which still require WithActiveAgent's retirement guard.
func (s *Service) ActiveBindings(ctx context.Context, ids []string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, host_id FROM agents WHERE id=ANY($1::text[]) AND revoked_at IS NULL`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hosts := make(map[string]int64, len(ids))
	for rows.Next() {
		var id string
		var host int64
		if err := rows.Scan(&id, &host); err != nil {
			return nil, err
		}
		hosts[id] = host
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return hosts, nil
}

// Authenticate 用运行凭据（Bearer）解析 Agent 身份，明文监听路径用。
func (s *Service) Authenticate(ctx context.Context, credential string) (*Agent, error) {
	credential = strings.TrimSpace(credential)
	if credential == "" {
		return nil, ErrCredentialInvalid
	}
	var agentID string
	err := s.db.QueryRowContext(ctx, "SELECT id FROM agents WHERE credential_hash = $1", hashSecret(credential)).Scan(&agentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrCredentialInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("查询 Agent 失败: %w", err)
	}
	return s.lookupAgent(ctx, agentID)
}

func (s *Service) lookupAgent(ctx context.Context, agentID string) (*Agent, error) {
	if agentID == "" {
		return nil, ErrCredentialInvalid
	}
	var agent Agent
	err := s.db.QueryRowContext(ctx, `
SELECT id, host_id, agent_version, last_seen_at, revoked_at, created_at
  FROM agents
 WHERE id = $1`, agentID).
		Scan(&agent.ID, &agent.HostID, &agent.AgentVersion, &agent.LastSeenAt, &agent.RevokedAt, &agent.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrCredentialInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("查询 Agent 失败: %w", err)
	}
	if agent.RevokedAt != nil {
		return nil, ErrCredentialInvalid
	}
	return &agent, nil
}

var platformPattern = regexp.MustCompile(`^[a-z0-9]{1,24}$`)
var versionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,95}$`)

func platformValue(value string) string {
	if platformPattern.MatchString(value) {
		return value
	}
	return ""
}

// ReportHello records metadata from a matching authenticated Connect identity.
func (s *Service) ReportHello(ctx context.Context, agentID, version, os, arch, method string, receivedAt time.Time) {
	if !versionPattern.MatchString(version) {
		version = ""
	}
	reportedPlatform := os != "" || arch != ""
	os, arch = platformValue(os), platformValue(arch)
	switch method {
	case "linux-systemd", "linux-sysvinit", "linux-busybox-init", "linux-procd", "linux-openrc":
		if os != "linux" {
			method = ""
		}
	case "darwin-launchd", "darwin-launchdaemon":
		if os != "darwin" || (arch != "amd64" && arch != "arm64") {
			method = ""
		}
	case "windows-service":
		if os != "windows" || (arch != "amd64" && arch != "arm64") {
			method = ""
		}
	default:
		method = ""
	}
	result, err := s.db.ExecContext(ctx, `
UPDATE agents
   SET agent_version = $2,
       agent_os = CASE WHEN $7 THEN $3 ELSE agent_os END,
       agent_arch = CASE WHEN $7 THEN $4 ELSE agent_arch END,
       agent_install_method = $5, agent_hello_at = $6,
       last_seen_at = greatest(last_seen_at,$6), updated_at = now()
 WHERE id = $1 AND revoked_at IS NULL AND (agent_hello_at IS NULL OR agent_hello_at <= $6)`,
		agentID, version, os, arch, method, receivedAt, reportedPlatform)
	if err == nil && s.monitor != nil {
		if n, _ := result.RowsAffected(); n > 0 {
			s.monitor.MonitorSeen(agentID, receivedAt)
		}
	}
	if err != nil && ctx.Err() == nil {
		log.Printf("[agent] failed to record the connected version agent_id=%s: %v", agentID, err)
	}
}

// Touch 更新 last_seen_at。失败只影响新鲜度展示，不阻断会话。
func (s *Service) Touch(ctx context.Context, agentID string) {
	var at time.Time
	err := s.db.QueryRowContext(ctx,
		"UPDATE agents SET last_seen_at=now(), updated_at=now() WHERE id=$1 AND revoked_at IS NULL RETURNING last_seen_at", agentID).Scan(&at)
	if err == nil && s.monitor != nil {
		s.monitor.MonitorSeen(agentID, at)
	}
}

// issueToken 在事务内生成并落库一枚令牌，返回明文与过期时间。
// hostID 用 int64 承接：enrollment_tokens.host_id 是外键列，非雪花主键。
func issueToken(ctx context.Context, tx *sql.Tx, ids *idgen.Generator, hostID int64, expiresAt time.Time) (string, time.Time, idgen.ID, error) {
	token := secrets.RandomPassword()
	id := ids.NewID()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO enrollment_tokens (id, host_id, token_hash, expires_at)
VALUES ($1, $2, $3, $4)`, id, hostID, secrets.Hash(token), expiresAt); err != nil {
		return "", time.Time{}, 0, fmt.Errorf("签发令牌失败: %w", err)
	}
	return token, expiresAt, id, nil
}

// newCredential 生成 32 字节随机数的 hex 形式（64 字符）。
func newCredential() string {
	return secrets.RandomHex(32)
}

// hashSecret 统一哈希入口：令牌与运行凭据共用。
func hashSecret(secret string) string {
	return secrets.Hash(secret)
}

// Called after rollback for pre-commit errors, or after the actual committed
// registration stage for post-commit failures. Never serialize error text.
func (s *Service) recordFailure(ctx context.Context, actor, action string, detail auth.AuditDetail, cause error) error {
	if errors.Is(cause, auth.ErrAuditUnavailable) {
		detail.ReasonCode = "audit_unavailable"
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	target := ""
	if detail.HostID > 0 {
		target = fmt.Sprint(detail.HostID)
	}
	if err := s.audit.AuditEvent(auditCtx, actor, action, target, detail); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}
