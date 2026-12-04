package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestPersonalUploadOrigin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		origin string
		want   int
	}{
		{"https://panel.example", http.StatusNoContent},
		{"https://other.example", http.StatusForbidden},
		{"", http.StatusNoContent},
	} {
		t.Run(tc.origin, func(t *testing.T) {
			r := gin.New()
			r.POST("/upload", personalUploadOrigin(), func(c *gin.Context) {
				c.Status(http.StatusNoContent)
			})
			req := httptest.NewRequest(http.MethodPost, "https://panel.example/upload", strings.NewReader("body"))
			req.Header.Set("Origin", tc.origin)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status=%d want=%d", w.Code, tc.want)
			}
		})
	}
}

func TestDisabledPersonalSpaceReturnsExplicitState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	s := &Server{}
	r.GET("/personal-space", s.handlePersonalSpace)
	r.GET("/files", s.handlePersonalFiles)
	for _, tc := range []struct {
		path     string
		want     int
		contains string
	}{
		{"/personal-space", 200, `"state":"disabled"`},
		{"/files", 503, `"code":"disabled"`},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != tc.want || !strings.Contains(w.Body.String(), tc.contains) {
			t.Fatalf("%s: %d %s", tc.path, w.Code, w.Body.String())
		}
	}
}
