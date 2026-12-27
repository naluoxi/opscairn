package oauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

var ErrUnsupportedGrant = errors.New("unsupported_grant_type")

type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
}

func validVerifier(verifier, challenge string) bool {
	const unreserved = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~"
	if len(verifier) < 43 || len(verifier) > 128 || strings.Trim(verifier, unreserved) != "" {
		return false
	}
	digest := sha256.Sum256([]byte(verifier))
	actual := base64.RawURLEncoding.EncodeToString(digest[:])
	return subtle.ConstantTimeCompare([]byte(actual), []byte(challenge)) == 1
}

// Exchange uses a row lock on the grant as the serialization point for
// redemption, rotation and revocation. A valid replay revokes its family.
func (s *Service) Exchange(ctx context.Context, v Settings, params url.Values) (TokenResponse, error) {
	if !validParams(params) || params.Get("client_id") == "" || params.Has("client_secret") {
		return TokenResponse{}, ErrInvalid
	}
	// A refresh can only renew its original single-resource grant. Changing
	// the issuer revokes all grants. Never accept an explicit different target.
	if (params.Get("grant_type") != "refresh_token" || params.Has("resource")) &&
		params.Get("resource") != v.Origin+ResourcePath {
		return TokenResponse{}, ErrInvalidTarget
	}
	var kind, token string
	switch params.Get("grant_type") {
	case "authorization_code":
		kind, token = "code", params.Get("code")
	case "refresh_token":
		kind, token = "refresh", params.Get("refresh_token")
	default:
		return TokenResponse{}, ErrUnsupportedGrant
	}
	if len(token) != 64 {
		return TokenResponse{}, ErrInvalidGrant
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TokenResponse{}, err
	}
	defer tx.Rollback()
	if err := lockSettings(ctx, tx, v); err != nil {
		return TokenResponse{}, err
	}
	hash := secrets.Hash(token)
	g, err := scanGrant(tx.QueryRowContext(ctx, selectGrant+` AND g.client_id=$1 AND g.id=(
SELECT grant_id FROM mcp_oauth_tokens WHERE token_hash=$2 AND kind=$3) FOR UPDATE OF g`, params.Get("client_id"), hash, kind))
	if err != nil {
		return TokenResponse{}, err
	}

	var uri, challenge string
	var spent bool
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(redirect_uri,''),COALESCE(challenge,''),spent_at IS NOT NULL
FROM mcp_oauth_tokens WHERE token_hash=$1 AND grant_id=$2 AND expires_at>clock_timestamp()`, hash, g.ID).
		Scan(&uri, &challenge, &spent)
	if err == sql.ErrNoRows {
		return TokenResponse{}, ErrInvalidGrant
	}
	if err != nil {
		return TokenResponse{}, err
	}
	if kind == "code" && (params.Get("redirect_uri") != uri || !validVerifier(params.Get("code_verifier"), challenge)) {
		return TokenResponse{}, ErrInvalidGrant
	}
	if spent {
		if err := s.revoke(ctx, tx, g, "replay"); err != nil {
			return TokenResponse{}, err
		}
		if err := s.commitRevocation(tx, g.ID); err != nil {
			return TokenResponse{}, err
		}
		return TokenResponse{}, ErrInvalidGrant
	}
	if params.Has("scope") {
		requested, err := requestedScopes(params.Get("scope"))
		if err != nil || len(requested) != len(g.Scopes) {
			return TokenResponse{}, ErrInvalidScope
		}
		for _, scope := range requested {
			if !g.HasScope(scope) {
				return TokenResponse{}, ErrInvalidScope
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_oauth_tokens SET spent_at=now() WHERE token_hash=$1`, hash); err != nil {
		return TokenResponse{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_oauth_tokens WHERE grant_id=$1 AND kind='access'`, g.ID); err != nil {
		return TokenResponse{}, err
	}
	if kind == "code" {
		if _, err := tx.ExecContext(ctx, `UPDATE mcp_grants SET issued_at=now() WHERE id=$1`, g.ID); err != nil {
			return TokenResponse{}, err
		}
	}
	response := TokenResponse{AccessToken: secrets.RandomHex(32), RefreshToken: secrets.RandomHex(32),
		TokenType: "Bearer", ExpiresIn: min(3600, int(time.Until(g.ExpiresAt)/time.Second)), Scope: strings.Join(g.Scopes, " ")}
	if response.ExpiresIn <= 0 {
		return TokenResponse{}, ErrInvalidGrant
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_oauth_tokens(token_hash,grant_id,kind,expires_at)
VALUES ($1,$2,'access',LEAST($3,now()+interval '1 hour')), ($4,$2,'refresh',$3)`,
		secrets.Hash(response.AccessToken), g.ID, g.ExpiresAt, secrets.Hash(response.RefreshToken)); err != nil {
		return TokenResponse{}, err
	}
	action := "mcp.token.issue"
	if kind == "refresh" {
		action = "mcp.token.refresh"
	}
	if err := s.auditGrant(ctx, tx, g, action, ""); err != nil {
		return TokenResponse{}, err
	}
	if err := tx.Commit(); err != nil {
		return TokenResponse{}, err
	}
	return response, nil
}
