package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
)

func TestAIFileUndoHTTPBoundaries(t *testing.T) {
	app := newExecutionApp(t, false)
	var conversation aichat.Conversation
	if err := json.Unmarshal(app.request(t, "POST", "/api/ai/conversations", map[string]any{"model_id": app.model}, 201), &conversation); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("/api/ai/conversations/%d/execution/file-undos", conversation.ID)
	requestID := "575c7d33-f459-4500-9ccc-3a94a1b81783"
	valid := fmt.Sprintf(`{"source_operation_id":"123","request_id":%q}`, requestID)
	check := func(method, path, body, token, origin string, expected int) {
		t.Helper()
		req, err := http.NewRequest(method, app.server.URL+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != expected {
			t.Fatalf("%s %s: status=%d body=%s err=%v", method, path, response.StatusCode, data, err)
		}
		if response.Header.Get("Cache-Control") != "private, no-store" && expected != 401 {
			t.Fatal("undo response must not be cached")
		}
	}
	check("POST", base, valid, "", "", 401)
	check("GET", base+"/123", "", "", "", 401)
	check("GET", base+"/by-request/"+requestID, "", "", "", 401)
	check("POST", base, valid, app.token, "https://foreign.example", 403)
	for _, body := range []string{
		`{}`,
		`{"source_operation_id":"123"}`,
		`{"source_operation_id":"0","request_id":"key"}`,
		`{"source_operation_id":"-1","request_id":"key"}`,
		`{"source_operation_id":"123","request_id":""}`,
		valid + `{}`,
		fmt.Sprintf(`{"source_operation_id":"123","request_id":%q,"before":"client supplied"}`, requestID),
		fmt.Sprintf(`{"source_operation_id":"123","request_id":%q,"after":"client supplied"}`, requestID),
		fmt.Sprintf(`{"source_operation_id":"123","request_id":%q,"path":"/another-file"}`, requestID),
	} {
		check("POST", base, body, app.token, "", 400)
	}
	check("GET", base+"/by-request/"+requestID, "", app.token, "", 404)
	check("GET", base+"/123", "", app.token, "", 404)
	check("POST", base, valid, app.token, "", 404)

	other, password, err := app.fixture.auth.CreateUser(context.Background(), "undo-other-user")
	if err != nil {
		t.Fatal(err)
	}
	_, otherToken, err := app.fixture.auth.Authenticate(context.Background(), other.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	check("POST", base, valid, otherToken, "", 404)
	check("GET", base+"/123", "", otherToken, "", 404)
	check("GET", base+"/by-request/"+requestID, "", otherToken, "", 404)
}
