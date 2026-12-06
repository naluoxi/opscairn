package auth

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

func (s *Service) stepUpAccount(ctx context.Context, tx *sql.Tx, id idgen.ID, session string) (loginProviders, *account, error) {
	// Use the same settings -> account -> session lock order as configuration updates.
	login, err := s.currentLogin(ctx, tx, " FOR SHARE")
	if err != nil {
		return login, nil, err
	}
	u, err := s.sessionAccount(ctx, tx, id, session)
	if err != nil {
		return login, nil, err
	}
	if login.passkeys == nil {
		return login, nil, ErrSecurityUnavailable
	}
	return login, u, nil
}

func (s *Service) BeginPasskeyStepUp(ctx context.Context, id idgen.ID, session string, scope *StepUpScope) (any, string, error) {
	if scope != nil && !scope.valid() {
		return nil, "", ErrFactor
	}
	if err := s.RateLimit(ctx, "factor:"+fmt.Sprint(id), 20); err != nil {
		return nil, "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	login, u, err := s.stepUpAccount(ctx, tx, id, session)
	if err != nil {
		return nil, "", err
	}
	return s.beginPasskeyAssertion(ctx, tx, login, u, "passkey_step_up", "", secrets.Hash(session), scope)
}

func (s *Service) FinishPasskeyStepUp(ctx context.Context, id idgen.ID, session, flowToken string, r *http.Request) (string, error) {
	f, err := takeFlow(ctx, s.db, flowToken, "passkey_step_up")
	if err != nil {
		return "", err
	}
	if f.UserID != id || f.Session != secrets.Hash(session) {
		return "", ErrFactor
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	login, u, err := s.stepUpAccount(ctx, tx, id, session)
	if err != nil {
		return "", err
	}
	if u.Version != f.Version || len(u.Secret) == 0 || s.flowExpired(ctx, tx, f) {
		return "", ErrFactor
	}
	data, err := f.assertionData(login, "")
	if err != nil {
		return "", err
	}
	credential, err := s.finishAccountAssertion(ctx, tx, login, u, data.WebAuthn, r)
	if err != nil {
		return "", err
	}
	if err := recordPasskeyUse(ctx, tx, u, credential); err != nil {
		return "", err
	}
	var ticket string
	if data.Scope == nil {
		// Previous Panel clients requested an unscoped recent-MFA confirmation.
		// It cannot be spent as fresh verification for any personal mutation.
		err = s.recordStepUp(ctx, tx, u, session, "passkey")
	} else {
		ticket, err = s.issueStepUpReceipt(ctx, tx, u, session, *data.Scope, "passkey")
	}
	if err != nil {
		return "", err
	}
	if err := securityCommit(tx); err != nil {
		return "", err
	}
	return ticket, nil
}
