package oauth

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

func TestOAuthTrustedOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://Panel.Example.org:443/": "https://panel.example.org",
		"https://opscairn.internal:8443": "https://opscairn.internal:8443",
		"https://[2001:db8::1]:443/":     "https://[2001:db8::1]",
		"http://localhost:80":            "http://localhost",
		"http://127.0.0.1:8080":          "http://127.0.0.1:8080",
		"http://[::1]:80":                "http://[::1]",
	} {
		if got, err := normalizeOrigin(raw); err != nil || got != want {
			t.Errorf("origin %q normalized to %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "file:///local", "http://panel.example.org", "http://127.0.0.1.example.org", "http://localhost@evil.com",
		"https://user:secret@example.org", "https://example.org:0", "https://example.org:65536", "https://example.org/path", "https://example.org/%2e", "https://example.org?", "https://example.org#"} {
		if _, err := normalizeOrigin(raw); !errors.Is(err, ErrOrigin) {
			t.Errorf("accepted origin %q", raw)
		}
	}
	v := Settings{Enabled: true, Origin: "https://panel.example.org"}
	if !v.MatchHost("PANEL.example.ORG") || !v.MatchHost("panel.example.org:443") {
		t.Fatal("canonical host mismatch")
	}
	for _, host := range []string{"panel.example.org.attacker.net", "attacker.net@panel.example.org", "panel.example.org:80", "panel.example.org:443:443", "panel.example.org/"} {
		if v.MatchHost(host) {
			t.Errorf("accepted host %q", host)
		}
	}
	v.Enabled = false
	if v.MatchHost("panel.example.org") {
		t.Fatal("disabled issuer matched")
	}
}

func TestOAuthPublicClients(t *testing.T) {
	for _, uri := range []string{"javascript:alert(1)", "data:text/html,x", "//attacker.example.org/callback", "http://example.org/cb",
		"http://localhost.evil.example.org/cb", "http://127.0.0.1:8000@evil.example.org/cb", "http://127.0.0.1:0/cb", "https://user@client.example.org/cb",
		"https://client.example.org/path#", "https://client.example.org/\\evil", "https://client.example.org/cb?%73tate=1", "https://client.example.org/cb?CoDe=1",
		"https://client.example.org/cb?iss=wrong", "https://client.example.org/cb?error=oops", "https://client.example.org/cb?bad=%GA"} {
		if _, err := callback(uri); err == nil {
			t.Errorf("allowed redirect %q", uri)
		}
	}
	c := Client{RedirectURIs: []string{"http://127.0.0.1/callback", "http://localhost:1234/cb?a=1", "http://[::1]/cb", "https://client.example.org/cb", "https://localhost/cb"}}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	if c.AuthMethod != "none" || c.ID != "" || c.Name == "" || !slices.Contains(c.GrantTypes, "refresh_token") {
		t.Fatal("invalid public registration defaults")
	}
	for _, uri := range []string{"http://127.0.0.1:5467/callback", "http://localhost:5445/cb?a=1", "http://[::1]:3434/cb", "https://client.example.org/cb"} {
		if !c.allowsRedirect(uri) {
			t.Errorf("rejected registered redirect %q", uri)
		}
	}
	for _, uri := range []string{"https://client.example.org:443/cb", "https://localhost:5000/cb", "http://127.0.0.1:5467/callback/", "http://127.0.0.1:5467/%63allback",
		"http://127.0.0.1:5467/callback?choice=1", "http://localhost:5445/cb?a=2", "http://localhost:5445/callback", "http://127.0.0.1:5467/other/../callback"} {
		if c.allowsRedirect(uri) {
			t.Errorf("accepted non-registered redirect %q", uri)
		}
	}
	for _, invalid := range []Client{{Name: "\u202eCodex"}, {Name: "\n"}, {Name: strings.Repeat("x", 129)}, {AuthMethod: "client_secret_basic"},
		{GrantTypes: []string{"refresh_token"}}, {GrantTypes: []string{"authorization_code", "client_credentials"}}, {ResponseTypes: []string{"token"}}} {
		invalid.RedirectURIs = c.RedirectURIs
		if invalid.validate() == nil {
			t.Error("accepted invalid public client metadata")
		}
	}
}

type metadataResponse func(*http.Request) (*http.Response, error)

func (f metadataResponse) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOAuthClientMetadata(t *testing.T) {
	const id = "https://client.example.com/oauth/client.json"
	original, err := metadataURL(id)
	if err != nil || original.Hostname() != "client.example.com" {
		t.Fatal("invalid metadata host")
	}
	for _, target := range []string{"http://client.example.com/id", "https://localhost/id", "https://intranet.local/id", "https://client.example.com",
		"https://example.com/", "https://example.com:8080/client", "https://client.example.com/?query=1", "https://example.com/id#test",
		"https://user:secret@example.com/id", "https://127.0.0.1/id", "https://8.8.8.8/client", "https://[::1]/client", "https://169.254.169.254/metadata"} {
		if _, err := metadataURL(target); err == nil {
			t.Errorf("accepted metadata target %q", target)
		}
	}

	ip := netip.MustParseAddr("1.1.1.1")
	transport, err := metadataTransport([]netip.Addr{ip})
	if err != nil || transport.Proxy != nil || transport.DialContext == nil || !transport.DisableCompression || !transport.DisableKeepAlives {
		t.Fatal("metadata transport must pin addresses, disable proxies and bound payloads")
	}
	if _, err := metadataTransport(nil); err == nil {
		t.Fatal("no addresses accepted")
	}
	for _, other := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "::1", "::ffff:127.0.0.1", "fd00::1234", "fe80::1"} {
		if _, err := metadataTransport([]netip.Addr{ip, netip.MustParseAddr(other)}); err == nil {
			t.Errorf("accepted mixed DNS answers with %q", other)
		}
	}

	const doc = `{"client_id":"https://client.example.com/oauth/client.json","client_name":"CLI","redirect_uris":["http://127.0.0.1/callback","http://localhost/callback"],"token_endpoint_auth_method":"none","grant_types":["authorization_code","refresh_token"],"response_types":["code"],"logo_uri":"https://example.com/icon"}`
	for _, tc := range []struct {
		status     int
		mime, body string
		ok         bool
	}{
		{200, "application/json; charset=utf-8", doc, true},
		{302, "application/json", doc, false},
		{200, "text/html", doc, false},
		{200, "application/json", doc + doc, false},
		{200, "application/json", doc + strings.Repeat(" ", 64<<10), false},
		{200, "application/json", strings.Replace(doc, "client.json", "other.json", 1), false},
		{200, "application/json", strings.Replace(doc, "none", "client_secret_post", 1), false},
		{200, "application/json", strings.Replace(doc, "127.0.0.1", "example.org", 1), false},
	} {
		calls := 0
		req, pinned, err := pinnedMetadataRequest(t.Context(), original, []netip.Addr{ip})
		if err != nil || pinned.TLSClientConfig.ServerName != "client.example.com" || pinned.TLSClientConfig.InsecureSkipVerify {
			t.Fatal("expected TLS verification against client hostname")
		}
		c, err := readMetadata(req, id, metadataResponse(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.Method != "GET" || r.URL.String() != "https://1.1.1.1:443/oauth/client.json" || r.Host != "client.example.com" || r.Header.Get("Accept") != "application/json" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Error("unsafe metadata request")
			}
			return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {tc.mime}, "Location": {"https://localhost/"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		}))
		if calls != 1 || (err == nil) != tc.ok {
			t.Errorf("unexpected result for status=%d mime=%s calls=%d err=%v", tc.status, tc.mime, calls, err)
		}
		if tc.ok && (c.ID != id || c.Name != "CLI" || !c.allowsRedirect("http://127.0.0.1:60000/callback")) {
			t.Error("metadata not applied")
		}
	}
}

func TestOAuthPKCEAndScopes(t *testing.T) {
	// RFC 7636 Appendix B.
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if !validVerifier(verifier, challenge) || validVerifier(verifier, verifier) || validVerifier(verifier+"=", challenge) {
		t.Fatal("PKCE verification failed")
	}
	for _, raw := range []string{"", "offline_access"} {
		got, err := requestedScopes(raw)
		if err != nil || !slices.Equal(got, Scopes()) {
			t.Fatal("missing default consent choices")
		}
		got[0] = "bogus"
		if slices.Contains(Scopes(), "bogus") {
			t.Fatal("scope list mutated")
		}
	}
	got, err := requestedScopes("memory web memory offline_access")
	if err != nil || !slices.Equal(got, []string{"memory", "web"}) {
		t.Fatal("scope deduplication failed")
	}
	if _, err := requestedScopes("shell admin"); !errors.Is(err, ErrInvalidScope) {
		t.Fatal("unexpected scope accepted")
	}
}

func TestMetadataProxyRestrictedToFixedDocuments(t *testing.T) {
	for _, id := range []string{"https://chatgpt.com/oauth/codex/client.json", "https://claude.ai/oauth/claude-code-client-metadata"} {
		if proxyMetadataURL(id) != id {
			t.Fatal("missing public metadata document")
		}
		for _, other := range []string{id + "/", id + "?extra=1", id + "#x", id + "/../../x", strings.Replace(id, "https://", "http://", 1), strings.Replace(id, "/oauth/", ".example.org/oauth/", 1), "https://example.org/mcp.json"} {
			if proxyMetadataURL(other) != "" {
				t.Fatal("non-canonical client routed through proxy")
			}
		}
	}
}

func TestPinnedMetadataAuthority(t *testing.T) {
	for _, ip := range []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("2606:4700:4700::1111")} {
		for _, path := range []string{"/a%2Fb", "//localhost/admin", "/%2f%2f127.0.0.1", "/x/../a"} {
			original, err := metadataURL("https://example.com" + path)
			if err != nil {
				t.Fatal(err)
			}
			req, tr, err := pinnedMetadataRequest(t.Context(), original, []netip.Addr{ip})
			if err != nil || req.URL.Hostname() != ip.String() || req.URL.Port() != "443" || req.Host != "example.com" || req.URL.EscapedPath() != path || tr.Proxy != nil || tr.TLSClientConfig.ServerName != "example.com" {
				t.Fatal("client document changed the validated connection authority or request path")
			}
		}
	}
	original, _ := metadataURL("https://example.com/id")
	if _, _, err := pinnedMetadataRequest(t.Context(), original, []netip.Addr{netip.MustParseAddr("127.0.0.1")}); err == nil {
		t.Fatal("loopback address accepted")
	}
}

func TestCIMDProxyScope(t *testing.T) {
	ctx := context.Background()
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	hits := make(chan string, 2)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("qa:fixture")) {
			t.Error("expected authenticated CONNECT")
		}
		hits <- r.Host
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	password := "fixture"
	raw, err := outboundproxy.Update(vault, "test", nil, &outboundproxy.Input{Type: "http", Address: strings.TrimPrefix(proxy.URL, "http://"), Username: "qa", Password: &password})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	svc := (&Service{}).WithCIMDProxy(func(context.Context) (outboundproxy.Config, error) {
		calls++
		return outboundproxy.Open(vault, "test", raw)
	})
	for id, host := range map[string]string{"https://chatgpt.com/oauth/codex/client.json": "chatgpt.com:443", "https://claude.ai/oauth/claude-code-client-metadata": "claude.ai:443"} {
		if _, err := svc.fetchMetadata(ctx, id); !errors.Is(err, ErrInvalidClient) {
			t.Fatalf("proxy rejection: %v", err)
		}
		select {
		case got := <-hits:
			if got != host {
				t.Errorf("unexpected destination %q", got)
			}
		default:
			t.Error("configured proxy skipped")
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for _, id := range []string{"https://chatgpt.com/oauth/codex/client.json?x=1", "https://other.example/client.json"} {
		if _, err := svc.fetchMetadata(canceled, id); err == nil {
			t.Error("unexpected metadata")
		}
	}
	if calls != 2 {
		t.Fatalf("proxy settings loaded %d times", calls)
	}
}
