package api

import (
	"crypto/tls"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

func TestInstallationWebAddressUsesExplicitOrSameOriginPage(t *testing.T) {
	const direct = "http://192.168.1.10:8080"
	const proxied = "https://panel.example:8443"
	for _, tc := range []struct {
		name, host, explicit, page, site, want string
		origins                                []string
		tls                                    bool
	}{
		{name: "explicit wins", host: "192.168.1.10:8080", explicit: "https://downloads.example/panel", page: direct, origins: []string{direct}, want: "https://downloads.example/panel"},
		{name: "direct LAN HTTP", host: "192.168.1.10:8080", page: direct, origins: []string{direct}, want: direct},
		{name: "HTTPS behind proxy", host: "panel.example:8443", page: proxied, origins: []string{proxied}, site: "same-origin", want: proxied},
		{name: "HTTP behind proxy", host: "panel.example:8000", page: "http://panel.example:8000", origins: []string{"http://panel.example:8000"}, want: "http://panel.example:8000"},
		{name: "Host and forwarded headers only", host: "panel.example:8443", page: proxied},
		{name: "forged body and Origin do not match Host", host: "panel.example:8443", page: "https://other.example", origins: []string{"https://other.example"}},
		{name: "forged Origin differs from page", host: "panel.example:8443", page: "https://other.example", origins: []string{proxied}},
		{name: "cross site fetch metadata", host: "panel.example:8443", page: proxied, origins: []string{proxied}, site: "cross-site"},
		{name: "HTTP origin on direct TLS", host: "192.168.1.10:8080", page: direct, origins: []string{direct}, tls: true},
		{name: "non-web scheme", host: "panel.example:8443", page: "ftp://panel.example:8443", origins: []string{"ftp://panel.example:8443"}},
		{name: "Origin with a path", host: "panel.example:8443", page: proxied + "/path", origins: []string{proxied + "/path"}},
		{name: "repeated Origin", host: "panel.example:8443", page: proxied, origins: []string{proxied, proxied}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := (&Server{}).WithAgentEnrollment(nil, nil, config.Enrollment{PublicURL: tc.explicit})
			req := httptest.NewRequest("POST", "http://"+tc.host+"/api/hosts/7/agent-enrollment", nil)
			// Deliberately inconsistent proxy headers cannot override the browser origin.
			req.Header.Set("X-Forwarded-Host", "forwarded.invalid")
			req.Header.Set("X-Forwarded-Proto", "ftp")
			req.Header.Set("Sec-Fetch-Site", tc.site)
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			for _, origin := range tc.origins {
				req.Header.Add("Origin", origin)
			}
			if got := server.installationURL(req, tc.page); got != tc.want {
				t.Fatalf("resolved URL = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInstallationCAPinUsesBothDeliveryProtocols(t *testing.T) {
	const secure = "https://panel.example:8443"
	const cleartext = "http://panel.example:8080"
	for _, tc := range []struct {
		name, origin, header, download string
		secureCookie, directTLS, pin   bool
	}{
		{"direct HTTPS", secure, secure, secure, false, true, false},
		{"HTTPS behind proxy with Secure cookie", secure, secure, secure, true, false, false},
		{"HTTPS claim without secure delivery evidence", secure, secure, secure, false, false, true},
		{"HTTP delivery and HTTPS download", cleartext, cleartext, secure, false, false, true},
		{"HTTPS delivery and HTTP download", secure, secure, cleartext, true, false, true},
		{"both HTTP", cleartext, cleartext, cleartext, false, false, true},
		{"unverified origin with explicit HTTPS", secure, "", secure, true, false, true},
		{"unknown origin with native TLS", "", "", secure, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &Server{cookieSecure: tc.secureCookie}
			req := httptest.NewRequest("POST", "http://panel.example:8443/api/enrollment", nil)
			if tc.origin == cleartext {
				req.Host = "panel.example:8080"
			}
			if tc.directTLS {
				req.TLS = &tls.ConnectionState{}
			}
			req.Header.Set("Origin", tc.header)
			req.Header.Set("X-Forwarded-Proto", "https")
			if server.installationRequiresCAPin(req, tc.origin, tc.download) != tc.pin {
				t.Fatalf("CA pin requirement = %v", !tc.pin)
			}
		})
	}
}

func TestAgentDownloadsExcludePackageCache(t *testing.T) {
	router := gin.New()
	(&Server{}).registerAgentDownloads(router.Group("/api"))
	for path, want := range map[string]int{
		"/api/agent/artifacts/package.tar.gz": 404,
		"/api/agent/ca.pem":                   503,
		"/api/agent/manifest":                 503,
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s: status %d, want %d", path, rec.Code, want)
		}
	}
}
