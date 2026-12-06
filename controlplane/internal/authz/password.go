package authz

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"golang.org/x/crypto/bcrypt"
)

var ErrCurrentPassword = errors.New("当前密码不正确")

// ChangePassword changes only the current, authenticated local account. Password
// hashing happens before the access lock; the transaction then rechecks both the
// password snapshot and login session before revoking every login, including it.
func (s *Service) ChangePassword(ctx context.Context, actor *auth.User, token, currentPassword, newPassword string, verification ...auth.Reauthentication) (err error) {
	if actor == nil || actor.ID <= 0 || token == "" {
		return ErrDenied
	}
	commitAttempted := false
	var username string
	defer func() {
		if err != nil && !errors.Is(err, auth.ErrStepUpRequired) {
			err = s.recordPasswordChangeFailure(ctx, actor, username, err, commitAttempted)
		}
	}()
	if len(newPassword) < 12 || len(newPassword) > 72 || !utf8.ValidString(newPassword) {
		return ErrInvalid
	}
	var passwordHash string
	err = s.db.QueryRowContext(ctx, `SELECT u.username,u.password_hash FROM users u
JOIN sessions s ON s.user_id=u.id
WHERE u.id=$1 AND u.enabled AND s.id=$2 AND s.revoked_at IS NULL AND s.expires_at>now()`, actor.ID, secrets.Hash(token)).Scan(&username, &passwordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDenied
	}
	if err != nil {
		return err
	}
	if currentPassword == "" || len(currentPassword) > 72 || !utf8.ValidString(currentPassword) || bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(currentPassword)) != nil {
		return ErrCurrentPassword
	}
	hash, err := s.audit.HashPassword(newPassword)
	if err != nil {
		return err
	}
	if err := s.audit.RateLimit(ctx, fmt.Sprintf("factor:%d", actor.ID), 20); err != nil {
		return err
	}
	s.access.Lock()
	defer s.access.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var currentHash string
	err = tx.QueryRowContext(ctx, "SELECT username,password_hash FROM users WHERE id=$1 AND enabled FOR UPDATE", actor.ID).Scan(&username, &currentHash)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDenied
	}
	if err != nil {
		return err
	}
	var session string
	err = tx.QueryRowContext(ctx, `SELECT id FROM sessions
WHERE id=$1 AND user_id=$2 AND revoked_at IS NULL FOR UPDATE`, secrets.Hash(token), actor.ID).Scan(&session)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDenied
	}
	if err != nil {
		return err
	}
	// Check the wall clock after acquiring both rows. now() is fixed at BEGIN,
	// and a predicate evaluated before a row-lock wait can also become stale.
	var sessionValid bool
	if err := tx.QueryRowContext(ctx, "SELECT expires_at>clock_timestamp() FROM sessions WHERE id=$1", session).Scan(&sessionValid); err != nil {
		return err
	}
	if !sessionValid {
		return ErrDenied
	}
	var proof auth.Reauthentication
	if len(verification) > 0 {
		proof = verification[0]
	}
	if err := s.audit.VerifyPasswordChangeFactor(ctx, tx, actor.ID, token, newPassword, proof); err != nil {
		return err
	}
	if currentHash != passwordHash {
		return ErrCurrentPassword
	}
	if _, err := tx.ExecContext(ctx, "UPDATE users SET password_hash=$2,updated_at=now() WHERE id=$1", actor.ID, string(hash)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE sessions SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL", actor.ID); err != nil {
		return err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, username, "user.password.change", fmt.Sprint(actor.ID), auth.AuditDetail{
		ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ChangeKind: "password_changed",
		ChangedFields: []string{"password", "sessions_revoked"},
		ResourceType:  "user", ResourceName: username, UserName: username,
	}); err != nil {
		return err
	}
	commitAttempted = true
	if err := tx.Commit(); err != nil {
		return err
	}
	s.recheck(actor.ID)
	return nil
}

func (s *Service) recordPasswordChangeFailure(ctx context.Context, actor *auth.User, username string, cause error, commitAttempted bool) error {
	detail := auth.AuditDetail{ActorType: "user", ActorID: actor.ID, Outcome: "failed", ReasonCode: "storage_error", ChangeKind: "password_changed", ResourceType: "user", ResourceName: username, UserName: username}
	switch {
	case errors.Is(cause, ErrDenied):
		detail.Outcome, detail.ReasonCode = "denied", "access_denied"
	case errors.Is(cause, ErrInvalid):
		detail.ReasonCode = "invalid_input"
	case errors.Is(cause, auth.ErrFactor), errors.Is(cause, ErrCurrentPassword):
		detail.ReasonCode = "authentication_failed"
	case errors.Is(cause, auth.ErrAuditUnavailable):
		detail.ReasonCode = "audit_unavailable"
	}
	if commitAttempted {
		detail.Outcome = "unknown"
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	name := username
	if name == "" {
		name = actor.Username
	}
	if err := s.audit.AuditEvent(auditCtx, name, "user.password.change.failed", fmt.Sprint(actor.ID), detail); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}
