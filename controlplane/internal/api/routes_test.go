package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
)

func TestAPINamespace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	NewServer(nil, 0, agentapi.NewHub(), nil, authz.AllowAll{}, false, 0, false).Register(r)
	for _, route := range r.Routes() {
		if route.Path == "/" && route.Method == http.MethodGet {
			continue // Existing development HTML shell, not an API.
		}
		// RFC 8414 and RFC 9728 reserve these exact GET paths at the origin.
		// Registration, authorization and token exchange stay under /api/.
		if route.Method == http.MethodGet && (route.Path == "/.well-known/oauth-authorization-server" ||
			route.Path == "/.well-known/oauth-protected-resource/api/mcp") {
			response := httptest.NewRecorder()
			r.ServeHTTP(response, httptest.NewRequest(route.Method, route.Path, nil))
			if response.Code != http.StatusNotFound {
				t.Fatalf("disabled discovery returned %d for %s", response.Code, route.Path)
			}
			continue
		}
		if !strings.HasPrefix(route.Path, "/api/") {
			t.Fatalf("backend route escaped API namespace: %s %s", route.Method, route.Path)
		}
		if strings.Contains(route.Path, "/api/api/") {
			t.Fatalf("API prefix applied twice: %s", route.Path)
		}
	}
	for _, path := range []string{"/api/hosts", "/api/ws/terminal", "/api/ws/ssh-terminal", "/api/ws/vnc/1", "/api/hosts/1/vnc", "/api/credentials"} {
		response := httptest.NewRecorder()
		r.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("%s must retain authentication: %d", path, response.Code)
		}
	}
	for _, path := range []string{"/hosts", "/ws/terminal", "/ws/ssh-terminal", "/healthz"} {
		response := httptest.NewRecorder()
		r.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("legacy API route still available: %s (%d)", path, response.Code)
		}
	}
	for _, path := range []string{"/api", "/api/not-found", "/api/hosts/not-a-route"} {
		response := httptest.NewRecorder()
		r.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		var body map[string]string
		if response.Code != http.StatusNotFound || !strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") || json.Unmarshal(response.Body.Bytes(), &body) != nil || body["error"] == "" {
			t.Fatalf("unknown API must return JSON 404: %s", path)
		}
	}
}

func TestAuthRateIP(t *testing.T) {
	const peer = "192.0.2.10:41000"
	const client = "198.51.100.20"
	trusted := []string{"192.0.2.0/24"}
	for _, tc := range []struct {
		name                      string
		proxies                   []string
		peer, header, value, want string
	}{
		{"default", nil, peer, "X-Forwarded-For", client, "192.0.2.10"},
		{"other peer", []string{"192.0.2.11"}, peer, "X-Forwarded-For", client, "192.0.2.10"},
		{"trusted proxy", trusted, peer, "X-Forwarded-For", client, client},
		{"trusted hops", trusted, peer, "X-Forwarded-For", client + ", 192.0.2.9", client},
		{"no header", trusted, peer, "", "", "192.0.2.10"},
		{"unusable address", trusted, peer, "X-Forwarded-For", "unknown", "192.0.2.10"},
		{"other header", trusted, peer, "X-Real-IP", client, "192.0.2.10"},
		{"IPv6", []string{"2001:db8::1"}, "[2001:db8::1]:41000", "X-Forwarded-For", "2001:0db8:0:1::20", "2001:db8:0:1::20"},
		{"scoped IPv6 peer", nil, "[fe80::1%eth0]:41000", "", "", "fe80::1%eth0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, engine := gin.CreateTestContext(httptest.NewRecorder())
			if err := new(Server).Register(engine, tc.proxies...); err != nil {
				t.Fatal(err)
			}
			c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
			c.Request.RemoteAddr = tc.peer
			if tc.header != "" {
				c.Request.Header.Set(tc.header, tc.value)
			}
			if ip := authRateIP(c); ip != tc.want {
				t.Errorf("auth rate IP = %q, want %q", ip, tc.want)
			}
		})
	}
}
