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
	"sync/atomic"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"github.com/naluoxi/opscairn/controlplane/internal/testutil/proxyfixture"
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
	t.Setenv("no_proxy", "*")
	s := &Service{}
	_, client, err := s.publicRequest(t.Context(), original, []netip.Addr{ip}, "application/json")
	if err != nil {
		t.Fatal(err)
	}
	transport := client.Transport.(*http.Transport)
	if transport.Proxy != nil || transport.DialContext == nil || !transport.DisableCompression || !transport.DisableKeepAlives {
		t.Fatal("metadata transport must pin addresses, disable proxies and bound payloads")
	}
	if _, _, err := s.publicRequest(t.Context(), original, nil, "application/json"); err == nil {
		t.Fatal("no addresses accepted")
	}
	for _, other := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "::1", "::ffff:127.0.0.1", "fd00::1234", "fe80::1"} {
		if _, _, err := s.publicRequest(t.Context(), original, []netip.Addr{ip, netip.MustParseAddr(other)}, "application/json"); err == nil {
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
		req, client, err := s.publicRequest(t.Context(), original, []netip.Addr{ip}, "application/json")
		if err != nil {
			t.Fatal(err)
		}
		pinned := client.Transport.(*http.Transport)
		if pinned.TLSClientConfig.ServerName != "client.example.com" || pinned.TLSClientConfig.InsecureSkipVerify {
			t.Fatal("expected TLS verification against client hostname")
		}
		client.Transport = metadataResponse(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.Method != "GET" || r.URL.String() != "https://1.1.1.1:443/oauth/client.json" || r.Host != "client.example.com" || r.Header.Get("Accept") != "application/json" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Error("unsafe metadata request")
			}
			return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {tc.mime}, "Location": {"https://localhost/"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		c, err := parseMetadata(id, resp)
		resp.Body.Close()
		if calls != 1 || (err == nil) != tc.ok {
			t.Errorf("unexpected result for status=%d mime=%s calls=%d err=%v", tc.status, tc.mime, calls, err)
		}
		if tc.ok && (c.ID != id || c.Name != "CLI" || c.LogoURI != "https://example.com/icon" || !c.allowsRedirect("http://127.0.0.1:60000/callback")) {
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
	got := Scopes()
	got[0] = "bogus"
	if slices.Contains(Scopes(), "bogus") {
		t.Fatal("scope list mutated")
	}
}

func TestPinnedMetadataAuthority(t *testing.T) {
	t.Setenv("no_proxy", "*")
	s := &Service{}
	for _, ip := range []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("2606:4700:4700::1111")} {
		for _, path := range []string{"/a%2Fb", "//localhost/admin", "/%2f%2f127.0.0.1", "/x/../a"} {
			original, err := metadataURL("https://example.com" + path)
			if err != nil {
				t.Fatal(err)
			}
			req, client, err := s.publicRequest(t.Context(), original, []netip.Addr{ip}, "application/json")
			if err != nil {
				t.Fatal(err)
			}
			tr := client.Transport.(*http.Transport)
			if req.URL.Hostname() != ip.String() || req.URL.Port() != "443" || req.Host != "example.com" || req.URL.EscapedPath() != path || tr.Proxy != nil || tr.TLSClientConfig.ServerName != "example.com" {
				t.Fatal("client document changed the validated connection authority or request path")
			}
		}
	}
	original, _ := metadataURL("https://example.com/id")
	if _, _, err := s.publicRequest(t.Context(), original, []netip.Addr{netip.MustParseAddr("127.0.0.1")}, "application/json"); err == nil {
		t.Fatal("loopback address accepted")
	}
}

func TestCIMDOptionalLogo(t *testing.T) {
	const id = "https://client.example.com/metadata"
	const cdn = "https://cdn.example.org/logo.png?size=96"
	for value, want := range map[string]string{
		`"logo_uri":"` + cdn + `"`: cdn,
		`"logo_url":"` + cdn + `"`: cdn,
		`"logo_uri":"` + cdn + `","logo_url":"https://example.org/other.png"`: cdn,
		`"logo_uri":"http://example.com/logo.png"`:                            "",
		`"logo_url":"https://127.0.0.1/logo.png"`:                             "",
		`"logo_uri":"https://example.org:999/logo.png"`:                       "",
		`"logo_uri":"https://a:b@example.org/logo.png"`:                       "",
		`"logo_uri":null`:         "",
		`"logo_uri":{"bad":true}`: "",
		`"logo_uri":123`:          "",
	} {
		body := `{"client_id":"` + id + `","client_name":"Test","redirect_uris":["https://example.com/cb"],` + value + `}`
		c, err := parseMetadata(id, &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))})
		if err != nil || c.LogoURI != want {
			t.Errorf("logo %s: got %q, err %v", value, c.LogoURI, err)
		}
	}
}

func cimdProxy(t *testing.T, kind, addr string) *Service {
	t.Helper()
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	pw := "fixture"
	raw, err := outboundproxy.Update(vault, "test", nil, &outboundproxy.Input{Type: kind, Address: addr, Username: "qa", Password: &pw})
	if err != nil {
		t.Fatal(err)
	}
	return (&Service{}).WithCIMDProxy(func(context.Context) (outboundproxy.Config, error) {
		return outboundproxy.Open(vault, "test", raw)
	})
}

func TestCIMDProxyPinsTunnelAndAuthenticatesHostname(t *testing.T) {
	// The proxy fixture checks the requested IP and port, then always connects
	// to the local HTTPS server. No external connection or DNS is needed.
	const target = "https://other.example.com/assets/logo.png?size=96"
	original, err := publicURL(target)
	if err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParseAddr("1.1.1.1")
	var hits atomic.Int32
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Host != original.Host || r.TLS.ServerName != original.Hostname() || r.URL.RequestURI() != original.RequestURI() || r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("Accept") != "image/png" {
			t.Error("tunneled origin, credentials or request path mismatch")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer origin.Close()
	for _, kind := range []string{"http", "socks5", "environment"} {
		t.Run(kind, func(t *testing.T) {
			s := &Service{}
			wireKind := kind
			if kind == "environment" {
				wireKind = "http"
			}
			peer := proxyfixture.StartTarget(t, wireKind, "1.1.1.1:443", origin.Listener.Addr().String(), "qa", "fixture")
			if kind == "environment" {
				t.Setenv("no_proxy", "1.1.1.1")
				t.Setenv("https_proxy", "http://qa:fixture@"+peer.Address)
			} else {
				t.Setenv("no_proxy", "*")
				t.Setenv("https_proxy", "invalid://ignored.example.com")
				s = cimdProxy(t, kind, peer.Address)
			}
			for _, bad := range []string{"198.18.1.1", "2001:2::1", "127.0.0.1", "10.0.0.1", "fd00::1"} {
				if _, _, err := s.publicRequest(t.Context(), original, []netip.Addr{ip, netip.MustParseAddr(bad)}, "image/png"); !errors.Is(err, ErrInvalidClient) {
					t.Errorf("mixed DNS with %s passed", bad)
				}
			}
			req, client, err := s.publicRequest(t.Context(), original, []netip.Addr{ip}, "image/png")
			if err != nil {
				t.Fatal(err)
			}
			transport := client.Transport.(*http.Transport)
			if transport.Proxy == nil || transport.TLSClientConfig.InsecureSkipVerify {
				t.Fatal("missing secure proxy route")
			}
			route, err := transport.Proxy(req)
			if err != nil || route == nil || route.Host != peer.Address {
				t.Fatal("expected fixture proxy")
			}
			transport.TLSClientConfig.RootCAs = origin.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Errorf("unexpected HTTP status %d", resp.StatusCode)
			}
		})
	}
	if hits.Load() != 3 {
		t.Errorf("unexpected origin requests %d", hits.Load())
	}
}

func TestCIMDProxyUsesOriginalDomainForBypass(t *testing.T) {
	t.Setenv("https_proxy", "https://proxy.example.org:8443")
	t.Setenv("no_proxy", "client.example.com")
	for _, host := range []string{"client.example.com", "other.example.org"} {
		original, err := metadataURL("https://" + host + "/metadata.json")
		if err != nil {
			t.Fatal(err)
		}
		_, client, err := (&Service{}).publicRequest(t.Context(), original, []netip.Addr{netip.MustParseAddr("1.1.1.1")}, "application/json")
		if err != nil {
			t.Fatal(err)
		}
		tr := client.Transport.(*http.Transport)
		wantProxy := host == "other.example.org"
		if (tr.Proxy != nil) != wantProxy || (tr.DialTLSContext != nil) != wantProxy || tr.TLSClientConfig.ServerName != host {
			t.Error("unexpected route or TLS identity")
		}
	}
}

func TestCIMDProxyNeverFallsBackOnError(t *testing.T) {
	original, err := metadataURL("https://app.example.com/metadata")
	if err != nil {
		t.Fatal(err)
	}
	ips := []netip.Addr{netip.MustParseAddr("1.1.1.1")}
	t.Setenv("no_proxy", "other.example.com")
	for _, raw := range []string{"http://bad port:99", "https://", "unknown://proxy.example.com"} {
		t.Setenv("https_proxy", raw)
		if _, _, err := (&Service{}).publicRequest(t.Context(), original, ips, "application/json"); !errors.Is(err, ErrInvalidClient) {
			t.Error("invalid proxy allowed a request")
		}
	}
	s := (&Service{}).WithCIMDProxy(func(context.Context) (outboundproxy.Config, error) {
		return outboundproxy.Config{}, outboundproxy.ErrInvalid
	})
	if _, _, err := s.publicRequest(t.Context(), original, ips, "application/json"); !errors.Is(err, outboundproxy.ErrInvalid) {
		t.Error("configured proxy failure must stop the request")
	}
}
