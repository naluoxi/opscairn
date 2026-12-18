package systemsettings

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"github.com/naluoxi/opscairn/controlplane/internal/testutil/proxyfixture"
)

const testAsset = "https://github.com/naluoxi/opscairn/releases/download/v0.2.0-rc.2/opscairn-agent-v0.2.0-rc.2-linux-amd64.tar.gz"

func TestGHProxyPrefix(t *testing.T) {
	for _, bad := range []string{
		"http://proxy.invalid", "https://user:secret@host", "https://host/?secret",
		"https://host#", "https://host/a/../other", "https://host/%2e%2e",
		"https://host:0/", "https://host:65536", "https://[abc]/", "https://host\\foo",
	} {
		if _, err := normalizeGHProxy(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted invalid GHProxy prefix %q", bad)
		}
	}
	for _, prefix := range []string{"https://mirror.invalid", "https://[::1]:8443/proxy"} {
		if got, err := normalizeGHProxy(" " + prefix + "/// "); err != nil || got != prefix {
			t.Errorf("unexpected prefix %q, %v", got, err)
		}
	}
}

func TestGHProxyAndNetworkProxy(t *testing.T) {
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.RequestURI != "/mirror/"+testAsset ||
			r.Header.Get("Authorization") != "" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("unexpected mirror request")
		}
		io.WriteString(w, "package")
	}))
	defer origin.Close()
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"http", "socks5"} {
		t.Run(kind, func(t *testing.T) {
			user, password := "test-user", "test-password"
			peer := proxyfixture.Start(t, kind, origin.Listener.Addr().String(), user, password)
			input := &outboundproxy.Input{Type: kind, Address: peer.Address, Username: user, Password: &password}
			encrypted, err := outboundproxy.Update(vault, gitHubDownloadKey, nil, input)
			if err != nil {
				t.Fatal(err)
			}
			proxy, err := outboundproxy.Open(vault, gitHubDownloadKey, encrypted)
			if err != nil {
				t.Fatal(err)
			}
			client, release, err := proxy.Client(origin.Client())
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			body, err := fetchGitHubAsset(t.Context(), client, origin.URL+"/mirror/", testAsset, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer body.Close()
			data, err := io.ReadAll(body)
			if err != nil || string(data) != "package" || peer.Authenticated.Load() != 1 {
				t.Fatal("asset not retrieved via authenticated proxy")
			}
		})
	}
}

type gitHubRoundTrip func(*http.Request) (*http.Response, error)

func (f gitHubRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGitHubAssetRedirects(t *testing.T) {
	const cdn = "https://release-assets.githubusercontent.com/file?sig=private"
	for _, test := range []struct {
		location string
		status   int
		ok       bool
	}{
		{cdn, 200, true},
		{cdn, 403, false},
		{cdn, 206, false},
		{"http://release-assets.githubusercontent.com/file", 200, false},
		{"https://user@objects.githubusercontent.com/file", 200, false},
		{"https://127.0.0.1/admin", 200, false},
		{"https://github.com/naluoxi/unrelated", 200, false},
	} {
		calls := 0
		client := &http.Client{Transport: gitHubRoundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			resp := &http.Response{Body: http.NoBody, Header: make(http.Header), StatusCode: test.status}
			switch r.URL.String() {
			case testAsset:
				resp.StatusCode = http.StatusFound
				resp.Header.Set("Location", test.location)
			case cdn:
				if r.Referer() != "" {
					t.Fatal("referer forwarded to CDN")
				}
			default:
				t.Fatal("unexpected redirect target")
			}
			return resp, nil
		})}
		if _, err := fetchGitHubAsset(context.Background(), client, "", testAsset+"/../other", 0); err == nil || calls != 0 {
			t.Fatal("invalid manifest URL reached transport")
		}
		body, err := fetchGitHubAsset(t.Context(), client, "", testAsset, 0)
		if body != nil {
			body.Close()
		}
		if (err == nil) != test.ok || (err != nil && strings.Contains(err.Error(), "private")) {
			t.Fatalf("unexpected redirect result for %q: %v", test.location, err)
		}
	}
}

func TestGitHubProbeRange(t *testing.T) {
	for _, tc := range []struct {
		status       int
		length       int64
		contentRange string
		ok           bool
	}{
		{200, 100, "", true}, {200, 12, "", false}, {206, 3, "bytes 0-2/100", true}, {206, 3, "bytes 0-2/99", false}, {404, 0, "", false},
	} {
		client := &http.Client{Transport: gitHubRoundTrip(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("Range") != "bytes=0-2" {
				t.Fatal("probe must request only the archive header")
			}
			if req.URL.String() == testAsset {
				return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://release-assets.githubusercontent.com/file"}}, Body: http.NoBody}, nil
			}
			return &http.Response{StatusCode: tc.status, ContentLength: tc.length, Header: http.Header{"Content-Range": {tc.contentRange}}, Body: http.NoBody}, nil
		})}
		body, err := fetchGitHubAsset(t.Context(), client, "", testAsset, 100)
		if body != nil {
			body.Close()
		}
		if (err == nil) != tc.ok {
			t.Fatal(tc, err)
		}
	}
}
