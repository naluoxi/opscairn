package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"golang.org/x/oauth2"
)

func (s *Service) BeginGitHub(ctx context.Context, id idgen.ID, session string, proof Reauthentication) (string, string, error) {
	purpose := "github_login"
	if id > 0 {
		purpose = "github_bind"
		if err := s.limitInlineProof(ctx, id, proof); err != nil {
			return "", "", err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	login, err := s.currentLogin(ctx, tx, " FOR SHARE")
	if err != nil || login.github == nil || s.vault == nil {
		return "", "", ErrSecurityUnavailable
	}
	sessionHash := ""
	if id > 0 {
		u, err := s.sessionAccount(ctx, tx, id, session)
		if err != nil {
			return "", "", err
		}
		if err := s.verifyAction(ctx, tx, u, session, actionScope(bindGitHub, session), proof); err != nil {
			return "", "", err
		}
		sessionHash = secrets.Hash(session)
	}
	verifier := oauth2.GenerateVerifier()
	plaintext := verifier
	if id == 0 {
		if choice := chosenLoginLocale(ctx); choice != "" {
			plaintext += "\x00" + choice
		}
	}
	encrypted := s.vault.Seal(githubVerifierAAD(purpose, id, login.version), []byte(plaintext))
	state, err := s.newFlow(ctx, tx, purpose, id, sessionHash, encrypted)
	if err != nil {
		return "", "", err
	}
	if err := securityCommit(tx); err != nil {
		return "", "", err
	}
	target := login.github.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("allow_signup", "false"))
	return target, state, nil
}

func (s *Service) FinishGitHub(ctx context.Context, state, session, code string, bind bool) (*User, string, error) {
	if s.vault == nil {
		return nil, "", ErrSecurityUnavailable
	}
	purpose := "github_login"
	if bind {
		purpose = "github_bind"
	}
	f, err := takeFlow(ctx, s.db, state, purpose)
	if err != nil {
		return nil, "", err
	}
	if bind && (session == "" || f.Session != secrets.Hash(session)) {
		return nil, "", ErrFactor
	}
	login, err := s.currentLogin(ctx, s.db, "")
	if err != nil || login.github == nil {
		return nil, "", ErrSecurityUnavailable
	}
	verifier, err := s.vault.Open(githubVerifierAAD(purpose, f.UserID, login.version), f.Payload)
	if err != nil {
		return nil, "", ErrFactor
	}
	defer clear(verifier)
	// Older in-flight ceremonies contain just the PKCE verifier.
	if !bind {
		pkce, choice, _ := bytes.Cut(verifier, []byte{0})
		ctx = WithLoginLocale(ctx, string(choice))
		verifier = pkce
	}
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	exchangeCtx, cancel := context.WithTimeout(context.WithValue(ctx, oauth2.HTTPClient, client), 15*time.Second)
	defer cancel()
	access, err := login.github.Exchange(exchangeCtx, code, oauth2.VerifierOption(string(verifier)))
	if err != nil || access.AccessToken == "" {
		return nil, "", ErrFactor
	}
	req, err := http.NewRequestWithContext(exchangeCtx, http.MethodGet, login.githubUserURL, nil)
	if err != nil {
		return nil, "", ErrFactor
	}
	req.Header.Set("Authorization", "Bearer "+access.AccessToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	response, err := client.Do(req)
	if err != nil {
		return nil, "", ErrFactor
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, "", ErrFactor
	}
	var profile struct {
		ID    json.Number `json:"id"`
		Login string      `json:"login"`
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 65537))
	decoder.UseNumber()
	if decoder.Decode(&profile) != nil || len(profile.Login) < 1 || len(profile.Login) > 128 {
		return nil, "", ErrFactor
	}
	githubID, err := strconv.ParseInt(string(profile.ID), 10, 64)
	if err != nil || githubID <= 0 {
		return nil, "", ErrFactor
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	if s.loginSettingsDB {
		current, err := readLoginSettings(ctx, tx, " FOR SHARE")
		if err != nil || current.Version != login.version {
			return nil, "", ErrFactor
		}
	}
	var u *account
	if bind {
		u, err = s.sessionAccount(ctx, tx, f.UserID, session)
		if err != nil {
			return nil, "", err
		}
		if u.Version != f.Version || s.flowExpired(ctx, tx, f) {
			return nil, "", ErrFactor
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO account_github(github_id,user_id,login) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, strconv.FormatInt(githubID, 10), u.ID, profile.Login)
		if err != nil {
			return nil, "", err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return nil, "", err
		}
		if count != 1 {
			return nil, "", ErrFactor
		}
		if err := s.invalidateSecurity(ctx, tx, u, "auth.github.bind"); err != nil {
			return nil, "", err
		}
		if err := securityCommit(tx); err != nil {
			return nil, "", err
		}
		return &u.User, "", nil
	}
	var id idgen.ID
	if err := tx.QueryRowContext(ctx, `SELECT user_id FROM account_github WHERE github_id=$1`, strconv.FormatInt(githubID, 10)).Scan(&id); err != nil {
		return nil, "", ErrFactor
	}
	u, err = s.loadAccount(ctx, tx, id)
	if err != nil {
		return nil, "", err
	}
	// A binding may have been removed while waiting for the account lock.
	var stillBound bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_github WHERE github_id=$1 AND user_id=$2)`, strconv.FormatInt(githubID, 10), id).Scan(&stillBound); err != nil {
		return nil, "", err
	}
	if !stillBound || u.Changed.After(f.Created) || time.Since(f.Created) > flowTTL {
		return nil, "", ErrFactor
	}
	if len(u.Secret) > 0 {
		pending, err := s.newFlow(ctx, tx, "mfa", id, "", []byte(chosenLoginLocale(ctx)))
		if err != nil {
			return nil, "", err
		}
		if err := s.securityAudit(ctx, tx, &u.User, "auth.primary", "second_factor_required"); err != nil {
			return nil, "", err
		}
		if err := securityCommit(tx); err != nil {
			return nil, "", err
		}
		return &u.User, pending, ErrSecondFactor
	}
	token, err := s.createSecurityLogin(ctx, tx, u, "")
	if err != nil {
		return nil, "", err
	}
	if err := securityCommit(tx); err != nil {
		return nil, "", err
	}
	return &u.User, token, nil
}

func githubVerifierAAD(purpose string, id idgen.ID, version idgen.Long) string {
	return fmt.Sprintf("%s:%d:%d", purpose, id, version)
}

func (s *Service) UnbindGitHub(ctx context.Context, id idgen.ID, session string, proof Reauthentication) error {
	if err := s.limitInlineProof(ctx, id, proof); err != nil {
		return err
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
	if err := s.verifyAction(ctx, tx, u, session, actionScope(unbindGitHub, session), proof); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM account_github WHERE user_id=$1`, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrFactor
	}
	// Local accounts always retain their password, so removing GitHub never
	// removes the last primary login method.
	if err := s.invalidateSecurity(ctx, tx, u, "auth.github.unbind"); err != nil {
		return err
	}
	return securityCommit(tx)
}
