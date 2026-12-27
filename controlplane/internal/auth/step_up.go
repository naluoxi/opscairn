package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

const (
	saveSSHProtection = "ssh_gateway.protection.update"
	createSSHBan      = "ssh_gateway.ban.create"
	releaseSSHBan     = "ssh_gateway.ban.release"
	saveLoginSettings = "login_settings.update"
	resetUserMFA      = "user.mfa.reset"
	resetUserPassword = "user.password.reset"
	bindGitHub        = "github.bind"
	unbindGitHub      = "github.unbind"
	changeUsername    = "profile.username"
	changePassword    = "password.change"
	addPasskey        = "passkey.register"
	renamePasskey     = "passkey.rename"
	revokePasskey     = "passkey.delete"
)

type stepUpPolicy struct {
	recent      bool
	requiresMFA bool
}

var stepUpPolicies = map[string]stepUpPolicy{
	"ssh_gateway.ca.rotate":       {},
	"ssh_gateway.ca.update":       {},
	"ssh_gateway.listen.policy":   {},
	"ssh_gateway.server.update":   {},
	"ssh_gateway.host_key.rotate": {},
	"ssh_gateway.key.add":         {},
	"ssh_gateway.key.revoke":      {},
	saveSSHProtection:             {},
	createSSHBan:                  {},
	releaseSSHBan:                 {},
	saveLoginSettings:             {recent: true},
	resetUserMFA:                  {recent: true},
	resetUserPassword:             {},
	bindGitHub:                    {},
	unbindGitHub:                  {},
	changeUsername:                {},
	changePassword:                {},
	addPasskey:                    {requiresMFA: true},
	renamePasskey:                 {requiresMFA: true, recent: true},
	revokePasskey:                 {requiresMFA: true},
}

// Each business endpoint derives its own scope. The browser only echoes it.
// Keying the target digest with the session secret avoids storing a guessable
// digest of sensitive input (in particular a proposed replacement password).
type StepUpScope struct {
	Operation string `json:"operation"`
	Target    string `json:"target"`
}

func actionScope(operation, session string, target ...string) StepUpScope {
	mac := hmac.New(sha256.New, []byte(session))
	_ = json.NewEncoder(mac).Encode(append([]string{operation}, target...))
	return StepUpScope{Operation: operation, Target: hex.EncodeToString(mac.Sum(nil))}
}

func PasswordResetScope(session string, target idgen.ID, replacement string) StepUpScope {
	return actionScope(resetUserPassword, session, fmt.Sprint(target), replacement)
}

func SSHListenerScope(session string, id idgen.ID, version, mode string) StepUpScope {
	return actionScope("ssh_gateway.listen.policy", session, fmt.Sprint(id), version, mode)
}

func SSHProtectionScope(session, data string) StepUpScope {
	return actionScope(saveSSHProtection, session, data)
}

func SSHBanScope(session, data string, release bool) StepUpScope {
	if release {
		return actionScope(releaseSSHBan, session, data)
	}
	return actionScope(createSSHBan, session, data)
}

func SSHKeyScope(session, name, fingerprint string) StepUpScope {
	return actionScope("ssh_gateway.key.add", session, name, fingerprint)
}

func SSHKeyRevokeScope(session string, id idgen.ID) StepUpScope {
	return actionScope("ssh_gateway.key.revoke", session, fmt.Sprint(id))
}

func (scope StepUpScope) valid() bool {
	_, known := stepUpPolicies[scope.Operation]
	target, err := hex.DecodeString(scope.Target)
	return known && err == nil && len(target) == sha256.Size
}

func (scope StepUpScope) Error() string { return ErrStepUpRequired.Error() }
func (scope StepUpScope) Unwrap() error { return ErrStepUpRequired }

type stepUpReceipt struct {
	Scope  StepUpScope `json:"scope"`
	Method string      `json:"method"`
}

func (s *Service) issueStepUpReceipt(ctx context.Context, tx *sql.Tx, u *account, session string, scope StepUpScope, method string) (string, error) {
	if method != "password" {
		if err := s.recordStepUp(ctx, tx, u, session, method); err != nil {
			return "", err
		}
	}
	payload, err := json.Marshal(stepUpReceipt{Scope: scope, Method: method})
	if err != nil {
		return "", err
	}
	return s.newFlow(ctx, tx, "step_up_verified", u.ID, secrets.Hash(session), payload)
}

func (s *Service) consumeStepUpReceipt(ctx context.Context, tx *sql.Tx, u *account, session string, scope StepUpScope, token string) error {
	if len(token) != 64 {
		return ErrFactor
	}
	var payload []byte
	var unexpired bool
	err := tx.QueryRowContext(ctx, `DELETE FROM auth_flows WHERE id=$1 AND purpose='step_up_verified'
AND user_id=$2 AND session_id=$3 AND security_version=$4 RETURNING payload,expires_at>clock_timestamp()`,
		secrets.Hash(token), u.ID, secrets.Hash(session), u.Version).Scan(&payload, &unexpired)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !unexpired {
		return ErrFactor
	}
	if err != nil {
		return err
	}
	var receipt stepUpReceipt
	if json.Unmarshal(payload, &receipt) != nil || receipt.Scope != scope {
		return ErrFactor
	}
	switch receipt.Method {
	case "passkey", "totp":
		if len(u.Secret) > 0 {
			return nil
		}
	case "password":
		if len(u.Secret) == 0 && !stepUpPolicies[scope.Operation].requiresMFA {
			return nil
		}
	}
	return ErrFactor
}

func (s *Service) verifyStepUpCredentials(ctx context.Context, tx *sql.Tx, u *account, session string, scope StepUpScope, proof Reauthentication) (string, error) {
	if !scope.valid() || proof.Ticket != "" || !proof.hasCredentials() {
		return "", ErrFactor
	}
	if err := s.reauthenticate(ctx, tx, u, proof, stepUpPolicies[scope.Operation].requiresMFA); err != nil {
		return "", err
	}
	method := "password"
	if len(u.Secret) > 0 {
		method = "totp"
	}
	return s.issueStepUpReceipt(ctx, tx, u, session, scope, method)
}

// Counting attempts to verify a factor separately from presenting a receipt
// keeps opening a dialog or reusing a recent MFA from exhausting the limit.
func (s *Service) limitInlineProof(ctx context.Context, id idgen.ID, proof Reauthentication) error {
	if !proof.hasCredentials() {
		return nil
	}
	return s.RateLimit(ctx, "factor:"+fmt.Sprint(id), 20)
}

func (s *Service) VerifyStepUp(ctx context.Context, id idgen.ID, session string, scope StepUpScope, proof Reauthentication) (string, error) {
	if err := s.RateLimit(ctx, "factor:"+fmt.Sprint(id), 20); err != nil {
		return "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	u, err := s.sessionAccount(ctx, tx, id, session)
	if err != nil {
		return "", err
	}
	ticket, err := s.verifyStepUpCredentials(ctx, tx, u, session, scope, proof)
	if err != nil {
		return "", err
	}
	if err := securityCommit(tx); err != nil {
		return "", err
	}
	return ticket, nil
}

// The caller holds the account and live session locks and retains responsibility
// for business authorization. Receipt deletion commits with the protected change.
func (s *Service) verifyAction(ctx context.Context, tx *sql.Tx, u *account, session string, scope StepUpScope, proof Reauthentication) error {
	policy, known := stepUpPolicies[scope.Operation]
	if !known || (policy.requiresMFA && len(u.Secret) == 0) {
		return ErrFactor
	}
	if proof.hasCredentials() {
		// Older clients present their factor directly to the mutation. Issue and
		// spend the same scoped receipt within this transaction.
		ticket, err := s.verifyStepUpCredentials(ctx, tx, u, session, scope, proof)
		if err != nil {
			return err
		}
		proof.Ticket = ticket
	}
	if proof.Ticket != "" {
		return s.consumeStepUpReceipt(ctx, tx, u, session, scope, proof.Ticket)
	}
	if policy.recent && len(u.Secret) > 0 {
		var recent bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions WHERE id=$1 AND user_id=$2
AND revoked_at IS NULL AND expires_at>clock_timestamp() AND strong_auth_at>clock_timestamp()-interval '15 minutes'
AND strong_auth_at >= $3)`, secrets.Hash(session), u.ID, u.Changed).Scan(&recent)
		if err != nil {
			return err
		}
		if recent {
			return nil
		}
	}
	return scope
}

// VerifySessionTicket locks the acting account and its live session. The caller
// derives the scope and commits receipt consumption with the protected write.
func (s *Service) VerifySessionTicket(ctx context.Context, tx *sql.Tx, actor idgen.ID, session string, scope StepUpScope, ticket string) error {
	u, err := s.sessionAccount(ctx, tx, actor, session)
	if err != nil {
		return err
	}
	return s.verifyAction(ctx, tx, u, session, scope, Reauthentication{Ticket: ticket})
}

// ChangePassword already verified the current password and locked the same
// account and session. A factor change between requests is rechecked here.
func (s *Service) VerifyPasswordChangeFactor(ctx context.Context, tx *sql.Tx, id idgen.ID, session, replacement string, proof Reauthentication) error {
	u, err := s.loadAccount(ctx, tx, id)
	if err != nil {
		return err
	}
	scope := actionScope(changePassword, session, replacement)
	if len(u.Secret) == 0 && proof == (Reauthentication{}) {
		proof.Ticket, err = s.issueStepUpReceipt(ctx, tx, u, session, scope, "password")
		if err != nil {
			return err
		}
	}
	return s.verifyAction(ctx, tx, u, session, scope, proof)
}
