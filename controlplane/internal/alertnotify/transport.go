package alertnotify

import (
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

func normalizeEndpoint(raw string) (string, error) {
	if raw == "" || len(raw) > 4096 || strings.Contains(raw, "#") || strings.ContainsFunc(raw, unicode.IsControl) {
		return "", ErrInvalid
	}
	endpoint, err := url.Parse(raw)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Opaque != "" {
		return "", ErrInvalid
	}
	if strings.ContainsFunc(endpoint.Path, unicode.IsControl) || strings.HasSuffix(endpoint.Host, ":") {
		return "", ErrInvalid
	}
	if !strings.HasPrefix(endpoint.Host, "[") && strings.Count(endpoint.Host, ":") > 1 {
		return "", ErrInvalid
	}
	if port := endpoint.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return "", ErrInvalid
		}
	}
	// Administrators may deliberately select private and loopback receivers.
	// Resolve only while dialing; a separate DNS check would not pin a target.
	return endpoint.String(), nil
}

func webhookClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                  nil,
			DialContext:            (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2:      true,
			TLSHandshakeTimeout:    5 * time.Second,
			ResponseHeaderTimeout:  5 * time.Second,
			ExpectContinueTimeout:  time.Second,
			MaxResponseHeaderBytes: 32 << 10,
			MaxIdleConns:           8,
			MaxIdleConnsPerHost:    4,
			MaxConnsPerHost:        4,
			IdleConnTimeout:        30 * time.Second,
			DisableCompression:     true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       8 * time.Second,
	}
}
