package sshaccess

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type CredentialView struct {
	ID         idgen.ID  `json:"id"`
	Name       string    `json:"name"`
	Username   string    `json:"username"`
	Kind       string    `json:"kind"`
	References int       `json:"references"`
	CreatedAt  time.Time `json:"created_at"`
}

type CredentialInput struct {
	Name       string `json:"name"`
	Username   string `json:"username"`
	Kind       string `json:"kind"`
	Password   string `json:"password"`
	PrivateKey string `json:"private_key"`
	Passphrase string `json:"passphrase"`
}

func (s *Service) credentialAdmin(ctx context.Context, actor *auth.User) (*authz.Service, error) {
	manager, ok := s.authorizer.(*authz.Service)
	if !ok {
		return nil, ErrDenied
	}
	allowed, err := manager.IsAdmin(ctx, actor)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrDenied
	}
	return manager, nil
}

func (s *Service) Credentials(ctx context.Context, actor *auth.User) ([]CredentialView, error) {
	return s.CredentialPage(ctx, actor, 0, 0)
}

// CredentialPage preserves the management view's sort order. A zero limit
// requests the full list used by the Web credential selector.
func (s *Service) CredentialPage(ctx context.Context, actor *auth.User, offset, limit int) ([]CredentialView, error) {
	if _, err := s.credentialAdmin(ctx, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT k.id,k.name,k.username,k.kind,(SELECT count(*) FROM ssh_connections c WHERE c.credential_id=k.id),k.created_at
FROM credentials k WHERE k.shared ORDER BY k.created_at DESC,k.id LIMIT NULLIF($1::int,0) OFFSET $2`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CredentialView{}
	for rows.Next() {
		var v CredentialView
		if err := rows.Scan(&v.ID, &v.Name, &v.Username, &v.Kind, &v.References, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Service) CreateCredential(ctx context.Context, actor *auth.User, input CredentialInput) (*CredentialView, error) {
	return s.createCredential(ctx, actor, input, nil)
}

func (s *Service) createCredential(ctx context.Context, actor *auth.User, input CredentialInput, check func(context.Context, *sql.Tx) error) (_ *CredentialView, err error) {
	var id idgen.ID
	detail := credentialAudit(actor, 0, 0, 0, "created")
	detail.ResourceType = "credential"
	defer func() { s.recordCredentialFailure(actor, "credential.create", id, detail, &err) }()
	manager, err := s.credentialAdmin(ctx, actor)
	if err != nil {
		return nil, err
	}
	if s.vault == nil {
		return nil, credential.ErrUnavailable
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 128 || input.Username == "" || len(input.Username) > 128 || strings.ContainsAny(input.Username, "\x00\r\n") {
		return nil, ErrInvalid
	}
	secret := secretData{input.Password, input.PrivateKey, input.Passphrase}
	if _, err := secret.authMethod(input.Kind); err != nil {
		return nil, err
	}
	tx, err := manager.AdminTransaction(ctx, actor)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if check != nil {
		if err := check(ctx, tx); err != nil {
			return nil, err
		}
	}
	v, err := s.insertCredential(ctx, tx, actor, input, &detail)
	id = detail.CredentialID
	if err != nil {
		return nil, err
	}
	err = tx.Commit()
	if err != nil {
		detail.Outcome = "unknown"
	}
	return v, err
}

func (s *Service) insertCredential(ctx context.Context, tx *sql.Tx, actor *auth.User, input CredentialInput, detail *auth.AuditDetail) (*CredentialView, error) {
	secret := secretData{input.Password, input.PrivateKey, input.Passphrase}
	id := s.ids.NewID()
	detail.CredentialID = id
	detail.AuthenticationType = input.Kind
	detail.ResourceName, detail.CredentialName = input.Name, input.Name
	detail.ResourceContext, detail.AuthenticationUsername = input.Username, input.Username
	plain, err := json.Marshal(secret)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	ciphertext := s.vault.Seal(strconv.FormatInt(int64(id), 10), plain)
	v := CredentialView{ID: id, Name: input.Name, Username: input.Username, Kind: input.Kind}
	if err := tx.QueryRowContext(ctx, `INSERT INTO credentials(id,name,username,kind,ciphertext,shared) VALUES($1,$2,$3,$4,$5,true) RETURNING created_at`, id, input.Name, input.Username, input.Kind, ciphertext).Scan(&v.CreatedAt); err != nil {
		return nil, err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "credential.create", strconv.FormatInt(int64(id), 10), *detail); err != nil {
		return nil, err
	}
	return &v, nil
}

// Secrets and login identity are immutable in the MVP. Replace references
// explicitly instead of changing authentication on unrelated assets silently.
func (s *Service) RenameCredential(ctx context.Context, actor *auth.User, id idgen.ID, name string) (err error) {
	detail := credentialAudit(actor, id, 0, 0, "renamed")
	detail.ResourceType = "credential"
	var previousName string
	defer func() {
		if err != nil && detail.Outcome != "unknown" {
			detail.ResourceName, detail.CredentialName = previousName, previousName
		}
		s.recordCredentialFailure(actor, "credential.rename", id, detail, &err)
	}()
	manager, err := s.credentialAdmin(ctx, actor)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 {
		return ErrInvalid
	}
	tx, err := manager.AdminTransaction(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, "SELECT name,username,kind FROM credentials WHERE id=$1 AND shared FOR UPDATE", id).Scan(&previousName, &detail.AuthenticationUsername, &detail.AuthenticationType); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	detail.ResourceName, detail.CredentialName = previousName, previousName
	detail.ResourceContext = detail.AuthenticationUsername
	result, err := tx.ExecContext(ctx, "UPDATE credentials SET name=$2 WHERE id=$1 AND shared", id, name)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	detail.PreviousResourceName, detail.PreviousCredentialName = previousName, previousName
	detail.ResourceName, detail.CredentialName = name, name
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "credential.rename", strconv.FormatInt(int64(id), 10), detail); err != nil {
		return err
	}
	err = tx.Commit()
	if err != nil {
		detail.Outcome = "unknown"
	}
	return err
}

func (s *Service) DeleteCredential(ctx context.Context, actor *auth.User, id idgen.ID) (err error) {
	detail := credentialAudit(actor, id, 0, 0, "deleted")
	detail.ResourceType = "credential"
	defer func() { s.recordCredentialFailure(actor, "credential.delete", id, detail, &err) }()
	manager, err := s.credentialAdmin(ctx, actor)
	if err != nil {
		return err
	}
	tx, err := manager.AdminTransaction(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var shared bool
	if err := tx.QueryRowContext(ctx, "SELECT shared,name,username,kind FROM credentials WHERE id=$1 FOR UPDATE", id).Scan(&shared, &detail.ResourceName, &detail.AuthenticationUsername, &detail.AuthenticationType); err != nil || !shared {
		return ErrNotFound
	}
	detail.CredentialName, detail.ResourceContext = detail.ResourceName, detail.AuthenticationUsername
	var used bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM ssh_connections WHERE credential_id=$1)", id).Scan(&used); err != nil {
		return err
	}
	if used {
		return errCredentialInUse
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM credentials WHERE id=$1", id); err != nil {
		return err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "credential.delete", strconv.FormatInt(int64(id), 10), detail); err != nil {
		return err
	}
	err = tx.Commit()
	if err != nil {
		detail.Outcome = "unknown"
	}
	return err
}

func (s *Service) sharedCredential(ctx context.Context, tx *sql.Tx, id idgen.ID) (string, string, string, error) {
	var username, kind, name string
	err := tx.QueryRowContext(ctx, "SELECT username,kind,name FROM credentials WHERE id=$1 AND shared FOR SHARE", id).Scan(&username, &kind, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", ErrNotFound
	}
	return username, kind, name, err
}

func (s *Service) saveReferenced(ctx context.Context, actor *auth.User, host, id idgen.ID, req CreateRequest) (*Connection, error) {
	return s.saveManaged(ctx, actor, host, id, req, nil)
}

// Register accepts a shared private key reference or creates a managed
// password with the asset's name in the same transaction as the connection.
func (s *Service) Register(ctx context.Context, actor *auth.User, host idgen.ID, req CreateRequest, check func(context.Context, *sql.Tx, string) error) (*Connection, error) {
	if check == nil || req.PrivateKey != "" || req.Passphrase != "" {
		return nil, ErrInvalid
	}
	if req.CredentialID == 0 {
		req.AuthType = "ssh_password"
		if err := validate(req); err != nil {
			return nil, err
		}
	} else if req.Username != "" || req.Password != "" || req.CredentialID < 0 {
		return nil, ErrInvalid
	}
	return s.saveManaged(ctx, actor, host, 0, req, check)
}

func (s *Service) saveManaged(ctx context.Context, actor *auth.User, host, id idgen.ID, req CreateRequest, check func(context.Context, *sql.Tx, string) error) (_ *Connection, err error) {
	detail := credentialAudit(actor, 0, id, host, "connection_updated")
	detail.ResourceType = "ssh_connection"
	var previousName, previousUsername string
	action := "ssh.connection.update"
	if id == 0 {
		action, detail.ChangeKind = "ssh.connection.create", "created"
	}
	defer func() {
		if err != nil && detail.Outcome != "unknown" && previousName != "" {
			detail.ResourceName, detail.ConnectionName = previousName, previousName
			detail.ResourceContext = previousUsername
		}
		s.recordCredentialFailure(actor, action, id, detail, &err)
	}()
	if err := s.authorize(ctx, actor, host, authz.ManageSSH); err != nil {
		return nil, err
	}
	if s.vault == nil {
		return nil, credential.ErrUnavailable
	}
	if req.Name == "" || len(req.Name) > 128 || !validAddress(req.Address, req.Port) || (check == nil && (req.CredentialID <= 0 || req.Password != "")) || req.PrivateKey != "" || req.Passphrase != "" {
		return nil, ErrInvalid
	}
	var key *HostKey
	var manager *authz.Service
	if check != nil {
		manager, err = s.credentialAdmin(ctx, actor)
		if err != nil {
			return nil, err
		}
		// Do not hold administrator or grant locks during a network handshake.
		key, err = s.probePath(ctx, actor, req.Gateway, req.Address, req.Port, "")
		if err != nil {
			return nil, err
		}
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	var tx *sql.Tx
	if manager != nil {
		tx, err = manager.AdminTransaction(ctx, actor)
	} else {
		tx, err = s.db.BeginTx(ctx, nil)
	}
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := s.authorizeChange(ctx, tx, actor, host); err != nil {
		return nil, err
	}
	if err := hostAuditName(ctx, tx, host, &detail); err != nil {
		return nil, err
	}
	username, kind, credentialName := req.Username, "ssh_password", detail.HostName
	if req.CredentialID != 0 {
		username, kind, credentialName, err = s.sharedCredential(ctx, tx, req.CredentialID)
		if err != nil {
			return nil, err
		}
		if check != nil && kind != "ssh_private_key" {
			return nil, ErrInvalid
		}
	}
	if check != nil {
		if err := check(ctx, tx, username); err != nil {
			return nil, err
		}
		if req.CredentialID == 0 {
			cd := credentialAudit(actor, 0, 0, host, "created")
			cd.HostName, cd.ResourceType = detail.HostName, "credential"
			v, err := s.insertCredential(ctx, tx, actor, CredentialInput{Name: credentialName, Username: username, Kind: kind, Password: req.Password}, &cd)
			if err != nil {
				return nil, err
			}
			req.CredentialID = v.ID
		}
	}
	detail.CredentialID, detail.AuthenticationType = req.CredentialID, kind
	detail.CredentialName, detail.AuthenticationUsername = credentialName, username
	detail.ResourceType, detail.ResourceContext = "ssh_connection", username
	if id != 0 {
		var address string
		var port int
		var old HostKey
		var previousCredential idgen.ID
		err := tx.QueryRowContext(ctx, "SELECT address,port,host_key_sha256,host_key_algorithm,credential_id,name,username FROM ssh_connections WHERE id=$1 AND host_id=$2 FOR UPDATE", id, host).Scan(&address, &port, &old.SHA256, &old.Algorithm, &previousCredential, &previousName, &previousUsername)
		if err == nil {
			detail.ResourceName, detail.ConnectionName = previousName, previousName
		}
		if previousCredential != req.CredentialID {
			detail.PreviousCredentialID = previousCredential
			if err == nil {
				if err := tx.QueryRowContext(ctx, "SELECT name FROM credentials WHERE id=$1 FOR SHARE", previousCredential).Scan(&detail.PreviousCredentialName); err != nil {
					return nil, err
				}
			}
			detail.ChangeKind = "credential_replaced"
			action = "ssh.connection.credential.replace"
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if address == req.Address && port == req.Port {
			key = &old
		}
	}
	if key == nil {
		key, err = s.probePath(ctx, actor, req.Gateway, req.Address, req.Port, "")
		if err != nil {
			return nil, err
		}
	}
	detail.PublicFingerprint = key.SHA256
	c := Connection{HostID: host, Name: req.Name, Address: req.Address, Port: req.Port, Username: username, AuthType: kind, HostKeySHA256: key.SHA256, HostKeyAlgorithm: key.Algorithm}
	if id == 0 {
		id = s.ids.NewID()
		err = tx.QueryRowContext(ctx, `INSERT INTO ssh_connections(id,host_id,name,address,port,username,credential_id,host_key_sha256,host_key_algorithm)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING created_at`, id, host, req.Name, req.Address, req.Port, username, req.CredentialID, key.SHA256, key.Algorithm).Scan(&c.CreatedAt)
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE ssh_connections SET name=$3,address=$4,port=$5,username=$6,credential_id=$7,host_key_sha256=$8,host_key_algorithm=$9,trust_version=gen_random_uuid()
WHERE id=$1 AND host_id=$2 RETURNING created_at`, id, host, req.Name, req.Address, req.Port, username, req.CredentialID, key.SHA256, key.Algorithm).Scan(&c.CreatedAt)
	}
	if err != nil {
		return nil, err
	}
	if s.gateway != nil {
		if err := s.gateway.Save(ctx, tx, "ssh", id, req.Gateway, req.Address, req.Port); err != nil {
			return nil, err
		}
	} else if !req.Gateway.Direct() {
		return nil, ErrInvalid
	}
	c.Gateway = req.Gateway
	c.ID = id
	c.CredentialID = &req.CredentialID
	detail.ConnectionID = id
	detail.ResourceName, detail.ConnectionName = req.Name, req.Name
	if previousName != "" && previousName != req.Name {
		detail.PreviousResourceName = previousName
	}
	detail.AuthenticationType = kind
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, action, strconv.FormatInt(int64(id), 10), detail); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		detail.Outcome = "unknown"
		if check != nil {
			return &c, err
		}
		return nil, err
	}
	s.closeConnection(id)
	return &c, nil
}

func (s *Service) Update(ctx context.Context, actor *auth.User, host, id idgen.ID, req CreateRequest) (*Connection, error) {
	return s.saveReferenced(ctx, actor, host, id, req)
}

func (s *Service) closeConnection(id idgen.ID) {
	s.mu.Lock()
	terminals := s.active[id]
	delete(s.active, id)
	s.mu.Unlock()
	for _, terminal := range terminals {
		terminal.Close()
	}
}
