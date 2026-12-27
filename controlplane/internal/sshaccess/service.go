// Package sshaccess 管理 SSH 连接配置、凭据引用及经授权的交互会话。
package sshaccess

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/servertrust"
	"golang.org/x/crypto/ssh"
)

var (
	ErrDenied   = errors.New("无权访问该资产")
	ErrInvalid  = errors.New("SSH 连接参数无效")
	ErrNotFound = errors.New("SSH 连接不存在")
)

// Connection 不含秘密；凭据引用仅向有配置管理权限的调用者返回。
type Connection struct {
	ID               idgen.ID  `json:"id"`
	CredentialID     *idgen.ID `json:"credential_id,omitempty"`
	HostID           idgen.ID  `json:"host_id"`
	Name             string    `json:"name"`
	Address          string    `json:"address"`
	Port             int       `json:"port"`
	Username         string    `json:"username"`
	AuthType         string    `json:"auth_type"`
	HostKeySHA256    string    `json:"host_key_sha256"`
	HostKeyAlgorithm string    `json:"host_key_algorithm"`
	CreatedAt        time.Time `json:"created_at"`

	Gateway gateway.Path `json:"gateway"`
}

// CreateRequest 中的秘密只用于验证及加密，不得记录请求体或返回原对象。
type CreateRequest struct {
	CredentialID idgen.ID `json:"credential_id"`
	Name         string   `json:"name"`
	Address      string   `json:"address"`
	Port         int      `json:"port"`
	Username     string   `json:"username"`
	AuthType     string   `json:"auth_type"`
	Password     string   `json:"password"`
	PrivateKey   string   `json:"private_key"`
	Passphrase   string   `json:"passphrase"`

	Gateway gateway.Path `json:"gateway"`
}

type secretData struct {
	Password   string `json:"password,omitempty"`
	PrivateKey string `json:"private_key,omitempty"`
	Passphrase string `json:"passphrase,omitempty"`
}

func (s secretData) authMethod(kind string) (ssh.AuthMethod, error) {
	switch kind {
	case "ssh_password":
		if s.Password == "" || len(s.Password) > 16384 || s.PrivateKey != "" || s.Passphrase != "" {
			return nil, ErrInvalid
		}
		return ssh.Password(s.Password), nil
	case "ssh_private_key":
		if s.PrivateKey == "" || len(s.PrivateKey) > 65536 || len(s.Passphrase) > 16384 || s.Password != "" {
			return nil, ErrInvalid
		}
		signer, err := s.signer()
		if err != nil {
			return nil, errors.New("SSH 私钥格式或口令无效")
		}
		return ssh.PublicKeys(signer), nil
	default:
		return nil, ErrInvalid
	}
}

func (s secretData) signer() (ssh.Signer, error) {
	if s.Passphrase != "" {
		return ssh.ParsePrivateKeyWithPassphrase([]byte(s.PrivateKey), []byte(s.Passphrase))
	}
	return ssh.ParsePrivateKey([]byte(s.PrivateKey))
}

func validAddress(address string, port int) bool {
	return address != "" && len(address) <= 253 && strings.TrimSpace(address) == address &&
		!strings.ContainsAny(address, "/\\\x00\r\n\t @[]") && port > 0 && port <= 65535
}

func validFingerprint(value string) bool {
	fingerprint, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(value, "SHA256:"))
	return strings.HasPrefix(value, "SHA256:") && err == nil && len(fingerprint) == 32
}

func validate(req CreateRequest) error {
	if !validAddress(req.Address, req.Port) || req.Name == "" || len(req.Name) > 128 ||
		req.Username == "" || len(req.Username) > 128 || strings.ContainsAny(req.Username, "\x00\r\n") {
		return ErrInvalid
	}
	_, err := (secretData{req.Password, req.PrivateKey, req.Passphrase}).authMethod(req.AuthType)
	return err
}

type Service struct {
	gateway       *gateway.Service
	db            *sql.DB
	ids           *idgen.Generator
	vault         *credential.Vault
	authorizer    authz.Authorizer
	audit         *auth.Service
	configMu      sync.RWMutex
	mu            sync.Mutex
	active        map[idgen.ID]map[string]io.Closer
	terminalAudit map[string]auth.AuditDetail
}

func NewService(db *sql.DB, ids *idgen.Generator, vault *credential.Vault, authorizer authz.Authorizer, audit *auth.Service) *Service {
	return &Service{db: db, ids: ids, vault: vault, authorizer: authorizer, audit: audit, active: make(map[idgen.ID]map[string]io.Closer), terminalAudit: make(map[string]auth.AuditDetail)}
}

func (s *Service) Enabled() bool { return s.vault != nil }

func (s *Service) authorize(ctx context.Context, actor *auth.User, hostID idgen.ID, action authz.Action) error {
	if actor == nil || hostID <= 0 {
		return ErrDenied
	}
	allowed, err := s.authorizer.CanPerformHost(ctx, actor, hostID, action)
	if err != nil {
		return errors.New("资产授权检查失败")
	}
	if !allowed {
		return ErrDenied
	}
	var exists bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM hosts WHERE id=$1)", hostID).Scan(&exists); err != nil {
		return errors.New("查询资产失败")
	}
	if !exists {
		return ErrNotFound
	}
	return nil
}

func (s *Service) authorizeSSH(ctx context.Context, actor *auth.User, host, connection idgen.ID) error {
	allowed, err := authz.CanUseSSH(ctx, s.authorizer, actor, host, connection)
	if err != nil || !allowed {
		return ErrDenied
	}
	return nil
}

func (s *Service) List(ctx context.Context, actor *auth.User, hostID idgen.ID) ([]Connection, error) {
	if err := s.authorize(ctx, actor, hostID, authz.View); err != nil {
		return nil, err
	}
	canManage, err := s.authorizer.CanPerformHost(ctx, actor, hostID, authz.ManageSSH)
	if err != nil {
		return nil, err
	}
	var userID idgen.ID
	if actor != nil {
		userID = actor.ID
	}
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, c.host_id, c.name, c.address, c.port, c.username,
    k.kind, c.host_key_sha256, c.host_key_algorithm, c.created_at, c.credential_id
FROM ssh_connections c JOIN credentials k ON k.id=c.credential_id WHERE c.host_id=$1 AND ($2 OR EXISTS (
    SELECT 1 FROM ssh_connection_grants g JOIN users u ON u.id=g.user_id AND u.enabled
    WHERE g.user_id=$3 AND g.host_id=c.host_id AND g.connection_id=c.id
)) ORDER BY c.id`, hostID, canManage, userID)
	if err != nil {
		return nil, errors.New("查询 SSH 连接失败")
	}
	defer rows.Close()
	out := []Connection{}
	for rows.Next() {
		var c Connection
		var credentialID idgen.ID
		if err := rows.Scan(&c.ID, &c.HostID, &c.Name, &c.Address, &c.Port, &c.Username, &c.AuthType, &c.HostKeySHA256, &c.HostKeyAlgorithm, &c.CreatedAt, &credentialID); err != nil {
			return nil, errors.New("读取 SSH 连接失败")
		}
		if canManage {
			c.CredentialID = &credentialID
		}
		if s.gateway != nil {
			c.Gateway, err = s.gateway.Get(ctx, "ssh", c.ID)
			if err != nil {
				return nil, err
			}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Service) Create(ctx context.Context, actor *auth.User, hostID idgen.ID, req CreateRequest) (_ *Connection, err error) {
	if req.CredentialID != 0 {
		return s.saveReferenced(ctx, actor, hostID, 0, req)
	}
	var id, credentialID idgen.ID
	detail := credentialAudit(actor, 0, 0, hostID, "created")
	detail.ResourceType = "ssh_connection"
	defer func() { s.recordCredentialFailure(actor, "ssh.connection.create", id, detail, &err) }()
	if !req.Gateway.Direct() {
		return nil, ErrInvalid
	}
	if err := s.authorize(ctx, actor, hostID, authz.ManageSSH); err != nil {
		return nil, err
	}
	if s.vault == nil {
		return nil, credential.ErrUnavailable
	}
	if err := validate(req); err != nil {
		return nil, err
	}
	// 首次使用即信任：身份来自服务端握手，不接受浏览器提供的初始 pin。
	key, err := Probe(ctx, req.Address, req.Port, "")
	if err != nil {
		return nil, err
	}
	id, credentialID = s.ids.NewID(), s.ids.NewID()
	plain, err := json.Marshal(secretData{req.Password, req.PrivateKey, req.Passphrase})
	if err != nil {
		return nil, ErrInvalid
	}
	defer clear(plain)
	detail.PublicFingerprint = key.SHA256
	detail.CredentialID, detail.ConnectionID = credentialID, id
	detail.AuthenticationType = req.AuthType
	detail.ResourceName, detail.ConnectionName = req.Name, req.Name
	detail.ResourceContext, detail.AuthenticationUsername = req.Username, req.Username
	encrypted := s.vault.Seal(strconv.FormatInt(int64(credentialID), 10), plain)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.New("保存 SSH 连接失败")
	}
	defer tx.Rollback()
	if err := s.authorizeChange(ctx, tx, actor, hostID); err != nil {
		return nil, err
	}
	if err := hostAuditName(ctx, tx, hostID, &detail); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO credentials (id, kind, ciphertext) VALUES ($1,$2,$3)", credentialID, req.AuthType, encrypted); err != nil {
		return nil, errors.New("保存 SSH 凭据失败")
	}
	c := Connection{ID: id, HostID: hostID, Name: req.Name, Address: req.Address, Port: req.Port,
		Username: req.Username, AuthType: req.AuthType, HostKeySHA256: key.SHA256, HostKeyAlgorithm: key.Algorithm}
	if err := tx.QueryRowContext(ctx, `INSERT INTO ssh_connections
(id,host_id,name,address,port,username,credential_id,host_key_sha256,host_key_algorithm) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING created_at`,
		id, hostID, req.Name, req.Address, req.Port, req.Username, credentialID, key.SHA256, key.Algorithm).Scan(&c.CreatedAt); err != nil {
		return nil, errors.New("保存 SSH 连接失败")
	}
	credentialDetail := detail
	credentialDetail.ResourceType, credentialDetail.ResourceName = "credential", ""
	credentialDetail.ResourceContext = detail.ConnectionName + " / " + detail.AuthenticationUsername
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "credential.create", strconv.FormatInt(int64(credentialID), 10), credentialDetail); err != nil {
		return nil, auth.ErrAuditUnavailable
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "ssh.connection.create", strconv.FormatInt(int64(id), 10), detail); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		detail.Outcome = "unknown"
		return nil, errors.New("保存 SSH 连接失败")
	}
	return &c, nil
}

func (s *Service) Delete(ctx context.Context, actor *auth.User, hostID, connectionID idgen.ID) (err error) {
	detail := credentialAudit(actor, 0, connectionID, hostID, "deleted")
	detail.ResourceType = "ssh_connection"
	defer func() { s.recordCredentialFailure(actor, "ssh.connection.delete", connectionID, detail, &err) }()
	s.configMu.Lock()
	defer s.configMu.Unlock()
	if err := s.authorize(ctx, actor, hostID, authz.ManageSSH); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("删除 SSH 连接失败")
	}
	defer tx.Rollback()
	if err := s.authorizeChange(ctx, tx, actor, hostID); err != nil {
		return err
	}
	if err := hostAuditName(ctx, tx, hostID, &detail); err != nil {
		return err
	}
	var credentialID idgen.ID
	if err := tx.QueryRowContext(ctx, "DELETE FROM ssh_connections WHERE id=$1 AND host_id=$2 RETURNING credential_id,name,username", connectionID, hostID).Scan(&credentialID, &detail.ResourceName, &detail.AuthenticationUsername); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return errors.New("删除 SSH 连接失败")
	}
	detail.CredentialID = credentialID
	detail.ConnectionName, detail.ResourceContext = detail.ResourceName, detail.AuthenticationUsername
	if err := tx.QueryRowContext(ctx, "SELECT name FROM credentials WHERE id=$1 FOR SHARE", credentialID).Scan(&detail.CredentialName); err != nil {
		return err
	}
	removed, err := tx.ExecContext(ctx, "DELETE FROM credentials WHERE id=$1 AND NOT shared", credentialID)
	if err != nil {
		return errors.New("删除 SSH 凭据失败")
	}
	if count, _ := removed.RowsAffected(); count > 0 {
		credentialDetail := detail
		credentialDetail.ResourceType, credentialDetail.ResourceName = "credential", detail.CredentialName
		credentialDetail.ResourceContext = detail.ConnectionName + " / " + detail.AuthenticationUsername
		if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "credential.delete", strconv.FormatInt(int64(credentialID), 10), credentialDetail); err != nil {
			return err
		}
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "ssh.connection.delete", strconv.FormatInt(int64(connectionID), 10), detail); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return errors.New("删除 SSH 连接失败")
	}
	s.mu.Lock()
	terminals := s.active[connectionID]
	delete(s.active, connectionID)
	s.mu.Unlock()
	for _, terminal := range terminals {
		terminal.Close()
	}
	return nil
}

// OpenTerminal 先授权、记录确定的执行意图，再解密凭据并连接固定的 SSH 目标。
func (s *Service) OpenTerminal(ctx context.Context, actor *auth.User, hostID, connectionID idgen.ID, cols, rows int) (*Terminal, string, error) {
	return s.openTerminal(ctx, actor, hostID, connectionID, "", cols, rows)
}

// OpenBoundTerminal pins the preselected trust version on both the credential
// lookup and the saved gateway route. Never fall back to an unbound direct dial.
func (s *Service) OpenBoundTerminal(ctx context.Context, actor *auth.User, hostID, connectionID idgen.ID, binding string, cols, rows int) (*Terminal, string, error) {
	if binding == "" || s.gateway == nil {
		return nil, "", ErrDenied
	}
	return s.openTerminal(ctx, actor, hostID, connectionID, binding, cols, rows)
}

func (s *Service) openTerminal(ctx context.Context, actor *auth.User, hostID, connectionID idgen.ID, binding string, cols, rows int) (_ *Terminal, _ string, err error) {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	if err := s.authorizeSSH(ctx, actor, hostID, connectionID); err != nil {
		return nil, "", err
	}
	if s.vault == nil {
		return nil, "", credential.ErrUnavailable
	}
	if cols < 1 || cols > 1000 || rows < 1 || rows > 1000 {
		return nil, "", ErrInvalid
	}
	var c Connection
	var credentialID idgen.ID
	var encrypted []byte
	var credentialName, hostName string
	err = s.db.QueryRowContext(ctx, `SELECT c.id,c.host_id,c.name,c.address,c.port,c.username,k.kind,
c.host_key_sha256,c.host_key_algorithm,c.created_at,k.id,k.ciphertext,k.name,h.name FROM ssh_connections c JOIN credentials k ON k.id=c.credential_id JOIN hosts h ON h.id=c.host_id
WHERE c.id=$1 AND c.host_id=$2 AND h.removed_at IS NULL AND ($3='' OR c.trust_version::text=$3)`, connectionID, hostID, binding).
		Scan(&c.ID, &c.HostID, &c.Name, &c.Address, &c.Port, &c.Username, &c.AuthType, &c.HostKeySHA256, &c.HostKeyAlgorithm, &c.CreatedAt, &credentialID, &encrypted, &credentialName, &hostName)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", ErrNotFound
		}
		return nil, "", errors.New("查询 SSH 连接失败")
	}
	sessionID := uuid.NewString()
	c.CredentialID = &credentialID
	detail := connectionAudit(actor, c, credentialID, credentialName, hostName)
	detail.Outcome, detail.SessionID = "requested", sessionID
	detail.AuthenticationType, detail.Cols, detail.Rows = c.AuthType, cols, rows
	auditCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = s.audit.AuditEvent(auditCtx, actor.Username, "ssh.terminal.open.requested", strconv.FormatInt(int64(connectionID), 10), detail)
	cancel()
	if err != nil {
		return nil, sessionID, auth.ErrAuditUnavailable
	}
	detail.ReasonCode = "credential_unavailable"
	defer func() { s.recordCredentialFailure(actor, "ssh.terminal.open", connectionID, detail, &err) }()
	plain, err := s.vault.Open(strconv.FormatInt(int64(credentialID), 10), encrypted)
	if err != nil {
		return nil, sessionID, err
	}
	defer clear(plain)
	var secret secretData
	if err := json.Unmarshal(plain, &secret); err != nil {
		return nil, sessionID, errors.New("SSH 凭据格式无效")
	}
	var dial dialFunc
	if s.gateway != nil {
		dial = func(ctx context.Context, address string, port int) (net.Conn, error) {
			if binding != "" {
				return s.gateway.DialBoundSSH(ctx, actor, connectionID, address, port, binding)
			}
			return s.gateway.Dial(ctx, actor, "ssh", connectionID, address, port)
		}
	}
	detail.ReasonCode = "operation_failed"
	terminal, err := openTerminalWithDial(ctx, c, secret, cols, rows, dial)
	if err != nil {
		return nil, sessionID, err
	}
	auditCtx, cancel = context.WithTimeout(ctx, 5*time.Second)
	detail.Outcome, detail.ReasonCode = "succeeded", ""
	err = s.audit.AuditEvent(auditCtx, actor.Username, "ssh.terminal.opened", strconv.FormatInt(int64(connectionID), 10), detail)
	cancel()
	if err != nil {
		terminal.Close()
		detail.Outcome = "unknown"
		s.recordEnd(actor, connectionID, sessionID, "ssh.terminal.close", detail)
		return nil, sessionID, auth.ErrAuditUnavailable
	}
	s.mu.Lock()
	if s.active[connectionID] == nil {
		s.active[connectionID] = make(map[string]io.Closer)
	}
	s.active[connectionID][sessionID] = terminal
	s.terminalAudit[sessionID] = detail
	s.mu.Unlock()
	return terminal, sessionID, nil
}

func (s *Service) RecordClose(actor *auth.User, connectionID idgen.ID, sessionID string) {
	s.mu.Lock()
	delete(s.active[connectionID], sessionID)
	if len(s.active[connectionID]) == 0 {
		delete(s.active, connectionID)
	}
	s.mu.Unlock()
	s.recordEnd(actor, connectionID, sessionID, "ssh.terminal.close")
}

func (s *Service) recordEnd(actor *auth.User, connectionID idgen.ID, sessionID, action string, snapshots ...auth.AuditDetail) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	detail := credentialAudit(actor, 0, connectionID, 0, "")
	if len(snapshots) > 0 {
		detail = snapshots[0]
	} else {
		s.mu.Lock()
		if saved, ok := s.terminalAudit[sessionID]; ok {
			detail = saved
			delete(s.terminalAudit, sessionID)
		}
		s.mu.Unlock()
	}
	detail.Outcome, detail.SessionID = "unknown", sessionID
	_ = s.audit.AuditEvent(ctx, actor.Username, action, strconv.FormatInt(int64(connectionID), 10), detail)
}

// UpdateHostKey 只信任用户确认的观测值；重新探测及基线检查阻止过期确认。
func (s *Service) UpdateHostKey(ctx context.Context, actor *auth.User, hostID, connectionID idgen.ID, previous string, next HostKey, token string) (err error) {
	detail := credentialAudit(actor, 0, connectionID, hostID, "host_key_updated")
	detail.ResourceType = "ssh_connection"
	defer func() { s.recordCredentialFailure(actor, "ssh.host_key.update", connectionID, detail, &err) }()
	s.configMu.Lock()
	defer s.configMu.Unlock()
	if err := s.authorize(ctx, actor, hostID, authz.ManageSSH); err != nil {
		return err
	}
	if !validFingerprint(next.SHA256) || len(hostKeyAlgorithms(next.Algorithm)) == 0 || !validFingerprint(previous) || next.SHA256 == previous {
		return ErrInvalid
	}
	review, err := servertrust.Open(s.vault, sshReviewBinding(actor, hostID, connectionID), token)
	if err != nil || review.Previous != previous || review.Observed != next.SHA256 || review.Algorithm != next.Algorithm {
		return servertrust.ErrReview
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("更新 SSH 主机密钥失败")
	}
	defer tx.Rollback()
	if err := s.authorizeChange(ctx, tx, actor, hostID); err != nil {
		return err
	}
	if err := hostAuditName(ctx, tx, hostID, &detail); err != nil {
		return err
	}
	var current, address, revision string
	var port int
	if err := tx.QueryRowContext(ctx, "SELECT host_key_sha256,address,port,name,username,trust_version::text FROM ssh_connections WHERE id=$1 AND host_id=$2 FOR UPDATE", connectionID, hostID).Scan(&current, &address, &port, &detail.ResourceName, &detail.AuthenticationUsername, &revision); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return errors.New("读取 SSH 主机密钥失败")
	}
	detail.ConnectionName, detail.ResourceContext = detail.ResourceName, detail.AuthenticationUsername
	if current != previous || review.Revision != revision || review.Address != address || review.Port != port {
		return errors.New("主机密钥已被其他操作更新，请刷新后重新核对")
	}
	path := gateway.Path{}
	if s.gateway != nil {
		path, err = s.gateway.Get(ctx, "ssh", connectionID)
		if err != nil {
			return err
		}
	}
	route, err := servertrust.Route(ctx, tx, int64(path.SSH), int64(path.Agent), true)
	if err != nil || route != review.Route {
		return servertrust.ErrReview
	}
	observed, err := s.probePath(ctx, actor, path, address, port, next.Algorithm)
	if err != nil {
		return err
	}
	if !review.Expires.After(time.Now()) || *observed != next {
		return errors.New("服务器身份再次变化，请重新连接并确认")
	}
	if _, err := tx.ExecContext(ctx, "UPDATE ssh_connections SET host_key_sha256=$1,host_key_algorithm=$2,trust_version=gen_random_uuid() WHERE id=$3", next.SHA256, next.Algorithm, connectionID); err != nil {
		return errors.New("更新 SSH 主机密钥失败")
	}
	detail.PreviousPublicFingerprint, detail.PublicFingerprint = previous, next.SHA256
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "ssh.host_key.update", strconv.FormatInt(int64(connectionID), 10), detail); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		detail.Outcome = "unknown"
		return errors.New("更新 SSH 主机密钥失败")
	}
	s.mu.Lock()
	terminals := s.active[connectionID]
	delete(s.active, connectionID)
	s.mu.Unlock()
	for _, terminal := range terminals {
		terminal.Close()
	}
	return nil
}

// Production transaction authorization uses current facts under a user row lock.
// Development/test authorizers retain their explicitly injected policy.
func (s *Service) authorizeChange(ctx context.Context, tx *sql.Tx, actor *auth.User, host idgen.ID) error {
	if authorizer, ok := s.authorizer.(interface {
		CanManageSSHInTx(context.Context, *sql.Tx, *auth.User, idgen.ID) (bool, error)
	}); ok {
		allowed, err := authorizer.CanManageSSHInTx(ctx, tx, actor, host)
		if err != nil {
			return errors.New("SSH 管理授权检查失败")
		}
		if !allowed {
			return ErrDenied
		}
	}
	return nil
}
