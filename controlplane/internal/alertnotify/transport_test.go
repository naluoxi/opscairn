package alertnotify

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeEndpoint(t *testing.T) {
	for _, endpoint := range []string{
		"http://127.0.0.1:8080/notify",
		"http://localhost/notify",
		"https://10.1.2.3:443/notify?token=example%2Ftoken",
		"http://[::1]:8080/notify",
		"https://receiver.example/notify",
	} {
		if normalized, err := normalizeEndpoint(endpoint); err != nil || normalized != endpoint {
			t.Fatal("valid explicit receiver was rejected")
		}
	}
	for _, endpoint := range []string{
		"", "/notify", "file:///tmp/notify", "ftp://receiver.example/notify",
		"http:///notify", "https://user:password@receiver.example/notify",
		"https://user@receiver.example/notify", "https://receiver.example/notify#fragment",
		"https://receiver.example/notify#", "http://receiver.example:0/notify",
		"http://receiver.example:65536/notify", "http://receiver.example:/notify",
		"http://receiver.example:abc/notify", "http://::1/notify",
		"https://receiver.example/notify\r\nInjected: yes", "https://receiver.example/notify\u0085",
		"https://receiver.example/%0anotify", "https://receiver.example/" + strings.Repeat("a", 4096),
	} {
		if _, err := normalizeEndpoint(endpoint); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid endpoint was accepted")
		}
	}
}

func TestWebhookClientIgnoresAmbientProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/notify" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("receiver observed unexpected path or proxy credentials")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	client := webhookClient()
	defer client.CloseIdleConnections()
	transport := client.Transport.(*http.Transport)
	if transport.Proxy != nil {
		t.Fatal("ambient proxy resolution is enabled")
	}
	// A DNS name avoids net/http's built-in localhost proxy bypass. The test
	// dialer sends only this synthetic authority to the isolated receiver.
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "receiver.invalid:80" {
			return nil, errors.New("unexpected dial target")
		}
		return (&net.Dialer{}).DialContext(ctx, network, receiver.Listener.Addr().String())
	}
	response, err := client.Get("http://receiver.invalid/notify")
	if err != nil {
		t.Fatal("direct delivery through isolated receiver failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatal("unexpected receiver status")
	}
}

func TestWebhookClientDoesNotFollowRedirect(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-OpsCairn-Token") != "isolated-test-secret" {
			t.Error("origin did not receive synthetic authentication")
		}
		w.Header().Set("Location", target.URL)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	client := webhookClient()
	defer client.CloseIdleConnections()
	request, err := http.NewRequest(http.MethodPost, origin.URL, strings.NewReader("isolated-test"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-OpsCairn-Token", "isolated-test-secret")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal("redirect was not exposed as a receiver response")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusTemporaryRedirect || redirected.Load() != 0 {
		t.Fatal("request or credentials followed a redirect")
	}
}

func TestWebhookClientBoundsAndCancellation(t *testing.T) {
	client := webhookClient()
	defer client.CloseIdleConnections()
	transport := client.Transport.(*http.Transport)
	if client.Timeout != 8*time.Second || transport.ResponseHeaderTimeout <= 0 || transport.TLSHandshakeTimeout <= 0 || transport.MaxResponseHeaderBytes != 32<<10 {
		t.Fatal("HTTP resource bounds are missing")
	}
	if transport.TLSClientConfig != nil && transport.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("TLS certificate verification is disabled")
	}
	entered := make(chan struct{})
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
	}))
	defer receiver.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, receiver.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		response, err := client.Do(request)
		if response != nil {
			response.Body.Close()
		}
		result <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("isolated receiver was not reached")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("request cancellation was not preserved")
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled request did not return promptly")
	}
}
