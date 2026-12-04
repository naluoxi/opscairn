package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestAccountAIPreferencesHTTP(t *testing.T) {
	f := newSelfPasswordFixture(t)
	ctx := context.Background()
	user, password, err := f.auth.CreateUser(ctx, "ai-pref-user")
	if err != nil {
		t.Fatal(err)
	}
	admin, adminPassword, err := f.auth.CreateUserWithRole(ctx, "ai-pref-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, user.Username, password, 200)
	adminCookie := f.login(t, admin.Username, adminPassword, 200)
	const path = "/api/account/ai-preferences"
	f.request(t, "GET", path, nil, nil, "", 401)
	response, body := f.request(t, "GET", path, nil, cookie, "", 200)
	if string(body) != `{"running_input_mode":"steer","version":"0"}` || response.Header.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("default/cache: %s", body)
	}
	for _, payload := range []string{
		`null`, `{}`, `{"version":"0"}`, `{"running_input_mode":"steer"}`,
		`{"running_input_mode":null,"version":"0"}`, `{"running_input_mode":"queue","version":null}`,
		`{"running_input_mode":"other","version":"0"}`, `{"running_input_mode":"queue","version":"-1"}`,
		`{"running_input_mode":"queue","version":"0","user_id":"1"}`,
		`{"running_input_mode":"queue","version":"0"} {}`, strings.Repeat(" ", 1024) + `{}`,
	} {
		f.request(t, "PUT", path, []byte(payload), cookie, f.server.URL, 400)
	}
	const update = `{"running_input_mode":"queue","version":"0"}`
	f.request(t, "PUT", path, []byte(update), cookie, "https://untrusted.example", 403)
	_, body = f.request(t, "PUT", path, []byte(update), cookie, f.server.URL, 200)
	if string(body) != `{"running_input_mode":"queue","version":"1"}` {
		t.Fatal("save", string(body))
	}
	_, body = f.request(t, "PUT", path, []byte(update), cookie, f.server.URL, 409)
	if !strings.Contains(string(body), `"code":"preferences_changed"`) {
		t.Fatal("conflict", string(body))
	}
	_, body = f.request(t, "GET", path, nil, adminCookie, "", 200)
	if string(body) != `{"running_input_mode":"steer","version":"0"}` {
		t.Fatal("administrator inherited another account's preference", string(body))
	}
	reloadedCookie := f.login(t, user.Username, password, 200)
	_, body = f.request(t, "GET", path, nil, reloadedCookie, "", 200)
	if string(body) != `{"running_input_mode":"queue","version":"1"}` {
		t.Fatal("reload", string(body))
	}
	if _, err := f.db.Exec("UPDATE users SET enabled=false WHERE id=$1", user.ID); err != nil {
		t.Fatal(err)
	}
	f.request(t, "GET", path, nil, cookie, "", 401)
}

func TestAccountAIPreferencesRejectDevelopmentIdentity(t *testing.T) {
	router := gin.New()
	server := &Server{authDisabled: true}
	server.registerAIPreferenceRoutes(router.Group("/api"))
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(method, "/api/account/ai-preferences", nil))
		if response.Code != http.StatusForbidden {
			t.Fatalf("development identity: %s: %d", method, response.Code)
		}
	}
}
