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
	if u.Role != "admin" {
		return login, nil, ErrAdminRequired
	}
	if login.passkeys == nil {
		return login, nil, ErrSecurityUnavailable
	}
	return login, u, nil
}

func (s *Service) BeginPasskeyStepUp(ctx context.Context, id idgen.ID, session string) (any, string, error) {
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
	return s.beginPasskeyAssertion(ctx, tx, login, u, "passkey_step_up", "", secrets.Hash(session))
}

func (s *Service) FinishPasskeyStepUp(ctx context.Context, id idgen.ID, session, flowToken string, r *http.Request) error {
	f, err := s.takeFlow(ctx, flowToken, "passkey_step_up")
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
	login, u, err := s.stepUpAccount(ctx, tx, id, session)
	if err != nil {
		return err
	}
	if u.Version != f.Version || len(u.Secret) == 0 || s.flowExpired(ctx, tx, f) {
		return ErrFactor
	}
	data, err := f.assertionData(login, "")
	if err != nil {
		return err
	}
	credential, err := s.finishAccountAssertion(ctx, tx, login, u, data, r)
	if err != nil {
		return err
	}
	if err := recordPasskeyUse(ctx, tx, u, credential); err != nil {
		return err
	}
	if err := s.recordStepUp(ctx, tx, u, session, "passkey"); err != nil {
		return err
	}
	return securityCommit(tx)
}
