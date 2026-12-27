package oauth

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

type Consent struct {
	UserID         idgen.ID  `json:"user_id"`
	ClientID       string    `json:"client_id"`
	ClientName     string    `json:"client_name"`
	Registration   string    `json:"registration"`
	RedirectURI    string    `json:"redirect_uri"`
	Scopes         []string  `json:"scopes"`
	ExpiresAt      time.Time `json:"expires_at"`
	MaxGrantExpiry time.Time `json:"max_grant_expiry"`
}

type Decision struct {
	Note         string     `json:"note"`
	RequestID    string     `json:"request_id"`
	Allow        *bool      `json:"allow"`
	Scopes       []string   `json:"scopes"`
	AllResources bool       `json:"all_resources"`
	HostIDs      []idgen.ID `json:"host_ids"`
	DatabaseIDs  []idgen.ID `json:"database_ids"`
	ExpiresAt    time.Time  `json:"expires_at"`
}

func validParams(params url.Values) bool {
	for _, values := range params {
		if len(values) != 1 || len(values[0]) > 2048 || !utf8.ValidString(values[0]) || strings.ContainsFunc(values[0], unicode.IsControl) {
			return false
		}
	}
	// Client scope is advisory. Validate only its wire format (RFC 6749
	// section 3.3), never use its contents to select Panel permissions.
	if raw := params.Get("scope"); raw != "" {
		for token := range strings.SplitSeq(raw, " ") {
			if token == "" || strings.ContainsFunc(token, func(r rune) bool {
				return r < '!' || r > '~' || r == '"' || r == '\\'
			}) {
				return false
			}
		}
	}
	return true
}

// File edits need a snapshot read under the same grant. Never add read
// access implicitly when a client asks only for writes.
func validFileScopes(selected []string) bool {
	return !slices.Contains(selected, "files.write") || slices.Contains(selected, "files.read")
}

// Authorize creates a one-time handle. Only this handle is exposed to the
// SPA while login and explicit user consent take place.
func (s *Service) Authorize(ctx context.Context, v Settings, params url.Values) (string, error) {
	id, uri := params.Get("client_id"), params.Get("redirect_uri")
	challenge := params.Get("code_challenge")
	if !validParams(params) || id == "" || uri == "" || params.Get("response_type") != "code" ||
		params.Get("code_challenge_method") != "S256" || params.Has("request") || params.Has("request_uri") ||
		(params.Has("response_mode") && params.Get("response_mode") != "query") {
		return "", ErrInvalid
	}
	if params.Get("resource") != v.Origin+ResourcePath {
		return "", ErrInvalidTarget
	}
	digest, err := base64.RawURLEncoding.Strict().DecodeString(challenge)
	if err != nil || len(digest) != 32 {
		return "", ErrInvalid
	}
	c, err := s.client(ctx, id)
	if err != nil {
		return "", err
	}
	if !c.allowsRedirect(uri) {
		return "", ErrInvalid
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := lockSettings(ctx, tx, v); err != nil {
		return "", err
	}
	handle := secrets.RandomHex(32)
	if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_oauth_requests
(request_hash,client_id,client_name,redirect_uri,challenge,state,scopes,expires_at)
VALUES($1,$2,$3,$4,$5,$6,$7,now()+interval '10 minutes')`, secrets.Hash(handle), c.ID, c.Name, uri, challenge,
		params.Get("state"), strings.Join(scopes, " ")); err != nil {
		return "", err
	}
	return handle, tx.Commit()
}

func (s *Service) Consent(ctx context.Context, actor *auth.User, session, handle string) (Consent, error) {
	if actor == nil || actor.ID <= 0 || session == "" || len(handle) != 64 {
		return Consent{}, ErrInvalid
	}
	v := Consent{UserID: actor.ID, Scopes: ScopesFor(actor)}
	err := s.db.QueryRowContext(ctx, `UPDATE mcp_oauth_requests SET session_hash=$2
WHERE request_hash=$1 AND expires_at>now() AND (session_hash IS NULL OR session_hash=$2)
AND EXISTS(SELECT 1 FROM sessions WHERE id=$2 AND user_id=$3 AND expires_at>now() AND revoked_at IS NULL)
RETURNING client_id,client_name,redirect_uri,expires_at`,
		secrets.Hash(handle), secrets.Hash(session), actor.ID).Scan(&v.ClientID, &v.ClientName, &v.RedirectURI, &v.ExpiresAt)
	if err == sql.ErrNoRows {
		return Consent{}, ErrExpired
	}
	if err != nil {
		return Consent{}, err
	}
	v.MaxGrantExpiry = MaxGrantExpiry(time.Now())
	v.Registration = registration(v.ClientID)
	return v, nil
}

// MaxGrantExpiry uses a calendar year. AddDate rolls
// February 29 into March, so clamp to the last day of February instead.
func MaxGrantExpiry(now time.Time) time.Time {
	now = now.UTC()
	limit := now.AddDate(1, 0, 0)
	if limit.Month() != now.Month() {
		return limit.AddDate(0, 0, -1)
	}
	return limit
}

func (s *Service) checkSelection(ctx context.Context, actor *auth.User, d Decision) error {
	now := time.Now()
	if !d.ExpiresAt.After(now) || d.ExpiresAt.After(MaxGrantExpiry(now)) {
		return ErrInvalid
	}
	return s.checkPermissions(ctx, actor, GrantPermissions{
		Scopes: d.Scopes, AllResources: d.AllResources, HostIDs: d.HostIDs, DatabaseIDs: d.DatabaseIDs,
	})
}

func (s *Service) checkPermissions(ctx context.Context, actor *auth.User, d GrantPermissions) error {
	if len(d.Scopes) == 0 || len(d.Scopes) > len(scopes) || !validFileScopes(d.Scopes) {
		return ErrInvalidScope
	}
	for i, scope := range d.Scopes {
		if !slices.Contains(scopes, scope) || slices.Contains(d.Scopes[:i], scope) {
			return ErrInvalidScope
		}
	}
	adminOnly := slices.ContainsFunc(d.Scopes, adminScope)
	if adminOnly && (actor == nil || actor.Role != "admin") {
		return authz.ErrDenied
	}
	if slices.Contains(d.Scopes, SSHCertificateScope) && !d.AllResources && len(d.HostIDs) == 0 {
		return ErrInvalid
	}
	n := len(d.HostIDs) + len(d.DatabaseIDs)
	if n > 1000 || d.AllResources && n != 0 || !d.AllResources && n == 0 && !adminOnly && !slices.Contains(d.Scopes, "memory") {
		return ErrInvalid
	}
	if len(d.HostIDs) > 0 {
		hosts, err := s.access.VisibleHostIDs(ctx, actor)
		if err != nil {
			return err
		}
		for i, id := range d.HostIDs {
			if id <= 0 || !slices.Contains(hosts, id) || slices.Contains(d.HostIDs[:i], id) {
				return authz.ErrDenied
			}
		}
	}
	for i, id := range d.DatabaseIDs {
		if id <= 0 || slices.Contains(d.DatabaseIDs[:i], id) {
			return authz.ErrDenied
		}
		allowed, err := s.access.CanAccessDatabase(ctx, actor, id, false)
		if err != nil {
			return err
		}
		if !allowed {
			return authz.ErrDenied
		}
	}
	return nil
}

func (s *Service) Decide(ctx context.Context, v Settings, actor *auth.User, session string, d Decision) (string, error) {
	if actor == nil || actor.ID <= 0 || session == "" || len(d.RequestID) != 64 || d.Allow == nil {
		return "", ErrInvalid
	}
	if *d.Allow {
		if !validGrantNote(d.Note) {
			return "", ErrInvalid
		}
		if err := s.checkSelection(ctx, actor, d); err != nil {
			return "", err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := lockSettings(ctx, tx, v); err != nil {
		return "", err
	}
	var securityVersion int64
	var role string
	err = tx.QueryRowContext(ctx, `WITH locked AS MATERIALIZED (
  SELECT u.security_version,u.role,s.expires_at FROM users u JOIN sessions s ON u.id=s.user_id
  WHERE s.id=$1 AND u.id=$2 AND s.revoked_at IS NULL AND u.enabled AND u.removed_at IS NULL FOR SHARE OF u,s
) SELECT security_version,role FROM locked WHERE expires_at>clock_timestamp()`, secrets.Hash(session), actor.ID).Scan(&securityVersion, &role)
	if err == sql.ErrNoRows {
		return "", authz.ErrDenied
	}
	if err != nil {
		return "", err
	}

	if *d.Allow && role != "admin" && slices.ContainsFunc(d.Scopes, adminScope) {
		return "", authz.ErrDenied
	}

	var id, name, uri, challenge, state string
	err = tx.QueryRowContext(ctx, `DELETE FROM mcp_oauth_requests
WHERE request_hash=$1 AND session_hash=$2 AND expires_at>clock_timestamp()
RETURNING client_id,client_name,redirect_uri,challenge,state`,
		secrets.Hash(d.RequestID), secrets.Hash(session)).Scan(&id, &name, &uri, &challenge, &state)
	if err == sql.ErrNoRows {
		return "", ErrExpired
	}
	if err != nil {
		return "", err
	}

	params := url.Values{"iss": {v.Origin}}
	if state != "" {
		params.Set("state", state)
	}
	detail := auth.UserAudit(actor.ID, "denied", "")
	detail.ResourceType = "mcp_grant"
	detail.ResourceName = name
	action, target := "mcp.grant.deny", ""
	if *d.Allow {
		// Keep anonymous registrations for a day. Extend only clients
		// that a user approved, so abandoned DCR requests age out quickly.
		if registration(id) == "dcr" {
			if _, err := tx.ExecContext(ctx, `UPDATE mcp_oauth_clients SET expires_at=GREATEST(expires_at,now()+interval '180 days',$2::timestamptz) WHERE client_id=$1`, id, d.ExpiresAt); err != nil {
				return "", err
			}
		}
		gid := s.ids.NewID()
		hosts, _ := json.Marshal(append([]idgen.ID{}, d.HostIDs...))
		dbs, _ := json.Marshal(append([]idgen.ID{}, d.DatabaseIDs...))
		var expires time.Time
		err = tx.QueryRowContext(ctx, `INSERT INTO mcp_grants
(id,user_id,security_version,client_id,client_name,scopes,all_resources,host_ids,database_ids,expires_at,note)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING expires_at`,
			gid, actor.ID, securityVersion, id, name, strings.Join(d.Scopes, " "), d.AllResources, string(hosts), string(dbs), d.ExpiresAt, strings.TrimSpace(d.Note)).Scan(&expires)
		if err != nil {
			return "", err
		}
		code := secrets.RandomHex(32)
		if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_oauth_tokens(token_hash,grant_id,kind,redirect_uri,challenge,expires_at)
VALUES($1,$2,'code',$3,$4,now()+interval '1 minute')`, secrets.Hash(code), gid, uri, challenge); err != nil {
			return "", err
		}
		params.Set("code", code)
		action, target = "mcp.grant.create", fmt.Sprint(gid)
		detail.Outcome, detail.ExpiresAt = "succeeded", &expires
		detail.Context = fmt.Sprintf("scopes=%s all_resources=%t hosts=%d databases=%d", strings.Join(d.Scopes, " "), d.AllResources, len(d.HostIDs), len(d.DatabaseIDs))
	} else {
		params.Set("error", "access_denied")
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, action, target, detail); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	separator := "?"
	if strings.Contains(uri, "?") {
		separator = "&"
	}
	return uri + separator + params.Encode(), nil
}
