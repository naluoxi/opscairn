package aichat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

// No Panel login or enabled model. Keep the production HTTP client, including
// its redirect policy, with only DNS and the upstream socket routed locally.
func newPublicWebFixture(t *testing.T, upstream http.HandlerFunc) *backgroundFixture {
	t.Helper()
	ctx := t.Context()
	f := newBackgroundFixture(t)
	admin, _, err := f.audit.CreateUserWithRole(ctx, "web-fixture", "admin")
	if err != nil {
		t.Fatal(err)
	}
	settings := systemsettings.New(f.db, f.audit).WithVault(f.service.vault)
	f.service.WithApprovalReview(settings).WithWebSearch()
	if f.service.WebAvailable(ctx) {
		t.Fatal("advertised unconfigured provider")
	}
	fixture, version := "local-fixture-only", idgen.Long(0)
	if _, err := settings.SaveWebSearch(ctx, admin, systemsettings.WebSearchInput{Version: &version, MaxResults: 3, APIKey: &fixture}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE sessions SET revoked_at=now();
    UPDATE ai_models SET enabled=false;
    UPDATE hosts SET name='DSM',address='managed.example.org'`); err != nil {
		t.Fatal(err)
	}
	if !f.service.WebAvailable(ctx) {
		t.Fatal("configured provider missing despite no dependency on an AI model")
	}

	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	f.service.web.lookup = syntheticWebDNS
	f.service.web.client.Transport = webTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Scheme+"://"+r.URL.Host != tavilyOrigin || r.Header.Get("Authorization") != "Bearer "+fixture ||
			r.Header.Get("Cookie") != "" || r.URL.RawQuery != "" || r.URL.Path != "/search" && r.URL.Path != "/extract" {
			t.Error("unexpected provider request")
			return nil, errors.New("unexpected request")
		}
		local := r.Clone(r.Context())
		local.URL.Scheme, local.URL.Host = target.Scheme, target.Host
		local.Host = target.Host
		return server.Client().Transport.RoundTrip(local)
	})
	return f
}

func webCall(name, input string) aitools.Call {
	field := "query"
	if name == aitools.WebFetchTool {
		field = "url"
	}
	args, _ := json.Marshal(map[string]string{field: input})
	return aitools.Call{ID: "101", Name: name, Arguments: args}
}

func emptyWebHistory(context.Context) ([]json.RawMessage, error) { return nil, nil }

func TestPublicWebGrantSearchAndFetch(t *testing.T) {
	const page = "https://go.dev/ref/spec"
	const private = "personal workspace history"
	ctx := t.Context()
	var requests atomic.Int32
	f := newPublicWebFixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		raw, err := io.ReadAll(r.Body)
		var payload map[string]any
		if err != nil || json.Unmarshal(raw, &payload) != nil || bytes.Contains(raw, []byte(private)) || bytes.Contains(raw, []byte("local-fixture-only")) {
			t.Error("sensitive or invalid provider payload")
		}
		if r.URL.Path == "/search" {
			if len(payload) != 7 || payload["query"] != publicSiteQuery || payload["max_results"] != float64(3) {
				t.Error("search rewritten or augmented")
			}
			fmt.Fprint(w, `{"results":[{"title":"Go","url":"https://go.dev/ref/spec","content":"Public text"},{"title":"Duplicate","url":"https://go.dev/ref/spec","content":"Duplicate"},{"title":"Private","url":"http://localhost","content":"Private"}],"usage":{"credits":1}}`)
			return
		}
		if payload["urls"] != page || len(payload) != 5 {
			t.Error("URL fragment or private metadata sent to Extract")
		}
		fmt.Fprint(w, `{"results":[{"title":"Go","url":"https://go.dev/ref/spec","raw_content":"Public content"}],"usage":{"credits":0}}`)
	})
	var historyBytes json.RawMessage
	history := func(context.Context) ([]json.RawMessage, error) {
		historyBytes = json.RawMessage(`{"name":"DSM","content":"` + private + `"}`)
		return []json.RawMessage{historyBytes}, nil
	}
	out, err := f.service.ExecutePublicWeb(ctx, f.actor, webCall(aitools.WebSearchTool, publicSiteQuery), history, context.Context.Err)
	var result webResult
	if err != nil || out.Failed || json.Unmarshal(out.Data, &result) != nil || len(result.Results) != 1 || result.Results[0].URL != page || result.Results[0].ID == "" ||
		result.Credits == nil || *result.Credits != 1 {
		t.Fatalf("invalid search result: %v", err)
	}
	if !bytes.Equal(historyBytes, make([]byte, len(historyBytes))) {
		t.Fatal("disclosure history retained")
	}
	fetch := webCall(aitools.WebFetchTool, page+"#Packages")
	fetch.ID = "102"
	out, err = f.service.ExecutePublicWeb(ctx, f.actor, fetch, history, context.Context.Err)
	var extracted webFetchResult
	if err != nil || json.Unmarshal(out.Data, &extracted) != nil || extracted.Content != "Public content" || extracted.Source.URL != page+"#Packages" ||
		extracted.Source.ID == "" || extracted.Source.ID == result.Results[0].ID || extracted.Credits == nil || *extracted.Credits != 0 {
		t.Fatalf("incorrect fetch result or source ID: %v", err)
	}
	var hasTurns bool
	if err := f.db.QueryRow("SELECT EXISTS(SELECT FROM ai_turns) OR EXISTS(SELECT FROM ai_tool_calls)").Scan(&hasTurns); err != nil || hasTurns || f.calls.Load() != 0 || requests.Load() != 2 {
		t.Fatalf("external web path created chat state or misrouted requests: %v", err)
	}
}

func TestPublicWebGrantDisclosure(t *testing.T) {
	f := newPublicWebFixture(t, func(w http.ResponseWriter, r *http.Request) { t.Error("private data reached upstream") })
	ctx := t.Context()
	dnsCalls := 0
	f.service.web.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		dnsCalls++
		return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("127.0.0.1")}, nil
	}
	history := func(context.Context) ([]json.RawMessage, error) {
		return []json.RawMessage{
			json.RawMessage(`{"assets":[{"id":"12345678901234567","name":"prod-nas"}]}`),
			json.RawMessage(`{"nested":{"database_name":"hidden-schema","output":"disclosed private fixture\nother"}}`),
		}, nil
	}
	for _, tc := range []struct{ name, argument, category string }{
		{aitools.WebSearchTool, "site:github.com/RROrg/rr /etc/passwd", "local_path"},
		{aitools.WebSearchTool, "site:github.com/RROrg/rr token=private-value", "credential"},
		{aitools.WebSearchTool, "site:github.com/RROrg/rr 10.1.2.3", "non_public_address"},
		{aitools.WebSearchTool, "site:github.com/RROrg/../private", "invalid_site"},
		{aitools.WebSearchTool, "site:managed.example.org/docs", "protected_context"},
		{aitools.WebSearchTool, "site:github.com/RROrg/12345678901234567", "protected_context"},
		{aitools.WebSearchTool, "PROD-NAS 2025", "protected_context"},
		{aitools.WebSearchTool, "disclosed+private+fixture", "protected_context"},
		{aitools.WebFetchTool, "https://managed.example.org/", "protected_context"},
		{aitools.WebFetchTool, "https://docs.example.org/%68idden-schema", "protected_context"},
		{aitools.WebFetchTool, "https://docs.example.org/?X-Amz-Signature=private-value", "credential"},
	} {
		out, err := f.service.ExecutePublicWeb(ctx, f.actor, webCall(tc.name, tc.argument), history, context.Context.Err)
		code, message, reason := PublicWebError(err)
		if len(out.Data) != 0 || code != "public_input_required" || reason != "web_disclosure_rejected" || PublicWebErrorCategory(err) != tc.category ||
			message == "" || strings.Contains(message, tc.argument) || !bytes.Contains(safeToolError(err).Data, []byte(tc.category)) {
			t.Errorf("incorrect shared rejection for %s: %s, %s, %s", tc.name, code, reason, PublicWebErrorCategory(err))
		}
	}
	if dnsCalls != 0 {
		t.Fatal("rejected URL reached DNS")
	}
	_, err := f.service.ExecutePublicWeb(ctx, f.actor, webCall(aitools.WebFetchTool, "https://docs.example.org/"), history, context.Context.Err)
	if _, _, reason := PublicWebError(err); reason != "web_non_public_address" || dnsCalls != 1 {
		t.Fatal("private DNS answer allowed")
	}

	call := webCall(aitools.WebSearchTool, "public query")
	for _, bad := range []aitools.Call{
		{ID: "1", Name: "asset_execute_shell", Arguments: call.Arguments},
		{Name: call.Name, Arguments: call.Arguments},
		{ID: "1", Name: call.Name, SessionToken: "forbidden", Arguments: call.Arguments},
		{ID: "1", Name: call.Name, Arguments: json.RawMessage(`{"query":"public","reason":"forbidden"}`)},
	} {
		if _, err := f.service.ExecutePublicWeb(ctx, f.actor, bad, history, context.Context.Err); !errors.Is(err, aitools.ErrInvalid) {
			t.Errorf("malformed input accepted: %v", err)
		}
	}
	for _, failed := range []bool{true, false} {
		malformed := json.RawMessage("{")
		_, err = f.service.ExecutePublicWeb(ctx, f.actor, call, func(context.Context) ([]json.RawMessage, error) {
			if failed {
				return []json.RawMessage{malformed}, errors.New("private storage failure")
			}
			return []json.RawMessage{malformed}, nil
		}, context.Context.Err)
		if err == nil || strings.Contains(err.Error(), "private storage") || malformed[0] != 0 {
			t.Fatal("history failure did not fail closed or retained plaintext")
		}
	}
}

func TestPublicWebGrantRevocation(t *testing.T) {
	var revoked atomic.Bool
	var requests atomic.Int32
	f := newPublicWebFixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		revoked.Store(true)
		fmt.Fprint(w, `{"results":[{"title":"Go","url":"https://go.dev/ref/spec","content":"must not be delivered"}]}`)
	})
	ctx := t.Context()
	check := func(context.Context) error {
		if revoked.Load() {
			return errors.New("private denial detail")
		}
		return nil
	}
	search := webCall(aitools.WebSearchTool, "public papers")
	fetch := webCall(aitools.WebFetchTool, "https://go.dev/ref/spec")
	assertDenied := func(call aitools.Call, history func(context.Context) ([]json.RawMessage, error)) {
		t.Helper()
		out, err := f.service.ExecutePublicWeb(ctx, f.actor, call, history, check)
		if !errors.Is(err, aitools.ErrContextRevoked) || len(out.Data) > 0 {
			t.Fatal("request or delivery after revocation")
		}
	}
	assertDenied(search, nil)
	revoked.Store(true)
	assertDenied(search, func(context.Context) ([]json.RawMessage, error) {
		t.Fatal("read history despite revocation")
		return nil, nil
	})
	revoked.Store(false)
	assertDenied(search, func(context.Context) ([]json.RawMessage, error) { revoked.Store(true); return nil, nil })
	revoked.Store(false)
	f.service.web.lookup = func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		revoked.Store(true)
		return syntheticWebDNS(ctx, network, host)
	}
	assertDenied(fetch, emptyWebHistory)
	if requests.Load() != 0 {
		t.Fatal("revocation before sending ignored")
	}
	revoked.Store(false)
	assertDenied(search, emptyWebHistory)
	if requests.Load() != 1 {
		t.Fatal("missing upstream request")
	}
	revoked.Store(false)
	if _, err := f.db.Exec("UPDATE users SET enabled=false WHERE id=$1", f.actor.ID); err != nil {
		t.Fatal(err)
	}
	assertDenied(search, emptyWebHistory)
	if requests.Load() != 1 {
		t.Fatal("disabled user sent a request")
	}
}

func TestPublicWebProviderErrors(t *testing.T) {
	var requests atomic.Int32
	f := newPublicWebFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) > 1 {
			fmt.Fprint(w, `{"results":[{"title":"Go","url":"https://go.dev/","content":"local-fixture-\u006fnly"}]}`)
			return
		}
		w.Header().Set("Location", "https://example.com/")
		w.WriteHeader(http.StatusTemporaryRedirect)
		fmt.Fprint(w, `{"error":"private provider details"}`)
	})
	_, err := f.service.ExecutePublicWeb(t.Context(), f.actor, webCall(aitools.WebSearchTool, "public news"), emptyWebHistory, context.Context.Err)
	code, message, reason := PublicWebError(err)
	if requests.Load() != 1 || code != "web_provider_failed" || strings.Contains(message, "private") || reason != "" || !errors.Is(err, errWebProvider) {
		t.Fatal("unsafe provider error or redirect followed")
	}
	if out, err := f.service.ExecutePublicWeb(t.Context(), f.actor, webCall(aitools.WebSearchTool, "public news"), emptyWebHistory, context.Context.Err); !errors.Is(err, errWebProvider) || len(out.Data) != 0 {
		t.Fatal("credential echo included in result")
	}
	if c, m, r := PublicWebError(errors.New("private storage error")); c != "" || m != "" || r != "" {
		t.Fatal("unknown error leaked")
	}
}
