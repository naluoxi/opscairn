package alertnotify

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebhookExactBodyHeadersAndStatusClassification(t *testing.T) {
	body := []byte("{\n  \"event_id\": \"101\", \"value\": 1.00\n}\n")
	secret := "isolated-test-token"
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(received, body) {
			t.Error("stored payload bytes changed during transmission")
		}
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-OpsCairn-Token") != secret || r.Header.Get("X-OpsCairn-Event-ID") != "101" {
			t.Error("webhook headers do not match the agreed protocol")
		}
		for _, name := range []string{"Authorization", "Idempotency-Key", "X-Idempotency-Key"} {
			if r.Header.Get(name) != "" {
				t.Error("unexpected authentication or replay header")
			}
		}
		status, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "receiver-secret-body-should-not-escape")
	}))
	defer receiver.Close()
	client := webhookClient()
	defer client.CloseIdleConnections()
	for _, test := range []struct {
		status int
		code   string
		retry  bool
	}{
		{200, "delivered", false}, {204, "delivered", false}, {299, "delivered", false},
		{300, "redirect_rejected", false}, {307, "redirect_rejected", false},
		{400, "http_4xx", false}, {401, "http_4xx", false}, {404, "http_4xx", false},
		{408, "http_4xx", true}, {429, "http_4xx", true},
		{500, "http_5xx", true}, {503, "http_5xx", true}, {600, "unexpected_status", false},
	} {
		result := sendWebhook(context.Background(), client, destination{URL: receiver.URL + "/" + strconv.Itoa(test.status), Secret: secret}, body, 101)
		if result.code != test.code || result.retry != test.retry {
			t.Fatalf("status %d classification: %+v", test.status, result)
		}
		if test.status >= 600 {
			if result.httpStatus != nil {
				t.Fatal("invalid HTTP status cannot be persisted as a real status")
			}
		} else if result.httpStatus == nil || *result.httpStatus != test.status {
			t.Fatalf("status %d was not preserved", test.status)
		}
		for _, forbidden := range []string{secret, receiver.URL, "receiver-secret-body"} {
			if strings.Contains(fmt.Sprint(result), forbidden) {
				t.Fatal("delivery diagnostics exposed receiver data")
			}
		}
	}
}

func TestWebhookSenderRejectsRedirectAndInvalidDestination(t *testing.T) {
	var targetCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", target.URL)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	client := webhookClient()
	defer client.CloseIdleConnections()
	result := sendWebhook(context.Background(), client, destination{URL: origin.URL, Secret: "isolated-token"}, []byte(`{}`), 101)
	if result.code != "redirect_rejected" || result.retry || targetCalls.Load() != 0 {
		t.Fatal("redirect sent a second request or was marked retryable")
	}
	for _, dest := range []destination{
		{URL: target.URL, Secret: ""},
		{URL: target.URL, Secret: " isolated-token"},
		{URL: target.URL, Secret: "isolated-token "},
		{URL: target.URL, Secret: "isolated\x01token"},
		{URL: "http://user:password@127.0.0.1/", Secret: "isolated-token"},
		{URL: "file:///tmp/invalid", Secret: "isolated-token"},
	} {
		result := sendWebhook(context.Background(), client, dest, []byte(`{}`), 101)
		if result.code != "invalid_config" || result.retry || result.httpStatus != nil {
			t.Fatal("invalid destination was sent or exposed diagnostics")
		}
	}
	if targetCalls.Load() != 0 {
		t.Fatal("invalid configuration reached a receiver")
	}
}

func TestWebhookSenderNetworkFailureCodes(t *testing.T) {
	client := webhookClient()
	defer client.CloseIdleConnections()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddress := listener.Addr().String()
	listener.Close()
	result := sendWebhook(context.Background(), client, destination{URL: "http://" + closedAddress + "/?token=synthetic-url-secret", Secret: "isolated-token"}, []byte(`{}`), 101)
	if result.code != "connect_failed" || !result.retry || result.httpStatus != nil || strings.Contains(fmt.Sprint(result), "synthetic-url-secret") {
		t.Fatal("network failure leaked details or was misclassified")
	}
	receiver := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	receiver.Config.ErrorLog = log.New(io.Discard, "", 0)
	receiver.StartTLS()
	defer receiver.Close()
	result = sendWebhook(context.Background(), client, destination{URL: receiver.URL, Secret: "isolated-token"}, []byte(`{}`), 101)
	if result.code != "tls_failed" || !result.retry || result.httpStatus != nil {
		t.Fatal("untrusted TLS receiver was not rejected safely")
	}
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("HTTPS delivery unexpectedly fell back to a plaintext request")
	}))
	defer plain.Close()
	result = sendWebhook(context.Background(), client, destination{URL: strings.Replace(plain.URL, "http://", "https://", 1), Secret: "isolated-token"}, []byte(`{}`), 101)
	if result.code != "tls_failed" || !result.retry || result.httpStatus != nil {
		t.Fatal("HTTP response to TLS was not classified safely")
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	result = sendWebhook(ctx, client, destination{URL: receiver.URL, Secret: "isolated-token"}, []byte(`{}`), 101)
	if result.code != "timeout" || !result.retry || result.httpStatus != nil {
		t.Fatal("expired context was not classified as a bounded timeout")
	}
}

type bodyReadProbe struct {
	reads, closes int
}

func (b *bodyReadProbe) Read([]byte) (int, error) {
	b.reads++
	return 0, io.EOF
}

func (b *bodyReadProbe) Close() error {
	b.closes++
	return nil
}

type senderRoundTripper func(*http.Request) (*http.Response, error)

func (f senderRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestWebhookSenderClosesResponseWithoutReading(t *testing.T) {
	body := &bodyReadProbe{}
	client := &http.Client{Transport: senderRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.GetBody != nil {
			t.Error("request was made automatically replayable")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: body, Header: make(http.Header)}, nil
	})}
	result := sendWebhook(context.Background(), client, destination{URL: "http://receiver.invalid", Secret: "isolated-token"}, []byte(`{}`), 101)
	if result.code != "delivered" || body.reads != 0 || body.closes != 1 {
		t.Fatal("receiver body was read or not closed")
	}
}
