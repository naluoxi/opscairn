package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
)

func TestAIInputsHTTPAdmissionReplayCancelAndStop(t *testing.T) {
	f := newAIBackgroundTransportFixture(t)
	f.detachAfterPartial(t)
	turn := f.waitTurn(t, "running", true)
	path := fmt.Sprintf("/api/ai/conversations/%d/inputs", f.conversation)
	request := func(method, suffix string, raw []byte, token, origin string, want int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, f.server.URL+path+suffix, bytes.NewReader(raw))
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
		client := &http.Client{Timeout: 5 * time.Second}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != want {
			t.Fatalf("%s %s: status=%d body=%s err=%v", method, suffix, response.StatusCode, body, err)
		}
		if response.StatusCode < 300 && response.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatal("input response is cacheable")
		}
		return body
	}
	request("GET", "", nil, "", "", 401)
	input := aichat.MessageInput{
		RequestID: "d1240000-0000-4000-8000-000000000001", TargetTurnID: turn.ID, Mode: "steer",
		Content: "Only describe the authorized assets.",
		References: []aichat.WorkspaceReference{{
			Kind: "terminal_excerpt", Source: &aichat.WorkspaceResource{Kind: "host", ID: f.host, Name: "transport-host"},
			Text: "fixture excerpt\n",
		}},
	}
	encoded, _ := json.Marshal(input)
	request("POST", "", encoded, f.token, "https://untrusted.example", 403)
	for _, invalid := range [][]byte{
		[]byte(`null`), []byte(`{}`), []byte(`{"source":"user"}`),
		append(append([]byte{}, encoded...), []byte(` {}`)...),
		[]byte(strings.TrimSuffix(string(encoded), "}") + `,"user_id":"1"}`),
		[]byte("{\"content\":\"\xff\"}"),
	} {
		request("POST", "", invalid, f.token, f.server.URL, 400)
	}
	forbidden := input
	forbidden.References = []aichat.WorkspaceReference{{
		Kind: "target", Target: &aichat.WorkspaceResource{Kind: "host", ID: 1, Name: "Unavailable"},
	}}
	unavailable, _ := json.Marshal(forbidden)
	request("POST", "", unavailable, f.token, f.server.URL, 403)
	var saved, replay aichat.UserMessage
	if err := json.Unmarshal(request("POST", "", encoded, f.token, f.server.URL, 202), &saved); err != nil || saved.ID == 0 || saved.Status != "pending" {
		t.Fatalf("admission: %+v: %v", saved, err)
	}
	if saved.Content != input.Content || !reflect.DeepEqual(saved.References, input.References) {
		t.Fatalf("receipt did not preserve the separate body and references: %+v", saved)
	}
	if err := json.Unmarshal(request("POST", "", encoded, f.token, f.server.URL, 202), &replay); err != nil || replay.ID != saved.ID {
		t.Fatalf("replay duplicated input: %+v: %v", replay, err)
	}
	changed := input
	changed.Content = "Different request under the same key"
	raw, _ := json.Marshal(changed)
	if body := request("POST", "", raw, f.token, f.server.URL, 409); !bytes.Contains(body, []byte(`"code":"input_conflict"`)) {
		t.Fatal("missing precise conflict code", string(body))
	}
	request("DELETE", "/"+fmt.Sprint(saved.ID), nil, f.token, f.server.URL, 204)
	if err := json.Unmarshal(request("POST", "", encoded, f.token, f.server.URL, 202), &replay); err != nil || replay.ID != saved.ID || replay.Status != "cancelled" {
		t.Fatalf("replay revived cancelled input: %+v: %v", replay, err)
	}
	for i, mode := range []string{"steer", "queue"} {
		input.RequestID = fmt.Sprintf("d1240000-0000-4000-8000-%012d", i+2)
		input.Mode = mode
		raw, _ := json.Marshal(input)
		request("POST", "", raw, f.token, f.server.URL, 202)
	}
	f.request(t, "POST", "/stop")
	f.waitTurn(t, "cancelled", true)
	var messages []aichat.UserMessage
	if err := json.Unmarshal(request("GET", "", nil, f.token, "", 200), &messages); err != nil || len(messages) != 3 {
		t.Fatalf("message history: %+v: %v", messages, err)
	}
	for _, message := range messages {
		if message.Status != "cancelled" || message.AppliedTurnID != 0 || !reflect.DeepEqual(message.References, input.References) {
			t.Fatalf("Stop advanced pending input: %+v", message)
		}
	}
	input.RequestID = "d1240000-0000-4000-8000-000000000004"
	raw, _ = json.Marshal(input)
	if body := request("POST", "", raw, f.token, f.server.URL, 409); !bytes.Contains(body, []byte(`"code":"input_target_finished"`)) {
		t.Fatal("missing ended-target code", string(body))
	}
	if f.requests.Load() != 2 {
		t.Fatal("Stop launched another provider request", f.requests.Load())
	}
}
