package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
)

func appearanceHTTPSettings() map[string]any {
	return map[string]any{
		"version": "0", "page_mask_opacity": 80, "workspace_mask_opacity": 80, "terminal_mask_opacity": 80,
		"page_text_opacity": 100, "workspace_text_opacity": 100, "terminal_text_opacity": 100,
		"primary_color": "",
		"media":         map[string]string{"avatar": "keep", "page": "keep", "workspace": "keep", "terminal": "keep"},
	}
}

type appearanceUnreadBody struct{ reads int }

func (body *appearanceUnreadBody) Read([]byte) (int, error) {
	body.reads++
	return 0, io.EOF
}

func TestAccountAppearanceUploadQueueDoesNotReadBody(t *testing.T) {
	f := newSelfPasswordFixture(t)
	user, password, err := f.auth.CreateUser(t.Context(), "appearance-queued")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, user.Username, password, 200)
	appearanceUploadSlots <- struct{}{}
	appearanceUploadSlots <- struct{}{}
	defer func() {
		<-appearanceUploadSlots
		<-appearanceUploadSlots
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	body := &appearanceUnreadBody{}
	req := httptest.NewRequest("PUT", f.server.URL+"/api/account/appearance", body).WithContext(ctx)
	req.Header.Set("Origin", f.server.URL)
	req.Header.Set("Content-Type", "multipart/form-data; boundary=unused")
	req.AddCookie(cookie)
	response := httptest.NewRecorder()
	f.server.Config.Handler.ServeHTTP(response, req)
	if body.reads != 0 || (response.Code != 503 && response.Code != 401) {
		t.Fatalf("queued request read body=%d status=%d", body.reads, response.Code)
	}
}

func appearanceHTTPPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 90, G: 150, B: 200, A: 255})
		}
	}
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func appearanceHTTPLargePNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	colors := []color.NRGBA{{R: 232, G: 24, B: 24, A: 255}, {R: 24, G: 232, B: 24, A: 255}, {R: 24, G: 24, B: 232, A: 255}, {R: 232, G: 232, B: 24, A: 255}}
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			rectangle := image.Rect(x*width/2, y*height/2, (x+1)*width/2, (y+1)*height/2)
			draw.Draw(img, rectangle, image.NewUniform(colors[y*2+x]), image.Point{}, draw.Src)
		}
	}
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestAccountAppearanceHTTPCombinedLargeImages(t *testing.T) {
	f := newSelfPasswordFixture(t)
	// Image normalization is CPU-heavy under -race on shared runners. This
	// case checks upload limits and normalized output, not response latency.
	f.server.Client().Timeout = 2 * time.Minute
	user, password, err := f.auth.CreateUser(t.Context(), "appearance-large-images")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, user.Username, password, 200)
	settings := appearanceHTTPSettings()
	for _, slot := range []string{"workspace", "terminal"} {
		settings["media"].(map[string]string)[slot] = "replace"
	}
	encoded, _ := json.Marshal(settings)
	small := appearanceHTTPPNG(t)
	data, contentType := appearanceHTTPForm(t, encoded, map[string][]byte{"workspace": small, "terminal": small}, "")
	body, _ := appearanceHTTPRequest(t, f, "PUT", "/api/account/appearance", data, contentType, cookie, "", f.server.URL, 200)
	var before auth.Appearance
	if err := json.Unmarshal(body, &before); err != nil {
		t.Fatal(err)
	}
	avatar, page := appearanceHTTPLargePNG(t, 1024, 640), appearanceHTTPLargePNG(t, 3000, 2000)
	if len(avatar)+len(page) <= 128*1024 {
		t.Fatal("combined fixture does not cross the old JSON body limit")
	}
	settings = appearanceHTTPSettings()
	settings["version"] = "1"
	settings["primary_color"] = "#ABCDEF"
	settings["media"].(map[string]string)["avatar"], settings["media"].(map[string]string)["page"] = "replace", "replace"
	encoded, _ = json.Marshal(settings)
	data, contentType = appearanceHTTPForm(t, encoded, map[string][]byte{"avatar": avatar, "page": page}, "")
	body, _ = appearanceHTTPRequest(t, f, "PUT", "/api/account/appearance", data, contentType, cookie, "", f.server.URL, 200)
	var saved auth.Appearance
	if err := json.Unmarshal(body, &saved); err != nil || saved.PrimaryColor != "#abcdef" || saved.Version != 2 || saved.Media["avatar"].Width != 512 || saved.Media["avatar"].Height != 320 || saved.Media["page"].Width*saved.Media["page"].Height > 4_000_000 {
		t.Fatalf("combined normalization: %+v: %v", saved, err)
	}
	for _, slot := range []string{"workspace", "terminal"} {
		if saved.Media[slot].ID != before.Media[slot].ID {
			t.Fatalf("combined replacement changed the kept %s image", slot)
		}
	}
}

func appearanceHTTPForm(t *testing.T, settings []byte, files map[string][]byte, duplicate string) ([]byte, string) {
	t.Helper()
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	part, err := writer.CreateFormField("settings")
	if err != nil {
		t.Fatal(err)
	}
	part.Write(settings)
	for slot, data := range files {
		part, err := writer.CreateFormFile(slot, "ignored-name.png")
		if err != nil {
			t.Fatal(err)
		}
		part.Write(data)
	}
	if duplicate != "" {
		if duplicate == "settings" {
			part, _ = writer.CreateFormField(duplicate)
			part.Write(settings)
		} else {
			part, _ = writer.CreateFormFile(duplicate, "duplicate.png")
			part.Write([]byte("duplicate"))
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes(), writer.FormDataContentType()
}

func appearanceHTTPRequest(t *testing.T, f *selfPasswordFixture, method, path string, data []byte, contentType string, cookie *http.Cookie, etag, origin string, expected int) ([]byte, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, f.server.URL+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	response, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != expected {
		t.Fatalf("%s %s status=%d want=%d: %s", method, path, response.StatusCode, expected, body)
	}
	return body, response.Header
}

func checkPrivateWallpaperCache(t *testing.T, f *selfPasswordFixture, path string, cookie *http.Cookie) string {
	t.Helper()
	image, headers := appearanceHTTPRequest(t, f, "GET", path, nil, "", cookie, "", "", 200)
	etag := headers.Get("ETag")
	if len(image) == 0 || etag == "" || headers.Get("Cache-Control") != "private, no-cache" || headers.Get("Vary") != "Cookie" {
		t.Fatal("private wallpaper requires a session-scoped validator")
	}
	body, headers := appearanceHTTPRequest(t, f, "GET", path, nil, "", cookie, etag, "", 304)
	if len(body) != 0 || headers.Get("ETag") != etag || headers.Get("Cache-Control") != "private, no-cache" || headers.Get("Vary") != "Cookie" {
		t.Fatal("conditional response must preserve the validator and cache policy without sending image data")
	}
	if err := f.auth.RevokeSession(t.Context(), cookie.Value); err != nil {
		t.Fatal(err)
	}
	appearanceHTTPRequest(t, f, "GET", path, nil, "", cookie, etag, "", 401)
	t.Log("private image: 200 initially, 304 without body when authorized, 401 after session revocation")
	return etag
}

func TestAccountAppearanceHTTPMediaAuthorizationAndCache(t *testing.T) {
	f := newSelfPasswordFixture(t)
	ctx := t.Context()
	owner, password, err := f.auth.CreateUser(ctx, "appearance-owner")
	if err != nil {
		t.Fatal(err)
	}
	admin, adminPassword, err := f.auth.CreateUserWithRole(ctx, "appearance-administrator", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, owner.Username, password, 200)
	adminCookie := f.login(t, admin.Username, adminPassword, 200)
	const path = "/api/account/appearance"
	appearanceHTTPRequest(t, f, "GET", path, nil, "", nil, "", "", 401)
	body, metadata := appearanceHTTPRequest(t, f, "GET", path, nil, "", cookie, "", "", 200)
	if metadata.Get("Cache-Control") != "private, no-store" {
		t.Fatal("the current wallpaper selection must not be cached")
	}
	var initial auth.Appearance
	if err := json.Unmarshal(body, &initial); err != nil || initial.Version != 0 || initial.PageMaskOpacity != 80 ||
		initial.TerminalTextOpacity != 100 || len(initial.Media) != 7 || initial.Mobile != initial.AppearanceOpacities {
		t.Fatalf("unexpected defaults: %s: %v", body, err)
	}
	settings := appearanceHTTPSettings()
	settings["media"].(map[string]string)["avatar"] = "replace"
	settings["media"].(map[string]string)["page"] = "replace"
	encoded, _ := json.Marshal(settings)
	picture := appearanceHTTPPNG(t)
	data, contentType := appearanceHTTPForm(t, encoded, map[string][]byte{"avatar": picture, "page": picture}, "")
	appearanceHTTPRequest(t, f, "PUT", path, data, contentType, cookie, "", "https://untrusted.example", 403)
	body, _ = appearanceHTTPRequest(t, f, "PUT", path, data, contentType, cookie, "", f.server.URL, 200)
	var saved auth.Appearance
	if err := json.Unmarshal(body, &saved); err != nil || saved.Version != 1 || saved.Media["avatar"] == nil || saved.Media["page"] == nil {
		t.Fatalf("save: %s: %v", body, err)
	}
	wallpaper := saved.Media["page"].URL
	wallpaperETag := checkPrivateWallpaperCache(t, f, wallpaper, cookie)
	appearanceHTTPRequest(t, f, "GET", wallpaper, nil, "", adminCookie, wallpaperETag, "", 404)
	appearanceHTTPRequest(t, f, "GET", wallpaper, nil, "", nil, wallpaperETag, "", 401)
	cookie = f.login(t, owner.Username, password, 200)
	url := saved.Media["avatar"].URL
	imageData, headers := appearanceHTTPRequest(t, f, "GET", url, nil, "", cookie, "", "", 200)
	if headers.Get("Cache-Control") != "private, no-cache" || headers.Get("X-Content-Type-Options") != "nosniff" || headers.Get("Content-Type") != "image/png" || len(imageData) != saved.Media["avatar"].SizeBytes {
		t.Fatal("private image content/cache contract changed")
	}
	if _, err := png.Decode(bytes.NewReader(imageData)); err != nil {
		t.Fatal("served avatar is not a complete PNG", err)
	}
	etag := headers.Get("ETag")
	if etag == "" {
		t.Fatal("missing image ETag")
	}
	appearanceHTTPRequest(t, f, "GET", url, nil, "", cookie, etag, "", 304)
	appearanceHTTPRequest(t, f, "GET", url, nil, "", cookie, "W/"+etag, "", 304)
	appearanceHTTPRequest(t, f, "GET", url, nil, "", adminCookie, etag, "", 404)
	appearanceHTTPRequest(t, f, "GET", url, nil, "", nil, etag, "", 401)
	appearanceHTTPRequest(t, f, "PUT", path, data, contentType, cookie, "", f.server.URL, 409)
	settings = appearanceHTTPSettings()
	settings["version"] = "1"
	settings["media"].(map[string]string)["avatar"] = "remove"
	settings["media"].(map[string]string)["page"] = "remove"
	encoded, _ = json.Marshal(settings)
	data, contentType = appearanceHTTPForm(t, encoded, nil, "")
	appearanceHTTPRequest(t, f, "PUT", path, data, contentType, cookie, "", f.server.URL, 200)
	appearanceHTTPRequest(t, f, "GET", url, nil, "", cookie, etag, "", 404)
	_, missing := appearanceHTTPRequest(t, f, "GET", wallpaper, nil, "", cookie, wallpaperETag, "", 404)
	if missing.Get("Cache-Control") != "private, no-store" {
		t.Fatal("missing wallpaper must not be cached")
	}
	if _, err := f.db.Exec("UPDATE users SET enabled=false WHERE id=$1", owner.ID); err != nil {
		t.Fatal(err)
	}
	appearanceHTTPRequest(t, f, "GET", path, nil, "", cookie, "", "", 401)
	appearanceHTTPRequest(t, f, "GET", url, nil, "", cookie, etag, "", 401)
}

func TestAccountAppearanceHTTPPageMaskLimit(t *testing.T) {
	f := newSelfPasswordFixture(t)
	user, password, err := f.auth.CreateUser(t.Context(), "appearance-page-mask")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, user.Username, password, 200)
	const path = "/api/account/appearance"
	settings := appearanceHTTPSettings()
	mobile := auth.AppearanceOpacities{
		PageMaskOpacity: 80, WorkspaceMaskOpacity: 100, TerminalMaskOpacity: 100,
		PageTextOpacity: 100, WorkspaceTextOpacity: 100, TerminalTextOpacity: 100,
	}
	settings["mobile"] = &mobile
	for _, slot := range []string{"mobile_page", "mobile_workspace", "mobile_terminal"} {
		settings["media"].(map[string]string)[slot] = "keep"
	}
	settings["workspace_mask_opacity"], settings["terminal_mask_opacity"] = 100, 100
	put := func(want int) []byte {
		t.Helper()
		encoded, err := json.Marshal(settings)
		if err != nil {
			t.Fatal(err)
		}
		data, contentType := appearanceHTTPForm(t, encoded, nil, "")
		body, _ := appearanceHTTPRequest(t, f, "PUT", path, data, contentType, cookie, "", f.server.URL, want)
		return body
	}
	settings["page_mask_opacity"] = 81
	put(400)
	settings["page_mask_opacity"] = 80
	mobile.PageMaskOpacity = 81
	put(400)
	mobile.PageMaskOpacity = 80
	body := put(200)
	var saved auth.Appearance
	if err := json.Unmarshal(body, &saved); err != nil || saved.Version != 1 || saved.PageMaskOpacity != 80 ||
		saved.WorkspaceMaskOpacity != 100 || saved.TerminalMaskOpacity != 100 || saved.PageTextOpacity != 100 ||
		saved.Mobile != mobile {
		t.Fatalf("unexpected appearance at the allowed boundary: %s: %v", body, err)
	}
}

func TestAccountAppearanceHTTPRejectsAmbiguousAndOversizedInput(t *testing.T) {
	f := newSelfPasswordFixture(t)
	user, password, err := f.auth.CreateUser(t.Context(), "appearance-validation")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, user.Username, password, 200)
	const path = "/api/account/appearance"
	base, _ := json.Marshal(appearanceHTTPSettings())
	for _, payload := range [][]byte{
		[]byte(`null`), []byte(`{}`), append(append([]byte(nil), base...), []byte(` {}`)...),
		[]byte(strings.Replace(string(base), `"version":"0"`, `"version":"0","unknown":true`, 1)),
		[]byte(strings.Replace(string(base), `"version":"0"`, `"version":"0","version":"1"`, 1)),
		[]byte(strings.Replace(string(base), `"avatar":"keep"`, `"avatar":"keep","avatar":"remove"`, 1)),
		[]byte(strings.Replace(string(base), `"page_mask_opacity":80`, `"page_mask_opacity":81`, 1)),
		[]byte(strings.Replace(string(base), `"page_text_opacity":100`, `"page_text_opacity":101`, 1)),
		[]byte(strings.Replace(string(base), `"page_text_opacity":100`, `"page_text_opacity":1.5`, 1)),
		[]byte(strings.Replace(string(base), `"page_text_opacity":100`, `"page_text_opacity":null`, 1)),
		[]byte(strings.Replace(string(base), `"primary_color":""`, `"primary_color":null`, 1)),
		[]byte(strings.Replace(string(base), `"primary_color":"",`, ``, 1)),
		[]byte(strings.Replace(string(base), `"primary_color":""`, `"primary_color":"url(https://example.invalid)"`, 1)),
		[]byte(strings.Replace(string(base), `"primary_color":""`, `"primary_color":"#abcdef00"`, 1)),
		[]byte(strings.Replace(string(base), `"version":"0"`, `"version":"0","mobile":null`, 1)),
		[]byte(strings.Replace(string(base), `"version":"0"`, `"version":"0","mobile":{"page_text_opacity":0}`, 1)),
		[]byte(strings.Replace(string(base), `"version":"0"`, `"version":"0","mobile":{"page_text_opacity":0,"page_text_opacity":100}`, 1)),
	} {
		data, contentType := appearanceHTTPForm(t, payload, nil, "")
		appearanceHTTPRequest(t, f, "PUT", path, data, contentType, cookie, "", f.server.URL, 400)
	}
	for _, entry := range []struct {
		settings  []byte
		files     map[string][]byte
		duplicate string
	}{
		{base, nil, "settings"}, {base, map[string][]byte{"unknown": {1}}, ""},
		{base, map[string][]byte{"avatar": appearanceHTTPPNG(t)}, ""},
		{base, map[string][]byte{"mobile_page": appearanceHTTPPNG(t)}, ""},
		{[]byte(strings.Replace(string(base), `"avatar":"keep"`, `"avatar":"replace"`, 1)), nil, ""},
		{[]byte(strings.Replace(string(base), `"avatar":"keep"`, `"avatar":"replace"`, 1)), map[string][]byte{"avatar": []byte("<svg/>")}, ""},
		{[]byte(strings.Replace(string(base), `"avatar":"keep"`, `"avatar":"replace"`, 1)), map[string][]byte{"avatar": appearanceHTTPPNG(t)}, "avatar"},
	} {
		data, contentType := appearanceHTTPForm(t, entry.settings, entry.files, entry.duplicate)
		appearanceHTTPRequest(t, f, "PUT", path, data, contentType, cookie, "", f.server.URL, 400)
	}
	oversized := make([]byte, auth.MaxAppearanceImageBytes+1)
	data, contentType := appearanceHTTPForm(t, base, map[string][]byte{"avatar": oversized}, "")
	appearanceHTTPRequest(t, f, "PUT", path, data, contentType, cookie, "", f.server.URL, 413)
	value, err := f.auth.Appearance(t.Context(), user)
	if err != nil || value.Version != 0 {
		t.Fatal("invalid input changed persisted appearance", err)
	}
}
