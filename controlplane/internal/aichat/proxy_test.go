package aichat

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"github.com/naluoxi/opscairn/controlplane/internal/testutil/proxyfixture"
)

func TestModelProxyOnlyReachesSelectedTLSOrigin(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "*")
	var hits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("Authorization") != "Bearer fixture-model-key" {
			t.Error("incorrect upstream credential boundary")
		}
		hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}`+"\n\n")
	}))
	defer server.Close()
	base := providerClient()
	base.Transport.(*http.Transport).TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	model := Model{Model: "fixture", BaseURL: server.URL, Protocol: "responses", MaxOutputTokens: 800, key: "fixture-model-key"}
	call := func(m Model) error {
		_, err := callProvider(context.Background(), base, m, nil, "synthetic", func(Event) error { return nil })
		return err
	}
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	withProxy := func(in outboundproxy.Input) Model {
		b, err := outboundproxy.Update(vault, "fixture", nil, &in)
		if err != nil {
			t.Fatal(err)
		}
		m := model
		m.route, err = outboundproxy.Open(vault, "fixture", b)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	for _, kind := range []string{"http", "socks5"} {
		for _, auth := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/auth=%t", kind, auth), func(t *testing.T) {
				u, pw := "", ""
				if auth {
					u, pw = "fixture-user", "fixture-pass"
				}
				proxy := proxyfixture.Start(t, kind, server.Listener.Addr().String(), u, pw)
				in := outboundproxy.Input{Type: kind, Address: proxy.Address, Username: u, Password: &pw}
				before := hits.Load()
				m := withProxy(in)
				if err := call(m); err != nil || proxy.Accepted.Load() != 1 || hits.Load() != before+1 {
					t.Fatalf("routed request failed: %v", err)
				}
				if auth && proxy.Authenticated.Load() != 1 {
					t.Fatal("proxy auth absent")
				}
				if err := call(model); err != nil || proxy.Accepted.Load() != 1 || hits.Load() != before+2 {
					t.Fatal("independent model did not retain original client")
				}
				if auth {
					bad := "bad-fixture-password"
					in.Password = &bad
					err := call(withProxy(in))
					if !errors.Is(err, outboundproxy.ErrRoute) || hits.Load() != before+2 {
						t.Fatal("bad proxy credentials reached origin or returned unsafe error")
					}
				}
				denied := proxyfixture.Start(t, kind, server.Listener.Addr().String(), "required-user", "required-password")
				if err := call(withProxy(outboundproxy.Input{Type: kind, Address: denied.Address})); !errors.Is(err, outboundproxy.ErrRoute) || hits.Load() != before+2 {
					t.Fatal("proxy rejected anonymous client but origin was contacted or error was lost")
				}
				untrusted := providerClient()
				untrusted.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: x509.NewCertPool()}
				_, err := callProvider(context.Background(), untrusted, m, nil, "synthetic", func(Event) error { return nil })
				if !errors.Is(err, outboundproxy.ErrRoute) || hits.Load() != before+2 {
					t.Fatal("proxy bypassed upstream TLS verification")
				}
				proxy.Close()
				if err := call(m); !errors.Is(err, outboundproxy.ErrRoute) || hits.Load() != before+2 {
					t.Fatal("offline proxy reached the origin")
				}
				in.Address = "127.0.0.1:0"
				if _, err := outboundproxy.Update(vault, "fixture", nil, &in); err == nil {
					t.Fatal("invalid address accepted")
				}
			})
		}
	}
}
