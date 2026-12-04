package api

import (
	"crypto/sha256"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
)

func TestUploadConfirmationLoginBindingAndExpiry(t *testing.T) {
	for _, test := range []struct {
		name, cookie string
		expired      bool
		want         int
	}{
		{"other login", "different-login", false, 403},
		{"expired", "original-login", true, 410},
	} {
		t.Run(test.name, func(t *testing.T) {
			closed := 0
			expires := time.Now().Add(time.Minute)
			if test.expired {
				expires = time.Now().Add(-time.Second)
			}
			entry := &pendingFileUpload{id: "pending", actor: 42, login: sha256.Sum256([]byte("original-login")), target: fileaccess.Target{Host: 99}, expires: expires, finish: func(reason error) error { closed++; return reason }}
			server := &Server{fileUploads: map[string]*pendingFileUpload{"pending": entry}}
			router := gin.New()
			router.POST("/hosts/:host_id/uploads/:upload_id", func(c *gin.Context) { c.Set(actorKey, &auth.User{ID: 42}); server.handleFileUploadDecision(c) })
			request := httptest.NewRequest("POST", "/hosts/99/uploads/pending", strings.NewReader(`{"revision":"old"}`))
			request.Header.Set("Cookie", sessionCookie+"="+test.cookie)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != test.want {
				t.Fatal(response.Code, response.Body.String())
			}
			if test.expired && closed != 1 {
				t.Fatal("expired operation not closed exactly once")
			}
			if !test.expired && closed != 0 {
				t.Fatal("other login altered pending operation")
			}
			if test.expired {
				server.closeFileUpload(entry, nil)
				if closed != 1 {
					t.Fatal("cleanup repeated")
				}
			}
		})
	}
}
