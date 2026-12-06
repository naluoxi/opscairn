package auth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

type passkeyFlow struct {
	WebAuthn      webauthn.SessionData `json:"webauthn"`
	Name          string               `json:"name,omitempty"`
	Scope         *StepUpScope         `json:"scope,omitempty"`
	Pending       string               `json:"pending,omitempty"`
	RPID          string               `json:"rp_id"`
	ConfigVersion idgen.Long           `json:"config_version,omitempty"`
}

func (s *Service) loadPasskeys(ctx context.Context, tx *sql.Tx, u *account, rpID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT credential FROM account_passkeys WHERE user_id=$1 AND rp_id=$2 ORDER BY id`, u.ID, rpID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		var c webauthn.Credential
		if err := json.Unmarshal(raw, &c); err != nil {
			return err
		}
		u.Credentials = append(u.Credentials, c)
	}
	return rows.Err()
}

func (s *Service) BeginPasskeyRegistration(ctx context.Context, id idgen.ID, token, name string, proof Reauthentication) (any, string, error) {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || len([]rune(name)) < 1 || len([]rune(name)) > 64 {
		return nil, "", ErrFactor
	}
	if err := s.limitInlineProof(ctx, id, proof); err != nil {
		return nil, "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	login, err := s.currentLogin(ctx, tx, " FOR SHARE")
	if err != nil || login.passkeys == nil {
		return nil, "", ErrSecurityUnavailable
	}

	u, err := s.sessionAccount(ctx, tx, id, token)
	if err != nil {
		return nil, "", err
	}
	if err := s.verifyAction(ctx, tx, u, token, actionScope(addPasskey, token, name), proof); err != nil {
		return nil, "", err
	}
	if err := s.loadPasskeys(ctx, tx, u, login.cfg.Passkey.RPID); err != nil {
		return nil, "", err
	}
	if len(u.Credentials) >= 32 {
		return nil, "", ErrFactor
	}
	creation, data, err := login.passkeys.BeginRegistration(u, webauthn.WithExclusions(webauthn.Credentials(u.Credentials).CredentialDescriptors()))
	if err != nil {
		return nil, "", ErrFactor
	}
	data.Expires = time.Now().Add(flowTTL)
	raw, err := json.Marshal(passkeyFlow{WebAuthn: *data, Name: name, RPID: login.cfg.Passkey.RPID, ConfigVersion: login.version})
	if err != nil {
		return nil, "", err
	}
	flowToken, err := s.newFlow(ctx, tx, "passkey_register", id, secrets.Hash(token), raw)
	if err != nil {
		return nil, "", err
	}
	if err := s.securityAudit(ctx, tx, &u.User, "auth.passkey.begin", "passkey_registration_started"); err != nil {
		return nil, "", err
	}
	if err := securityCommit(tx); err != nil {
		return nil, "", err
	}
	return creation, flowToken, nil
}

func (s *Service) FinishPasskeyRegistration(ctx context.Context, id idgen.ID, token, flowToken string, r *http.Request) error {
	f, err := takeFlow(ctx, s.db, flowToken, "passkey_register")
	if err != nil {
		return err
	}
	if f.UserID != id || f.Session != secrets.Hash(token) {
		return ErrFactor
	}
	var data passkeyFlow
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	login, err := s.currentLogin(ctx, tx, " FOR SHARE")
	if err != nil || login.passkeys == nil {
		return ErrSecurityUnavailable
	}
	if json.Unmarshal(f.Payload, &data) != nil || data.ConfigVersion != login.version || data.RPID != login.cfg.Passkey.RPID {
		return ErrFactor
	}
	u, err := s.sessionAccount(ctx, tx, id, token)
	if err != nil {
		return err
	}
	if u.Version != f.Version || s.flowExpired(ctx, tx, f) || len(u.Secret) == 0 {
		return ErrFactor
	}
	if err := s.loadPasskeys(ctx, tx, u, login.cfg.Passkey.RPID); err != nil {
		return err
	}
	if len(u.Credentials) >= 32 {
		return ErrFactor
	}
	c, err := login.passkeys.FinishRegistration(u, data.WebAuthn, r)
	if err != nil {
		return ErrFactor
	}
	if !c.Flags.UserVerified {
		return ErrFactor
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO account_passkeys(id,user_id,name,rp_id,credential) VALUES($1,$2,$3,$4,$5)`, base64.RawURLEncoding.EncodeToString(c.ID), id, data.Name, login.cfg.Passkey.RPID, string(raw))
	if err != nil {
		return ErrFactor
	}
	if err := s.invalidateSecurity(ctx, tx, u, "auth.passkey.register"); err != nil {
		return err
	}
	return securityCommit(tx)
}

func (s *Service) DeletePasskey(ctx context.Context, id idgen.ID, token, keyID string, proof Reauthentication) error {
	if err := s.limitInlineProof(ctx, id, proof); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	u, err := s.sessionAccount(ctx, tx, id, token)
	if err != nil {
		return err
	}
	if err := s.verifyAction(ctx, tx, u, token, actionScope(revokePasskey, token, keyID), proof); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM account_passkeys WHERE id=$1 AND user_id=$2`, keyID, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrFactor
	}
	if err := s.invalidateSecurity(ctx, tx, u, "auth.passkey.delete"); err != nil {
		return err
	}
	return securityCommit(tx)
}

func (s *Service) RenamePasskey(ctx context.Context, id idgen.ID, token, keyID, name string, proof Reauthentication) error {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || len([]rune(name)) < 1 || len([]rune(name)) > 64 {
		return ErrFactor
	}
	if err := s.limitInlineProof(ctx, id, proof); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	u, err := s.sessionAccount(ctx, tx, id, token)
	if err != nil {
		return err
	}
	if err := s.verifyAction(ctx, tx, u, token, actionScope(renamePasskey, token, keyID, name), proof); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE account_passkeys SET name=$3 WHERE user_id=$1 AND id=$2`, id, keyID, name)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrFactor
	}
	if err := s.securityAudit(ctx, tx, &u.User, "auth.passkey.rename", "passkey_renamed"); err != nil {
		return err
	}
	return securityCommit(tx)
}

func (s *Service) BeginPasskeyLogin(ctx context.Context, pending string) (any, string, error) {
	var primary *flow
	if pending != "" {
		var err error
		primary, err = s.pendingFlow(ctx, pending)
		if err != nil {
			return nil, "", err
		}
		if err := s.RateLimit(ctx, "factor:"+fmt.Sprint(primary.UserID), 20); err != nil {
			return nil, "", err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	login, err := s.currentLogin(ctx, tx, " FOR SHARE")
	if err != nil || login.passkeys == nil {
		return nil, "", ErrSecurityUnavailable
	}
	var u *account
	purpose := "passkey_login"
	if primary != nil {
		u, err = s.checkFlowAccount(ctx, tx, primary)
		if err != nil {
			return nil, "", err
		}
		purpose = "passkey_mfa"
	}
	return s.beginPasskeyAssertion(ctx, tx, login, u, purpose, pendingDigest(pending), "", nil)
}

func (s *Service) beginPasskeyAssertion(ctx context.Context, tx *sql.Tx, login loginProviders, u *account, purpose, pending, sessionID string, scope *StepUpScope) (any, string, error) {
	var options *protocol.CredentialAssertion
	var data *webauthn.SessionData
	var id idgen.ID
	var err error
	if u != nil {
		if len(u.Secret) == 0 {
			return nil, "", ErrFactor
		}
		if err := s.loadPasskeys(ctx, tx, u, login.cfg.Passkey.RPID); err != nil {
			return nil, "", err
		}
		options, data, err = login.passkeys.BeginLogin(u, webauthn.WithUserVerification(protocol.VerificationRequired))
		id = u.ID
	} else {
		options, data, err = login.passkeys.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	}
	if err != nil {
		return nil, "", ErrFactor
	}
	data.Expires = time.Now().Add(flowTTL)
	raw, err := json.Marshal(passkeyFlow{WebAuthn: *data, Pending: pending, Scope: scope, RPID: login.cfg.Passkey.RPID, ConfigVersion: login.version})
	if err != nil {
		return nil, "", err
	}
	token, err := s.newFlow(ctx, tx, purpose, id, sessionID, raw)
	if err != nil {
		return nil, "", err
	}
	if err := securityCommit(tx); err != nil {
		return nil, "", err
	}
	return options, token, nil
}

func (f *flow) assertionData(login loginProviders, pending string) (passkeyFlow, error) {
	var data passkeyFlow
	if json.Unmarshal(f.Payload, &data) != nil || data.ConfigVersion != login.version || data.Pending != pendingDigest(pending) || data.RPID != login.cfg.Passkey.RPID {
		return passkeyFlow{}, ErrFactor
	}
	return data, nil
}

func (s *Service) finishAccountAssertion(ctx context.Context, tx *sql.Tx, login loginProviders, u *account, data webauthn.SessionData, r *http.Request) (*webauthn.Credential, error) {
	if err := s.loadPasskeys(ctx, tx, u, login.cfg.Passkey.RPID); err != nil {
		return nil, err
	}
	c, err := login.passkeys.FinishLogin(u, data, r)
	if err != nil {
		return nil, ErrFactor
	}
	return c, nil
}

func (s *Service) FinishPasskeyLogin(ctx context.Context, flowToken, pending string, r *http.Request) (*User, string, error) {
	purpose := "passkey_login"
	if pending != "" {
		purpose = "passkey_mfa"
	}
	f, err := takeFlow(ctx, s.db, flowToken, purpose)
	if err != nil {
		return nil, "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	login, err := s.currentLogin(ctx, tx, " FOR SHARE")
	if err != nil || login.passkeys == nil {
		return nil, "", ErrSecurityUnavailable
	}
	data, err := f.assertionData(login, pending)
	if err != nil {
		return nil, "", err
	}
	var u *account
	var c *webauthn.Credential
	if pending != "" {
		u, err = s.checkFlowAccount(ctx, tx, f)
		if err != nil {
			return nil, "", err
		}
		c, err = s.finishAccountAssertion(ctx, tx, login, u, data.WebAuthn, r)
		if err != nil {
			return nil, "", err
		}
		// A failed assertion leaves the primary login available for TOTP.
		// Claim it only in the transaction that issues the verified session.
		primary, err := takeFlow(ctx, tx, pending, "mfa")
		if err != nil {
			return nil, "", err
		}
		if primary.UserID != u.ID || primary.Version != u.Version || len(u.Secret) == 0 {
			return nil, "", ErrFactor
		}
		if chosenLoginLocale(ctx) == "" {
			ctx = WithLoginLocale(ctx, string(primary.Payload))
		}
	} else {
		var verified webauthn.User
		verified, c, err = login.passkeys.FinishPasskeyLogin(func(rawID, handle []byte) (webauthn.User, error) {
			var id idgen.ID
			if err := tx.QueryRowContext(ctx, `SELECT user_id FROM account_passkeys WHERE id=$1 AND rp_id=$2`, base64.RawURLEncoding.EncodeToString(rawID), login.cfg.Passkey.RPID).Scan(&id); err != nil {
				return nil, ErrFactor
			}
			user, err := s.loadAccount(ctx, tx, id)
			if err != nil {
				return nil, err
			}
			if s.flowExpired(ctx, tx, f) || user.Changed.After(f.Created) || !bytes.Equal(handle, user.Handle) || len(user.Secret) == 0 {
				return nil, ErrFactor
			}
			if err := s.loadPasskeys(ctx, tx, user, login.cfg.Passkey.RPID); err != nil {
				return nil, err
			}
			return user, nil
		}, data.WebAuthn, r)
		if verified != nil {
			u = verified.(*account)
		}
	}
	if err != nil || u == nil {
		return nil, "", ErrFactor
	}
	if err := recordPasskeyUse(ctx, tx, u, c); err != nil {
		return nil, "", err
	}
	token, err := s.createSecurityLogin(ctx, tx, u, "passkey")
	if err != nil {
		return nil, "", err
	}
	if err := securityCommit(tx); err != nil {
		return nil, "", err
	}
	return &u.User, token, nil
}

func recordPasskeyUse(ctx context.Context, tx *sql.Tx, u *account, c *webauthn.Credential) error {
	if c == nil || !c.Flags.UserVerified {
		return ErrFactor
	}
	// Upstream records CloneWarning as a signal; zero/non-increasing counters
	// on synced credentials do not by themselves invalidate a signed assertion.
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE account_passkeys SET credential=$3,last_used_at=clock_timestamp() WHERE id=$1 AND user_id=$2`, base64.RawURLEncoding.EncodeToString(c.ID), u.ID, string(raw))
	return err
}

func pendingDigest(token string) string {
	if token == "" {
		return ""
	}
	return secrets.Hash(token)
}
