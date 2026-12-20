package outboundproxy

import (
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/testutil/proxyfixture"
)

func TestProxySecretLifecycleAndBinding(t *testing.T) {
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(vault, "fixture", []byte{}); !errors.Is(err, ErrInvalid) {
		t.Fatal("empty ciphertext silently disabled routing")
	}
	const binding = "ai-model-proxy:1"
	pw := "synthetic-test-marker"
	input := Input{Type: "http", Address: "HTTP://Example.Invalid:08080", Username: "fixture", Password: &pw}
	stored, err := Update(vault, binding, nil, &input)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte(pw)) {
		t.Fatal("plaintext in storage")
	}
	for _, other := range []string{"ai-model-proxy:2", "system:jdbc-download-proxy"} {
		if _, err := Open(vault, other, stored); err == nil {
			t.Fatal("credential binding was ignored")
		}
	}
	unchanged, err := Update(vault, binding, stored, nil)
	if err != nil || !bytes.Equal(unchanged, stored) {
		t.Fatal("omitted proxy changed storage")
	}
	input.Password = nil
	input.Address = "example.invalid:8080"
	for _, tc := range []struct {
		name string
		edit func(*Input)
		want string
	}{
		{"preserve", func(i *Input) {}, pw},
		{"replace", func(i *Input) { newPassword := "replacement"; i.Password = &newPassword }, "replacement"},
		{"clear", func(i *Input) { empty := ""; i.Password = &empty }, ""},
		{"host", func(i *Input) { i.Address = "other.invalid:8080" }, ""},
		{"port", func(i *Input) { i.Address = "example.invalid:80" }, ""},
		{"user", func(i *Input) { i.Username = "other-user" }, ""},
		{"protocol", func(i *Input) { i.Type = "socks5" }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := input
			tc.edit(&in)
			b, err := Update(vault, binding, stored, &in)
			if err != nil {
				t.Fatal(err)
			}
			c, err := Open(vault, binding, b)
			if err != nil || c.password != tc.want || c.View().HasPassword != (tc.want != "") {
				t.Fatal("unexpected stored credential state")
			}
			view, err := json.Marshal(c.View())
			if err != nil || bytes.Contains(view, []byte(`"password"`)) || bytes.Contains(view, []byte(pw)) {
				t.Fatal("secret in administrative view")
			}
		})
	}
	disabled, err := Update(vault, binding, stored, &Input{Type: "none"})
	if err != nil || len(disabled) != 0 {
		t.Fatal("explicit disable failed")
	}
	cfg, err := Open(nil, binding, disabled)
	if err != nil || cfg.Configured() {
		t.Fatal("unexpected route for old or cleared setting")
	}
	base := &http.Client{}
	client, release, err := cfg.Client(base)
	if err != nil || client != base {
		t.Fatal("default transport replaced")
	}
	release()
}

func TestProxyRejectsAmbiguousOrSecretAddresses(t *testing.T) {
	for _, address := range []string{"", "example.invalid", "example.invalid:0", "example.invalid:65536", "http://u:p@example.invalid:80", "socks5://example.invalid:80", "example.invalid:80/path", "example.invalid:80?", "example.invalid:80#"} {
		if _, err := parse(Input{Type: "http", Address: address}); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid address accepted")
		}
	}
	for _, in := range []Input{{}, {Type: "none", Address: "old.invalid:80"}, {Type: "https", Address: "proxy.invalid:443"}, {Type: "http", Address: "example.invalid:80", Username: "a:b"}} {
		if _, err := parse(in); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid update accepted")
		}
	}
	for _, kind := range []string{"socks5", "http"} {
		if c, err := parse(Input{Type: kind, Address: "[::1]:1080"}); err != nil || !c.Configured() {
			t.Fatal("IPv6 proxy rejected")
		}
	}
}

func TestProxyClearingAuthenticationChangesWireHandshake(t *testing.T) {
	for _, kind := range []string{"http", "socks5"} {
		t.Run(kind, func(t *testing.T) {
			var hits atomic.Int32
			origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(204) }))
			defer origin.Close()
			user, pw := "test-user", "test-password"
			peer := proxyfixture.Start(t, kind, origin.Listener.Addr().String(), user, pw)
			vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
			const binding = "model:test-auth-clear"
			in := Input{Type: kind, Address: peer.Address, Username: user, Password: &pw}
			stored, err := Update(vault, binding, nil, &in)
			if err != nil {
				t.Fatal(err)
			}
			fetch := func(b []byte) bool {
				t.Helper()
				config, err := Open(vault, binding, b)
				if err != nil {
					t.Fatal(err)
				}
				c, release, err := config.Client(origin.Client())
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				res, err := c.Get(origin.URL)
				if err != nil {
					return false
				}
				res.Body.Close()
				return res.StatusCode == 204
			}
			if !fetch(stored) || peer.Authenticated.Load() != 1 {
				t.Fatal("required credentials were not used")
			}
			empty := ""
			in.Username, in.Password = "", &empty
			cleared, err := Update(vault, binding, stored, &in)
			if err != nil {
				t.Fatal(err)
			}
			if fetch(cleared) || hits.Load() != 1 {
				t.Fatal("cleared credentials still worked on auth-only proxy")
			}
			peer.RequireAuth.Store(false)
			if !fetch(cleared) || hits.Load() != 2 || peer.Authenticated.Load() != 1 {
				t.Fatal("anonymous negotiation unavailable after clearing credentials")
			}
		})
	}
}

func TestProxyPreservesNegotiatedProtocol(t *testing.T) {
	origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	origin.EnableHTTP2 = true
	origin.StartTLS()
	defer origin.Close()

	roots := origin.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	for _, kind := range []string{"http", "socks5"} {
		t.Run(kind, func(t *testing.T) {
			peer := proxyfixture.Start(t, kind, origin.Listener.Addr().String(), "", "")
			cfg, err := parse(Input{Type: kind, Address: peer.Address})
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []int{2, 1} {
				base := &http.Transport{DisableKeepAlives: true}
				if want == 1 {
					base.TLSClientConfig = &tls.Config{RootCAs: roots}
				}
				client, release, err := cfg.Client(&http.Client{Transport: base})
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				// Add the test CA after cloning so the default case starts with nil TLS config.
				tr := client.Transport.(*http.Transport)
				if tr.TLSClientConfig == nil {
					tr.TLSClientConfig = &tls.Config{}
				}
				tr.TLSClientConfig.RootCAs = roots
				res, err := client.Get(origin.URL)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.ProtoMajor != want {
					t.Fatalf("got %s, want HTTP/%d", res.Proto, want)
				}
			}
			if got := peer.Accepted.Load(); got != 2 {
				t.Fatalf("got %d proxy connections, want 2", got)
			}
		})
	}
}
