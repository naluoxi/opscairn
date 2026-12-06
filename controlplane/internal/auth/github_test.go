package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"golang.org/x/oauth2"
)

type isolatedGitHub struct {
	mu        sync.Mutex
	codes     map[string]string
	id        int64
	login     string
	exchanges int
}

func installGitHubProvider(t *testing.T, f *securityFixture) *isolatedGitHub {
	t.Helper()
	p := &isolatedGitHub{codes: map[string]string{}, id: 71234, login: "test-github"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			r.ParseForm()
			challenge, ok := p.codes[r.Form.Get("code")]
			delete(p.codes, r.Form.Get("code"))
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if !ok || challenge != base64.RawURLEncoding.EncodeToString(sum[:]) || r.Form.Get("client_id") != "isolated-client" || r.Form.Get("client_secret") != "isolated-secret" {
				w.WriteHeader(400)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			p.exchanges++
			json.NewEncoder(w).Encode(map[string]string{"access_token": "isolated-access-token", "token_type": "bearer"})
		case "/user":
			if r.Header.Get("Authorization") != "Bearer isolated-access-token" {
				w.WriteHeader(401)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"id": p.id, "login": p.login})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	f.svc.github = &oauth2.Config{ClientID: "isolated-client", ClientSecret: "isolated-secret", RedirectURL: "https://localhost:5173/api/auth/github/callback", Endpoint: oauth2.Endpoint{AuthURL: server.URL + "/authorize", TokenURL: server.URL + "/token", AuthStyle: oauth2.AuthStyleInParams}}
	f.svc.githubUserURL = server.URL + "/user"
	return p
}
func (p *isolatedGitHub) authorize(t *testing.T, target string) string {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("scope") != "" || q.Get("code_challenge_method") != "S256" || q.Get("allow_signup") != "false" || len(q.Get("state")) != 64 || q.Get("redirect_uri") != "https://localhost:5173/api/auth/github/callback" {
		t.Fatal("invalid least-privilege OAuth authorization request")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	code := "isolated-code-" + strconv.Itoa(len(p.codes)+p.exchanges)
	p.codes[code] = q.Get("code_challenge")
	return code
}

func TestGitHubIsolatedProviderBindingLoginAndMFA(t *testing.T) {
	f := newSecurityFixture(t)
	p := installGitHubProvider(t, f)
	ctx := context.Background()
	_, _, err := f.svc.BeginGitHub(ctx, f.user.ID, f.session, Reauthentication{})
	scope := requireStepUp(t, err, bindGitHub)
	ticket, err := f.svc.VerifyStepUp(ctx, f.user.ID, f.session, scope, Reauthentication{Password: f.password})
	if err != nil {
		t.Fatal(err)
	}
	target, state, err := f.svc.BeginGitHub(ctx, f.user.ID, f.session, Reauthentication{Ticket: ticket})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.BeginGitHub(ctx, f.user.ID, f.session, Reauthentication{Ticket: ticket}); !errors.Is(err, ErrFactor) {
		t.Fatal("binding receipt survived the OAuth redirect", err)
	}
	code := p.authorize(t, target)
	if _, _, err := f.svc.FinishGitHub(ctx, state, f.session, code, false); !errors.Is(err, ErrFactor) {
		t.Fatal("bind state accepted as login state")
	}
	if _, _, err := f.svc.FinishGitHub(ctx, state, f.session, code, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ResolveSession(ctx, f.session); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("binding did not revoke session")
	}
	if _, _, err := f.svc.FinishGitHub(ctx, state, f.session, code, true); !errors.Is(err, ErrFactor) {
		t.Fatal("OAuth state replay accepted")
	}
	target, state, err = f.svc.BeginGitHub(WithLoginLocale(ctx, "en-US"), 0, "", Reauthentication{})
	if err != nil {
		t.Fatal(err)
	}
	p.login = "renamed-github"
	user, session, err := f.svc.FinishGitHub(ctx, state, "", p.authorize(t, target), false)
	if err != nil || user.ID != f.user.ID || user.Locale != "en-US" {
		t.Fatal("stable GitHub ID login failed", err)
	}
	if _, err := f.svc.ResolveSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	var plainLogin bool
	if err := f.db.QueryRow("SELECT strong_auth_at IS NULL AND strong_auth_method IS NULL FROM sessions WHERE id=$1", secrets.Hash(session)).Scan(&plainLogin); err != nil || !plainLogin {
		t.Fatal("GitHub alone opened a strong authentication window", err)
	}
	f.seedTOTP(t)
	target, state, err = f.svc.BeginGitHub(WithLoginLocale(ctx, DefaultLocale), 0, "", Reauthentication{})
	if err != nil {
		t.Fatal(err)
	}
	_, pending, err := f.svc.FinishGitHub(ctx, state, "", p.authorize(t, target), false)
	if !errors.Is(err, ErrSecondFactor) {
		t.Fatal("GitHub bypassed TOTP")
	}
	if _, err := f.svc.ResolveSession(ctx, pending); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("GitHub pending became session")
	}
	if user, _, err := f.svc.FinishOTPLogin(ctx, pending, otpCode(t, testSecret, time.Now())); err != nil || user.Locale != DefaultLocale {
		t.Fatal(err)
	}
}

func TestGitHubUnboundConflictExpiryAndDisabled(t *testing.T) {
	f := newSecurityFixture(t)
	p := installGitHubProvider(t, f)
	ctx := context.Background()
	target, state, _ := f.svc.BeginGitHub(ctx, 0, "", Reauthentication{})
	if _, _, err := f.svc.FinishGitHub(ctx, state, "", p.authorize(t, target), false); !errors.Is(err, ErrFactor) {
		t.Fatal("unbound GitHub auto-created account")
	}
	var users int
	f.db.QueryRow(`SELECT count(*) FROM users`).Scan(&users)
	if users != 1 {
		t.Fatal("unbound login created user")
	}
	target, state, _ = f.svc.BeginGitHub(ctx, f.user.ID, f.session, Reauthentication{Password: f.password})
	if _, _, err := f.svc.FinishGitHub(ctx, state, f.session, p.authorize(t, target), true); err != nil {
		t.Fatal(err)
	}
	other, password, err := f.svc.CreateUser(ctx, "other-oauth-user")
	if err != nil {
		t.Fatal(err)
	}
	_, session, err := f.svc.Authenticate(ctx, other.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	target, state, _ = f.svc.BeginGitHub(ctx, other.ID, session, Reauthentication{Password: password})
	if _, _, err := f.svc.FinishGitHub(ctx, state, session, p.authorize(t, target), true); !errors.Is(err, ErrFactor) {
		t.Fatal("duplicate GitHub binding allowed")
	}
	target, state, _ = f.svc.BeginGitHub(ctx, 0, "", Reauthentication{})
	f.db.Exec(`UPDATE auth_flows SET expires_at=clock_timestamp()-interval '1 second'`)
	if _, _, err := f.svc.FinishGitHub(ctx, state, "", p.authorize(t, target), false); !errors.Is(err, ErrFactor) {
		t.Fatal("expired OAuth accepted")
	}
	target, state, _ = f.svc.BeginGitHub(ctx, 0, "", Reauthentication{})
	f.db.Exec(`UPDATE users SET enabled=false WHERE id=$1`, f.user.ID)
	if _, _, err := f.svc.FinishGitHub(ctx, state, "", p.authorize(t, target), false); !errors.Is(err, ErrFactor) {
		t.Fatal("disabled GitHub account logged in")
	}
	var bound int
	f.db.QueryRow(`SELECT count(*) FROM account_github`).Scan(&bound)
	if bound != 1 {
		t.Fatal("conflict corrupted existing binding")
	}
}
