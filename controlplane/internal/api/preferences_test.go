package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
)

func TestAccountPreferencesHTTPIsolationAndValidation(t *testing.T) {
	f := newSelfPasswordFixture(t)
	ctx := context.Background()
	user, password, err := f.auth.CreateUser(ctx, "preferences-user")
	if err != nil {
		t.Fatal(err)
	}
	other, otherPassword, err := f.auth.CreateUserWithRole(ctx, "preferences-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, user.Username, password, 200)
	otherCookie := f.login(t, other.Username, otherPassword, 200)
	const path = "/api/account/preferences"
	f.request(t, "GET", path, nil, nil, "", 401)
	f.request(t, "PUT", path, []byte(`{"terminal_font_family":"hack","terminal_font_size":16,"version":"0"}`), nil, f.server.URL, 401)
	response, body := f.request(t, "GET", path, nil, cookie, "", 200)
	if string(body) != `{"terminal_font_family":"hack","terminal_font_size":13,"version":"0"}` || response.Header.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("unexpected default/cache contract: %s", body)
	}
	for _, payload := range []string{
		`null`, `{}`, `{"version":"0"}`, `{"terminal_font_size":13}`,
		`{"terminal_font_size":13,"version":"0"}`,
		`{"terminal_font_family":null,"terminal_font_size":13,"version":"0"}`,
		`{"terminal_font_family":true,"terminal_font_size":13,"version":"0"}`,
		`{"terminal_font_family":"arbitrary-font","terminal_font_size":13,"version":"0"}`,
		`{"terminal_font_family":"hack","terminal_font_size":null,"version":"0"}`,
		`{"terminal_font_family":"hack","terminal_font_size":13,"version":null}`,
		`{"terminal_font_family":"hack","terminal_font_size":9,"version":"0"}`,
		`{"terminal_font_family":"hack","terminal_font_size":33,"version":"0"}`,
		`{"terminal_font_family":"hack","terminal_font_size":13.5,"version":"0"}`,
		`{"terminal_font_family":"hack","terminal_font_size":"13","version":"0"}`,
		`{"terminal_font_family":"hack","terminal_font_size":13,"version":"-1"}`,
		`{"terminal_font_family":"hack","terminal_font_size":13,"version":"0","user_id":"` + strconv.FormatInt(int64(other.ID), 10) + `"}`,
		`{"terminal_font_family":"hack","terminal_font_size":13,"version":"0"} {}`,
		strings.Repeat(" ", 1024) + `{}`,
	} {
		_, data := f.request(t, "PUT", path, []byte(payload), cookie, f.server.URL, 400)
		if !strings.Contains(string(data), `"code":"invalid_preferences"`) {
			t.Fatal("invalid preferences lack stable code")
		}
	}
	f.request(t, "PUT", path, []byte(`{"terminal_font_family":"hack","terminal_font_size":16,"version":"0"}`), cookie, "https://untrusted.example", 403)
	_, body = f.request(t, "PUT", path, []byte(`{"terminal_font_family":"hack","terminal_font_size":16,"version":"0"}`), cookie, f.server.URL, 200)
	var saved auth.Preferences
	if err := json.Unmarshal(body, &saved); err != nil || saved.TerminalFontFamily != "hack" || saved.TerminalFontSize != 16 || saved.Version != 1 {
		t.Fatalf("save preferences: %s: %v", body, err)
	}
	_, body = f.request(t, "PUT", path, []byte(`{"terminal_font_family":"hack","terminal_font_size":18,"version":"0"}`), cookie, f.server.URL, 409)
	if !strings.Contains(string(body), `"code":"preferences_changed"`) {
		t.Fatal("conflict lacks stable code")
	}
	_, body = f.request(t, "GET", path, nil, otherCookie, "", 200)
	if string(body) != `{"terminal_font_family":"hack","terminal_font_size":13,"version":"0"}` {
		t.Fatal("administrator read another user's preferences", string(body))
	}
	reloadedCookie := f.login(t, user.Username, password, 200)
	_, body = f.request(t, "GET", path, nil, reloadedCookie, "", 200)
	if string(body) != `{"terminal_font_family":"hack","terminal_font_size":16,"version":"1"}` {
		t.Fatal("preferences did not survive new login", string(body))
	}
	if _, err := f.db.Exec("UPDATE users SET enabled=false WHERE id=$1", user.ID); err != nil {
		t.Fatal(err)
	}
	f.request(t, "GET", path, nil, cookie, "", 401)
	f.request(t, "PUT", path, []byte(`{"terminal_font_family":"hack","terminal_font_size":18,"version":"1"}`), reloadedCookie, f.server.URL, 401)
}

func TestAccountPreferencesRejectDevelopmentIdentity(t *testing.T) {
	router := gin.New()
	server := &Server{authDisabled: true}
	server.registerPreferenceRoutes(router.Group("/api"))
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(method, "/api/account/preferences", nil))
		if response.Code != http.StatusForbidden {
			t.Fatalf("development identity %s status=%d", method, response.Code)
		}
	}
}
