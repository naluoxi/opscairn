package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
)

// TestMeBypassInjectsDevActor 隔离验证开发豁免下 /api/auth/me 的放行路径。
func TestMeBypassInjectsDevActor(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := NewServer(nil, 0, agentapi.NewHub(), auth.NewService(nil, 0, 12, nil), authz.AllowAll{}, true /* authDisabled */, 0, false)
	r := gin.New()
	srv.Register(r)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/auth/me", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("豁免模式下 /api/auth/me 应 200，得到 %d: %s", w.Code, w.Body.String())
	}
	if body := w.Body.String(); body == "" || !contains(body, "dev") {
		t.Errorf("应返回 dev 身份，得到: %s", body)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
