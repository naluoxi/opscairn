package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/panelrelease"
)

func TestAboutRoute(t *testing.T) {
	for _, bypass := range []bool{false, true} {
		s := NewServer(nil, 0, agentapi.NewHub(), nil, authz.AllowAll{}, bypass, 0, false)
		r := gin.New()
		if err := s.Register(r); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/about", nil))
		if !bypass {
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("anonymous About returned %d", w.Code)
			}
			continue
		}
		var info panelrelease.About
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &info) != nil ||
			info.Current != agentapi.ServerVersion() || info.Status != "unknown" ||
			len(info.NotifyTags) > 0 || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("unexpected uncached About: %d %s", w.Code, w.Body)
		}
	}
}
