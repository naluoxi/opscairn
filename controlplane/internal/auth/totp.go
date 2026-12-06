package auth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"image/png"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

type TOTPSetup struct {
	Secret string `json:"secret"`
	URL    string `json:"url"`
	QR     string `json:"qr"`
}

func (s *Service) verifyOTP(ctx context.Context, tx *sql.Tx, u *account, code string) error {
	if s.vault == nil || len(u.Secret) == 0 || len(code) != 6 {
		return ErrFactor
	}
	plain, err := s.vault.Open(totpAAD(u.ID), u.Secret)
	if err != nil {
		return ErrSecurityUnavailable
	}
	defer clear(plain)
	step, err := matchingTOTPStep(string(plain), code, time.Now(), u.Step)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE users SET totp_last_step=$2 WHERE id=$1`, u.ID, step)
	return err
}

func matchingTOTPStep(secret, code string, at time.Time, last int64) (int64, error) {
	current := at.Unix() / 30
	for _, delta := range []int64{0, -1, 1} {
		step := current + delta
		if step <= last {
			continue
		}
		ok, err := totp.ValidateCustom(code, secret, time.Unix(step*30, 0), totp.ValidateOpts{Period: 30, Skew: 0, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if err == nil && ok {
			return step, nil
		}
	}
	return 0, ErrFactor
}

func (s *Service) BeginTOTP(ctx context.Context, id idgen.ID, token string, proof Reauthentication) (*TOTPSetup, string, error) {
	if s.vault == nil || !s.security.CookieSecure || s.security.Disabled {
		return nil, "", ErrSecurityUnavailable
	}
	if err := s.RateLimit(ctx, "factor:"+fmt.Sprint(id), 20); err != nil {
		return nil, "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	u, err := s.sessionAccount(ctx, tx, id, token)
	if err != nil {
		return nil, "", err
	}
	if len(u.Secret) > 0 {
		return nil, "", ErrFactor
	}
	if err := s.reauthenticate(ctx, tx, u, proof, false); err != nil {
		return nil, "", err
	}
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "OpsCairn", AccountName: u.Username, SecretSize: 20})
	if err != nil {
		return nil, "", err
	}
	encrypted := s.vault.Seal(totpAAD(id), []byte(key.Secret()))
	_, err = tx.ExecContext(ctx, `DELETE FROM auth_flows WHERE user_id=$1 AND purpose='totp_setup'`, id)
	if err != nil {
		return nil, "", err
	}
	flowToken, err := s.newFlow(ctx, tx, "totp_setup", id, secrets.Hash(token), encrypted)
	if err != nil {
		return nil, "", err
	}
	img, err := key.Image(200, 200)
	if err != nil {
		return nil, "", err
	}
	var image bytes.Buffer
	if err := png.Encode(&image, img); err != nil {
		return nil, "", err
	}
	if err := s.securityAudit(ctx, tx, &u.User, "auth.totp.begin", "totp_setup_started"); err != nil {
		return nil, "", err
	}
	if err := securityCommit(tx); err != nil {
		return nil, "", err
	}
	return &TOTPSetup{Secret: key.Secret(), URL: key.URL(), QR: "data:image/png;base64," + base64.StdEncoding.EncodeToString(image.Bytes())}, flowToken, nil
}

func (s *Service) FinishTOTP(ctx context.Context, id idgen.ID, session, flowToken, code string) error {
	if err := s.RateLimit(ctx, "factor:"+fmt.Sprint(id), 20); err != nil {
		return err
	}
	f, err := takeFlow(ctx, s.db, flowToken, "totp_setup")
	if err != nil {
		return err
	}
	if f.UserID != id || f.Session != secrets.Hash(session) {
		return ErrFactor
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	u, err := s.sessionAccount(ctx, tx, id, session)
	if err != nil {
		return err
	}
	if u.Version != f.Version || s.flowExpired(ctx, tx, f) || len(u.Secret) > 0 {
		return ErrFactor
	}
	u.Secret = f.Payload
	if err := s.verifyOTP(ctx, tx, u, code); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET totp_secret=$2 WHERE id=$1`, id, f.Payload); err != nil {
		return err
	}
	if err := s.invalidateSecurity(ctx, tx, u, "auth.totp.enable"); err != nil {
		return err
	}
	return securityCommit(tx)
}

func (s *Service) DisableTOTP(ctx context.Context, id idgen.ID, token, code string) error {
	if err := s.RateLimit(ctx, "factor:"+fmt.Sprint(id), 20); err != nil {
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
	if err := s.verifyOTP(ctx, tx, u, code); err != nil {
		return err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM account_passkeys WHERE user_id=$1`, id).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return ErrPasskeysRemain
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET totp_secret=NULL,totp_last_step=-1 WHERE id=$1`, id); err != nil {
		return err
	}
	if err := s.invalidateSecurity(ctx, tx, u, "auth.totp.disable"); err != nil {
		return err
	}
	return securityCommit(tx)
}

func (s *Service) FinishOTPLogin(ctx context.Context, pending, code string) (*User, string, error) {
	f, err := takeFlow(ctx, s.db, pending, "mfa")
	if err != nil {
		return nil, "", err
	}
	if err := s.RateLimit(ctx, "factor:"+fmt.Sprint(f.UserID), 20); err != nil {
		return nil, "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	u, err := s.checkFlowAccount(ctx, tx, f)
	if err != nil {
		return nil, "", err
	}
	if err := s.verifyOTP(ctx, tx, u, code); err != nil {
		return nil, "", err
	}
	if chosenLoginLocale(ctx) == "" {
		ctx = WithLoginLocale(ctx, string(f.Payload))
	}
	token, err := s.createSecurityLogin(ctx, tx, u, "totp")
	if err != nil {
		return nil, "", err
	}
	if err := securityCommit(tx); err != nil {
		return nil, "", err
	}
	return &u.User, token, nil
}

// ResetMFA is the local operator path. Its caller must display the exact target
// and confirm it before invocation. It never changes password/role/ACL/GitHub.
func (s *Service) ResetMFA(ctx context.Context, id idgen.ID) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	u, err := s.loadAccount(ctx, tx, id, true)
	if err != nil {
		return err
	}
	if err := s.resetMFAInTx(ctx, tx, u); err != nil {
		return err
	}
	if err := s.AuditEventInTx(ctx, tx, "local-cli", "auth.mfa.reset", fmt.Sprint(id), AuditDetail{ActorType: "cli", Outcome: "succeeded", ChangeKind: "mfa_reset", ResourceType: "user", ResourceName: u.Username, UserName: u.Username}); err != nil {
		return err
	}
	return securityCommit(tx)
}
func (s *Service) resetMFAInTx(ctx context.Context, tx *sql.Tx, u *account) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM account_passkeys WHERE user_id=$1`, u.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET totp_secret=NULL,totp_last_step=-1 WHERE id=$1`, u.ID); err != nil {
		return err
	}
	return s.RevokeAccountAuthenticationInTx(ctx, tx, u.ID)
}

func (s *Service) ResetOtherMFA(ctx context.Context, actor idgen.ID, token string, target idgen.ID, proof Reauthentication) error {
	if actor == target {
		return ErrSecurityDenied
	}
	if err := s.limitInlineProof(ctx, actor, proof); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Same lock as role management: target cannot become admin between check
	// and reset. This also keeps lock ordering consistent with admin changes.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(140017055)`); err != nil {
		return err
	}
	admin, err := s.sessionAccount(ctx, tx, actor, token)
	if err != nil {
		return err
	}
	if admin.Role != "admin" {
		return ErrSecurityDenied
	}
	u, err := s.loadAccount(ctx, tx, target, true)
	if err != nil {
		return err
	}
	if u.Role == "admin" {
		return ErrSecurityDenied
	}
	if err := s.verifyAction(ctx, tx, admin, token, actionScope(resetUserMFA, token, fmt.Sprint(target)), proof); err != nil {
		return err
	}
	if err := s.resetMFAInTx(ctx, tx, u); err != nil {
		return err
	}
	if err := s.AuditEventInTx(ctx, tx, admin.Username, "user.mfa.reset", fmt.Sprint(target), AuditDetail{ActorType: "user", ActorID: actor, Outcome: "succeeded", ChangeKind: "mfa_reset", ResourceType: "user", ResourceName: u.Username, UserName: u.Username}); err != nil {
		return err
	}
	return securityCommit(tx)
}

func (s *Service) pendingFlow(ctx context.Context, token string) (*flow, error) {
	f := &flow{}
	err := s.db.QueryRowContext(ctx, `SELECT user_id,security_version,session_id,payload,created_at,expires_at FROM auth_flows WHERE id=$1 AND purpose='mfa' AND expires_at>clock_timestamp()`, secrets.Hash(token)).Scan(&f.UserID, &f.Version, &f.Session, &f.Payload, &f.Created, &f.Expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrFactor
	}
	return f, err
}
