package oauth

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/publicnet"
	"golang.org/x/net/http/httpproxy"
	"golang.org/x/net/publicsuffix"
)

// A CIMD client identifier needs a document path and cannot carry a query.
// Image URLs can include a CDN query, but follow the same origin and IP rules.
func metadataURL(id string) (*url.URL, error) {
	u, err := publicURL(id)
	if err != nil || u.Path == "" || u.Path == "/" || u.ForceQuery || u.RawQuery != "" {
		return nil, ErrInvalidClient
	}
	return u, nil
}

func publicURL(raw string) (*url.URL, error) {
	if len(raw) > 2048 || !strings.HasPrefix(raw, "https://") || strings.ContainsAny(raw, "#\\ ") || strings.ContainsFunc(raw, unicode.IsControl) {
		return nil, ErrInvalidClient
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Port() != "" && u.Port() != "443" {
		return nil, ErrInvalidClient
	}
	if _, err := config.ParseInstallationWebURL("https://" + u.Host); err != nil {
		return nil, ErrInvalidClient
	}
	host := strings.ToLower(u.Hostname())
	_, icann := publicsuffix.PublicSuffix(host[strings.LastIndexByte(host, '.')+1:])
	if _, err := publicsuffix.EffectiveTLDPlusOne(host); err != nil || !icann || net.ParseIP(host) != nil {
		return nil, ErrInvalidClient
	}
	return u, nil
}

// fetchPublic resolves the destination locally, even behind a proxy. Callers
// supply the deadline, limit the body for their media type and close it.
func (s *Service) fetchPublic(ctx context.Context, rawURL, accept string) (*http.Response, error) {
	original, err := publicURL(rawURL)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", original.Hostname()+".")
	if err != nil {
		return nil, ErrInvalidClient
	}
	req, client, err := s.publicRequest(ctx, original, ips, accept)
	if err != nil {
		return nil, err
	}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return nil, ErrInvalidClient
	}
	return resp, nil
}

func (s *Service) publicRequest(ctx context.Context, original *url.URL, ips []netip.Addr, accept string) (*http.Request, *http.Client, error) {
	if len(ips) == 0 {
		return nil, nil, ErrInvalidClient
	}
	for _, ip := range ips {
		if !publicnet.AllowedIP(ip) {
			return nil, nil, ErrInvalidClient
		}
	}
	// Go derives the CONNECT or SOCKS5 target from URL.Host. Keep the
	// original domain for virtual hosting and TLS certificate validation.
	authority := net.JoinHostPort(ips[0].String(), "443")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+authority, nil)
	if err != nil {
		return nil, nil, ErrInvalidClient
	}
	req.Host = original.Host
	req.URL.Path, req.URL.RawPath = original.Path, original.RawPath
	req.URL.RawQuery, req.URL.ForceQuery = original.RawQuery, original.ForceQuery
	req.Header.Set("Accept", accept)
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	tr := &http.Transport{
		DisableCompression:     true,
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 16 << 10,
		TLSClientConfig:        &tls.Config{ServerName: original.Hostname(), MinVersion: tls.VersionTLS12},
		DialContext:            dialer.DialContext,
		TLSHandshakeTimeout:    3 * time.Second,
	}
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if s.cimdProxy != nil {
		cfg, err := s.cimdProxy(ctx)
		if err != nil {
			return nil, nil, err
		}
		if cfg.Configured() {
			routed, _, err := cfg.Client(client)
			return req, routed, err
		}
	}

	proxy, err := environmentProxy(original)
	if err != nil {
		return nil, nil, ErrInvalidClient
	}
	if proxy != nil {
		tr.Proxy = http.ProxyURL(proxy)
		if proxy.Scheme == "https" {
			// The first TLS connection authenticates the proxy itself. The
			// second, inside CONNECT, uses the destination TLS config.
			tr.DialTLSContext = (&tls.Dialer{NetDialer: dialer}).DialContext
		}
	} else {
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			for _, ip := range ips {
				conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), "443"))
				if err == nil {
					return conn, nil
				}
			}
			return nil, ErrInvalidClient
		}
	}
	return req, client, nil
}

// Match NO_PROXY against the original name. httpproxy silently ignores a
// malformed proxy setting, so validate it first to avoid an unintended direct dial.
func environmentProxy(original *url.URL) (*url.URL, error) {
	env := httpproxy.FromEnvironment()
	if env.HTTPSProxy == "" {
		return nil, nil
	}
	if !strings.Contains(env.HTTPSProxy, "://") {
		env.HTTPSProxy = "http://" + env.HTTPSProxy
	}
	proxy, err := url.Parse(env.HTTPSProxy)
	if err != nil || proxy.Hostname() == "" {
		return nil, ErrInvalidClient
	}
	switch proxy.Scheme {
	case "http", "https", "socks5", "socks5h":
		return env.ProxyFunc()(original)
	default:
		return nil, ErrInvalidClient
	}
}
