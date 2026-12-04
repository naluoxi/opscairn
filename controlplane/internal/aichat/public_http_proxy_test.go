package aichat

import (
	"context"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

func TestPublicHTTPProxyRouting(t *testing.T) {
	// net/http caches its environment proxy settings on first use. Exercise
	// each environment in a fresh copy of this test binary.
	const child = "OPSCAIRN_PUBLIC_HTTP_PROXY_TEST"
	mode := os.Getenv(child)
	if mode == "" {
		for _, mode := range []string{"unset", "configured"} {
			t.Run(mode, func(t *testing.T) {
				cmd := exec.Command(os.Args[0], "-test.run=^TestPublicHTTPProxyRouting$")
				cmd.Env = append(os.Environ(), child+"="+mode)
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("proxy test process failed: %v\n%s", err, output)
				}
			})
		}
		return
	}

	for _, name := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy", "REQUEST_METHOD"} {
		t.Setenv(name, "")
	}
	var directHits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		directHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer origin.Close()
	var environmentHits atomic.Int32
	environment := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.IsAbs() || r.URL.Host != "service.invalid" {
			t.Errorf("unexpected request on environment route: %s", r.URL)
		}
		environmentHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer environment.Close()
	if mode == "configured" {
		t.Setenv("HTTP_PROXY", environment.URL)
		t.Setenv("HTTPS_PROXY", environment.URL)
		t.Setenv("NO_PROXY", "direct.invalid")
	}

	for _, target := range []struct {
		name   string
		client *http.Client
	}{
		{"Tavily", newTavilyClient().client},
		{"site icon", newFaviconClient()},
		{"model", providerClient()},
		// Maven uses the standard transport when its client Transport is nil.
		{"standard", &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}},
	} {
		t.Run(target.name, func(t *testing.T) {
			transport := target.client.Transport.(*http.Transport)
			originalDial := transport.DialContext
			transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				// Only the synthetic origins may be mapped to the direct server.
				if strings.HasSuffix(address, ".invalid:80") {
					address = origin.Listener.Addr().String()
				}
				return originalDial(ctx, network, address)
			}
			defer transport.CloseIdleConnections()
			target.client.Timeout = 3 * time.Second
			for _, hostname := range []string{"service.invalid", "direct.invalid"} {
				beforeDirect, beforeEnvironment := directHits.Load(), environmentHits.Load()
				getProxyTestReply(t, target.client, "http://"+hostname)
				if mode == "configured" && hostname == "service.invalid" {
					if directHits.Load() != beforeDirect || environmentHits.Load() != beforeEnvironment+1 {
						t.Fatal("default request did not use the environment proxy exclusively")
					}
				} else if directHits.Load() != beforeDirect+1 || environmentHits.Load() != beforeEnvironment {
					t.Fatal("default direct request or NO_PROXY rule did not reach the origin directly")
				}
			}
			request, err := http.NewRequest(http.MethodPost, tavilyOrigin+"/search", nil)
			if err != nil {
				t.Fatal(err)
			}
			if transport.Proxy == nil {
				t.Fatal("client disabled environment routing")
			}
			proxyURL, err := transport.Proxy(request)
			if err != nil || (mode == "configured" && (proxyURL == nil || proxyURL.String() != environment.URL)) ||
				(mode == "unset" && proxyURL != nil) {
				t.Fatal("unexpected HTTPS environment routing")
			}
			if mode == "configured" && target.name != "Tavily" {
				testExplicitRouteOrder(t, target.client, &directHits, &environmentHits)
			}
		})
	}

	if mode == "configured" {
		environment.Close()
		before := directHits.Load()
		client := newTavilyClient().client
		defer client.CloseIdleConnections()
		transport := client.Transport.(*http.Transport)
		dial := transport.DialContext
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			if address == "service.invalid:80" {
				address = origin.Listener.Addr().String()
			}
			return dial(ctx, network, address)
		}
		assertProxyTestFailure(t, client, "http://service.invalid")
		if directHits.Load() != before {
			t.Fatal("failed environment proxy fell back to direct")
		}
	}
}

func testExplicitRouteOrder(t *testing.T, base *http.Client, directHits, environmentHits *atomic.Int32) {
	t.Helper()
	var explicitHits atomic.Int32
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		explicitHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer peer.Close()
	config := outboundproxy.Input{Type: "http", Address: peer.Listener.Addr().String()}
	// Build a normal saved configuration so the test covers the same selection
	// entry point used by both model requests and JDBC artifact downloads.
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	const binding = "fixture:public-http-proxy"
	saved, err := outboundproxy.Update(vault, binding, nil, &config)
	if err != nil {
		t.Fatal(err)
	}
	route, err := outboundproxy.Open(vault, binding, saved)
	if err != nil {
		t.Fatal(err)
	}
	client, release, err := route.Client(base)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	beforeDirect, beforeEnvironment := directHits.Load(), environmentHits.Load()
	getProxyTestReply(t, client, "http://service.invalid")
	getProxyTestReply(t, client, "http://direct.invalid")
	if explicitHits.Load() != 2 || directHits.Load() != beforeDirect || environmentHits.Load() != beforeEnvironment {
		t.Fatal("explicit proxy did not take precedence over environment and NO_PROXY")
	}
	peer.Close()
	release()
	assertProxyTestFailure(t, client, "http://service.invalid")
	assertProxyTestFailure(t, client, "http://direct.invalid")
	if directHits.Load() != beforeDirect || environmentHits.Load() != beforeEnvironment {
		t.Fatal("failed explicit proxy fell back to environment or direct")
	}
}

func getProxyTestReply(t *testing.T, client *http.Client, target string) {
	t.Helper()
	response, err := client.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("unexpected status %d", response.StatusCode)
	}
}

func assertProxyTestFailure(t *testing.T, client *http.Client, target string) {
	t.Helper()
	if response, err := client.Get(target); err == nil {
		response.Body.Close()
		t.Fatal("request succeeded after proxy stopped")
	}
}
