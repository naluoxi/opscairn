package aichat

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

type faviconTestTransport func(*http.Request) (*http.Response, error)

func (f faviconTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func iconReply(status int, media string, body []byte) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {media}},
		Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body))}
}

func sampleIcon(t *testing.T, width int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, width, 16))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestGoogleIconFixedRequestsAndSafeRaster(t *testing.T) {
	const host = "docs.python.org"
	pngData := sampleIcon(t, 16)
	for _, tc := range []struct {
		name, location, media string
		body                  []byte
		status                int
		calls                 int
		want                  bool
	}{
		{"PNG", "https://t2.gstatic.com/faviconV2?url=http://localhost/private", "image/png", pngData, 200, 2, true},
		{"other host", "https://evil.example/faviconV2", "image/png", pngData, 200, 1, false},
		{"wrong path", "https://t2.gstatic.com/anything", "image/png", pngData, 200, 1, false},
		{"non HTTPS", "http://t2.gstatic.com/faviconV2", "image/png", pngData, 200, 1, false},
		{"port", "https://t2.gstatic.com:444/faviconV2", "image/png", pngData, 200, 1, false},
		{"SVG", "", "image/svg+xml", []byte("<svg/>"), 200, 1, false},
		{"HTML", "", "image/png", []byte("<html>"), 200, 1, false},
		{"large", "", "image/png", make([]byte, faviconMaxResponse+1), 200, 1, false},
		{"large raster dimensions", "", "image/png", sampleIcon(t, 65), 200, 1, false},
		{"placeholder status", "", "image/png", pngData, 404, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: faviconTestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Referer") != "" {
					t.Fatal("unexpected outbound metadata")
				}
				if calls == 1 {
					if r.URL.Host != "www.google.com" || r.URL.Path != "/s2/favicons" ||
						r.URL.Query().Get("domain") != host || len(r.URL.Query()) != 2 {
						t.Fatal("unexpected first request")
					}
					if tc.location != "" {
						reply := iconReply(301, "text/html", nil)
						reply.Header.Set("Location", tc.location)
						return reply, nil
					}
				} else if r.URL.Host != "t2.gstatic.com" || r.URL.Path != "/faviconV2" ||
					r.URL.Query().Get("url") != "http://"+host || len(r.URL.Query()) != 5 {
					t.Fatal("redirect escaped fixed icon request")
				}
				return iconReply(tc.status, tc.media, tc.body), nil
			})}
			data := fetchGoogleIcon(context.Background(), client, outboundproxy.Config{}, host)
			if calls != tc.calls || (len(data) > 0) != tc.want {
				t.Fatalf("calls=%d, returned icon=%t", calls, len(data) > 0)
			}
			if tc.want {
				if _, err := png.Decode(bytes.NewReader(data)); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestIconExplicitProxyNeverFallsBack(t *testing.T) {
	const username = "icon-user"
	password := "fixture-password"
	var hits, environment, direct atomic.Int32
	proxyPeer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != http.MethodConnect || r.Host != "www.google.com:443" ||
			r.Header.Get("Proxy-Authorization") != "Basic aWNvbi11c2VyOmZpeHR1cmUtcGFzc3dvcmQ=" {
			t.Error("incorrect CONNECT or missing authentication")
		}
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer proxyPeer.Close()
	transport := newFaviconClient().Transport.(*http.Transport)
	transport.Proxy = func(*http.Request) (*url.URL, error) {
		environment.Add(1)
		return nil, nil
	}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != proxyPeer.Listener.Addr().String() {
			direct.Add(1)
			return nil, errors.New("fixture disallows other destinations")
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	vault, err := credential.New("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	if err != nil {
		t.Fatal(err)
	}
	input := outboundproxy.Input{Type: "http", Address: proxyPeer.Listener.Addr().String(), Username: username, Password: &password}
	ciphertext, err := outboundproxy.Update(vault, "icon", nil, &input)
	if err != nil {
		t.Fatal(err)
	}
	config, err := outboundproxy.Open(vault, "icon", ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	if data := fetchGoogleIcon(context.Background(), &http.Client{Transport: transport}, config, "docs.python.org"); data != nil ||
		hits.Load() != 1 || environment.Load() != 0 || direct.Load() != 0 {
		t.Fatal("failed explicit proxy fell back")
	}
}

func TestIconSOCKSAuthenticationFailureDoesNotFallBack(t *testing.T) {
	const proxyAddress = "icon-proxy.invalid:1080"
	var hits, other atomic.Int32
	transport := newFaviconClient().Transport.(*http.Transport)
	transport.Proxy = func(*http.Request) (*url.URL, error) {
		other.Add(1)
		return nil, nil
	}
	authenticated := make(chan []byte, 1)
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != proxyAddress {
			other.Add(1)
			return nil, errors.New("fixture disallows other destinations")
		}
		hits.Add(1)
		client, peer := net.Pipe()
		go func() {
			defer peer.Close()
			peer.SetDeadline(time.Now().Add(time.Second))
			read := func(size int) []byte {
				raw := make([]byte, size)
				if _, err := io.ReadFull(peer, raw); err != nil {
					return nil
				}
				return raw
			}
			hello := read(2)
			if len(hello) != 2 || hello[0] != 5 || !bytes.Contains(read(int(hello[1])), []byte{2}) {
				return
			}
			peer.Write([]byte{5, 2})
			user := read(2)
			if len(user) != 2 || user[0] != 1 {
				return
			}
			username := read(int(user[1]))
			size := read(1)
			if len(size) != 1 {
				return
			}
			authenticated <- append(username, read(int(size[0]))...)
			peer.Write([]byte{1, 1})
		}()
		return client, nil
	}
	vault, err := credential.New("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	if err != nil {
		t.Fatal(err)
	}
	password := "fixture-password"
	input := outboundproxy.Input{Type: "socks5", Address: proxyAddress, Username: "fixture-user", Password: &password}
	ciphertext, err := outboundproxy.Update(vault, "icon", nil, &input)
	if err != nil {
		t.Fatal(err)
	}
	config, err := outboundproxy.Open(vault, "icon", ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if icon := fetchGoogleIcon(ctx, &http.Client{Transport: transport}, config, "docs.python.org"); icon != nil ||
		hits.Load() != 1 || other.Load() != 0 {
		t.Fatal("failed SOCKS route fell back")
	}
	select {
	case auth := <-authenticated:
		if string(auth) != "fixture-user"+"fixture-password" {
			t.Fatal("unexpected SOCKS credentials")
		}
	default:
		t.Fatal("SOCKS authentication was not attempted")
	}
}

func TestIconHostnameAndOpaqueIDs(t *testing.T) {
	if host := faviconHostname("https://Docs.Python.Org:443/path?x=1#heading"); host != "docs.python.org" {
		t.Fatalf("unexpected normalized domain %q", host)
	}
	for _, raw := range []string{"http://127.0.0.1", "https://192.168.0.10", "http://example.local/", "https://user@example.com/", "https://example.com:8443/", "https://" + strings.Repeat("a", 64) + ".com/"} {
		if faviconHostname(raw) != "" {
			t.Fatal("non-public source accepted")
		}
	}
	for _, id := range []string{"https://example.com", "Wabc.0", "WABC.1", "Wabc.01", "Wabc.81"} {
		if _, ok := webSourceTurnID(id); ok {
			t.Fatal("noncanonical source ID accepted")
		}
	}
}
