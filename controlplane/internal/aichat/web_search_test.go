package aichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

type webTransport func(*http.Request) (*http.Response, error)

func (f webTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const publicSiteQuery = "site:github.com/RROrg/rr SATA boot disk synoboot sata dom hide RR loader DSM satadom 静态 SATA 引导盘 隐藏"

func TestPublicWebInput(t *testing.T) {
	for _, dest := range []string{
		"file:///etc/passwd", "http://127.0.0.1/", "http://[::1]/", "https://host.internal/",
		"https://a.example.org:8443/", "https://me:password@example.org/", "https://example.org/?access_token=text",
		"https://example.org/?q=127.0.0.1", "https://example.org/?q=Bearer%20private", "https://example.org/%0Abad",
	} {
		if _, valid := publicWebURL(dest); valid {
			t.Errorf("unexpectedly accepted %s", dest)
		}
	}
	for _, dest := range []string{
		"https://GO.dev:443/ref/spec?edition=latest&sort=name#Types",
		"https://go.dev/ref/spec?sort=name&edition=latest#Types",
		"https://go.dev/ref/spec?edition=latest&sort=name#Functions",
		"https://go.dev/ref%2Fspec",
	} {
		if _, valid := publicWebURL(dest); !valid {
			t.Errorf("unexpectedly rejected %s", dest)
		}
	}
	for _, query := range []string{
		"linux 6.6.1.2 changelog", "Go HTTPS client", "See https://go.dev/ref/spec.", "C++ std::filesystem", "Go `http.Client` docs",
		publicSiteQuery, "site:github.com/torvalds/linux NVMe", "storage SITE:docs.docker.com/engine/",
		"site:learn.microsoft.com/en-us/windows/ Hyper-V", "site:go.dev/ref/spec OR site:github.com/golang/go",
		"site:https://github.com/RROrg/rr DSM", "文档　site:docs.example.org/中文/目录",
	} {
		if checkSearchText(query) != nil {
			t.Errorf("public query rejected: %s", query)
		}
	}
	for _, query := range []string{
		"10.0.0.1 changelog", "127.0.0.1 release notes", "server 6.6.1.2", "linux 6.6.1.2 changelog 10.0.0.2",
		"password=fixture-private", "Go at https://db.internal/server", "Go at https://example.org/?%74oken=fixture-private", "server ::1",
	} {
		if checkSearchText(query) == nil {
			t.Errorf("private query accepted: %s", query)
		}
	}
}

func TestSearchDisclosureCategories(t *testing.T) {
	for _, tt := range []struct{ query, category string }{
		{"site:db.internal/admin", "non_public_address"},
		{"site:localhost", "non_public_address"},
		{"site:192.168.1.100/admin", "non_public_address"},
		{"site:[::1]/admin", "non_public_address"},
		{"site:github.com/a/b site:db.internal/path", "non_public_address"},
		{"site:github.com/a/10.0.0.1", "non_public_address"},
		{"site:github.com/a/db%2Einternal", "non_public_address"},
		{"site:github.com/a/b 10.0.0.2", "non_public_address"},
		{"site:github.com/a/b https://db.internal/query", "non_public_address"},
		{"site:github.com/a/b /etc/passwd", "local_path"},
		{"site:github.com/a/b %2Fetc%2Fpasswd", "local_path"},
		{"site:github.com/a/b，/etc/passwd", "local_path"},
		{"website:github.com/a/b", "local_path"},
		{"site:github.com/a/b C:\\Users\\private", "local_path"},
		{"site:github.com/a/b token=fixture-private", "credential"},
		{"site:github.com/a/b?%74oken=fixture-private", "credential"},
		{"site:github.com/a/b?X-Amz-Signature=fixture-private", "credential"},
		{"site:github.com/a/b?lang=en,zh&sig=fixture-private", "credential"},
		{"site:github.com/a/b?source=%2Fetc%2Fpasswd", "local_path"},
		{"site:user:fixture-private@github.com/a/b", "credential"},
		{"site:", "invalid_site"},
		{"site:github.com:8443/a/b", "invalid_site"},
		{"site:/etc/passwd", "invalid_site"},
		{"site:github.com/a/%2e%2e/b", "invalid_site"},
		{"site:github.com/a/%2Fb", "invalid_site"},
		{"site:github.com/a/%255Cb", "invalid_site"},
		{"site:github.com/a/%xx", "invalid_site"},
		{"site:github.com/a/b?%2574oken=fixture-private", "invalid_site"},
	} {
		err := checkSearchText(tt.query)
		if !errors.Is(err, errWebRejected) {
			t.Errorf("%q: expected a disclosure rejection, got %v", tt.query, err)
			continue
		}
		out := safeToolError(fmt.Errorf("fixture-private: %w", err))
		var envelope struct{ Error map[string]string }
		if json.Unmarshal(out.Data, &envelope) != nil || !out.Failed || out.Stop ||
			envelope.Error["code"] != "public_input_required" || envelope.Error["reason_code"] != "web_disclosure_rejected" ||
			envelope.Error["category"] != tt.category || envelope.Error["message"] == "" || strings.Contains(string(out.Data), "fixture-private") {
			t.Errorf("%q: want %s without matched values, got %s", tt.query, tt.category, out.Data)
		}
	}
}

func TestTavilySearchProviderBoundary(t *testing.T) {
	ctx := t.Context()
	key := []byte("fixture-only")
	for _, status := range []int{200, 302, 429, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			client := &tavilyClient{client: &http.Client{Transport: webTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != tavilyOrigin+"/search" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer fixture-only" {
					t.Error("unexpected Tavily request")
				}
				body, _ := io.ReadAll(r.Body)
				var payload map[string]any
				if err := json.Unmarshal(body, &payload); err != nil || payload["max_results"] != float64(3) ||
					payload["search_depth"] != "basic" || payload["auto_parameters"] != false ||
					payload["include_usage"] != true || payload["include_raw_content"] != false || payload["query"] != "Go spec" {
					t.Error("unexpected request contract", err)
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(
					`{"results":[{"title":"Go spec","url":"https://go.dev/ref/spec#Types","content":"bounded excerpt","raw_content":"ignored"}],"usage":{"credits":0}}`))}, nil
			})}}
			result, err := client.search(ctx, key, "Go spec", 3, context.Context.Err)
			if status != 200 {
				if err != errWebProvider {
					t.Fatal("unexpected provider HTTP error", err)
				}
				return
			}
			if err != nil || len(result.Results) != 1 || result.Results[0].Excerpt != "bounded excerpt" || result.Credits == nil || *result.Credits != 0 {
				t.Fatal("invalid evidence or reported usage", err, result)
			}
		})
	}
}

func toolSearchFixture(names ...string) string {
	items := make([]map[string]any, 0, len(names))
	for i, query := range names {
		args, _ := json.Marshal(map[string]string{"query": query})
		items = append(items, map[string]any{"type": "function_call", "call_id": fmt.Sprintf("web-call-%d", i), "name": aitools.WebSearchTool,
			"arguments": string(args), "status": "completed"})
	}
	return fixtureSSE(map[string]any{"type": "response.completed", "response": map[string]any{"status": "completed", "output": items}})
}

func fixtureSSE(payload any) string {
	raw, _ := json.Marshal(payload)
	return "data: " + string(raw) + "\n\n"
}

func webCandidates(turn Turn) []WebSource {
	var all []WebSource
	for _, part := range turn.Segments {
		all = append(all, part.WebSources...)
	}
	return all
}

func TestWebSearchForwardsPublicRewrites(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := t.Context()
	const privateMemory = "Internal acceptance label mistywood582"
	memories := memory.New(f.db, f.service.ids, f.audit)
	f.service.WithMemory(memories)
	if _, err := memories.Save(ctx, f.actor, memory.SaveInput{Kind: "personal", Content: privateMemory}, memory.Source{Kind: "manual"}); err != nil {
		t.Fatal(err)
	}
	admin, _, err := f.audit.CreateUserWithRole(ctx, "web-rewrite-fixture", "admin")
	if err != nil {
		t.Fatal(err)
	}
	settings := systemsettings.New(f.db, f.audit).WithVault(f.service.vault)
	f.service.WithApprovalReview(settings)
	key, version := "fake-tavily-fixture-only", idgen.Long(0)
	if _, err := settings.SaveWebSearch(ctx, admin, systemsettings.WebSearchInput{MaxResults: 3, APIKey: &key, Version: &version}); err != nil {
		t.Fatal(err)
	}
	const providerFailure = "Database query planning references"
	type request struct{ path, input string }
	upstream := make(chan request, 24)
	f.service.web = &tavilyClient{lookup: syntheticWebDNS, client: &http.Client{Transport: webTransport(func(r *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Method != http.MethodPost || r.URL.Host != "api.tavily.com" {
			t.Error("unexpected Tavily request", err)
		}
		status := http.StatusOK
		payload := `{"results":[],"usage":{"credits":1}}`
		switch r.URL.Path {
		case "/search":
			input, _ := body["query"].(string)
			upstream <- request{r.URL.Path, input}
			if len(body) != 7 {
				t.Error("search request includes unexpected fields")
			}
			if input == providerFailure {
				status = http.StatusTooManyRequests
			}
		case "/extract":
			input, _ := body["urls"].(string)
			upstream <- request{r.URL.Path, input}
			if len(body) != 5 {
				t.Error("extract request includes unexpected fields")
			}
			payload = fmt.Sprintf(`{"results":[{"url":%q,"raw_content":"Public documentation."}]}`, input)
		default:
			t.Error("unexpected Tavily endpoint")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(payload))}, nil
	})}}
	const publicURL = "https://docs.oracle.com/en/database/oracle/oracle-database/23/jjdbc/intro.html"
	const excerpt = "internal fixture deployment tag nebulacobalt456"
	attached := WorkspaceReference{Kind: "terminal_excerpt", Source: &WorkspaceResource{Kind: "host", ID: f.host, Name: "background-test-host"}, Text: excerpt}
	run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "怎样理解数据库查询计划缓存和执行性能？\n测试资产 db.internal，有私有参数。", SendOptions{References: []WorkspaceReference{attached}})
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan Turn, 1)
	go func() { finished <- run.Execute(func(Event) error { return nil }) }()
	req := f.next(t)
	replyCall := func(id, tool string, arguments map[string]string) {
		args, _ := json.Marshal(arguments)
		item := map[string]string{"type": "function_call", "call_id": id, "name": tool, "arguments": string(args), "status": "completed"}
		req.reply <- fixtureSSE(map[string]any{"type": "response.completed", "response": map[string]any{"status": "completed", "output": []any{item}}})
		req = f.next(t)
	}
	type webCase struct {
		id, tool, input, path, code string
	}
	checkCall := func(tt webCase) {
		t.Helper()
		field := "query"
		if tt.tool == aitools.WebFetchTool {
			field = "url"
		}
		replyCall(tt.id, tt.tool, map[string]string{field: tt.input})
		if got := len(upstream); got > 1 || (got == 1) != (tt.path != "") {
			t.Fatalf("%s dispatched %d Tavily requests, want a request: %t", tt.id, got, tt.path != "")
		}
		if tt.path != "" && <-upstream != (request{tt.path, tt.input}) {
			t.Fatalf("%s changed the outbound request", tt.id)
		}
	}
	finish := func(cases []webCase, otherTools int) {
		t.Helper()
		req.reply <- fixtureCompletedResponse("Public search complete.")
		var result Turn
		select {
		case result = <-finished:
		case <-time.After(10 * time.Second):
			t.Fatal("search fixture did not complete")
		}
		if result.Status != "completed" || len(result.Tools) != len(cases)+otherTools {
			t.Fatal("fixture did not persist all tool calls", result.Status, len(result.Tools))
		}
		for _, tt := range cases {
			index := slices.IndexFunc(result.Tools, func(tool ToolView) bool { return tool.CallID == tt.id })
			if index < 0 {
				t.Fatalf("%s missing recorded tool call", tt.id)
			}
			var outcome struct {
				Error struct{ Code, Category string }
			}
			if err := json.Unmarshal(result.Tools[index].Result, &outcome); err != nil || outcome.Error.Code != tt.code {
				t.Fatalf("%s recorded error code %q, want %q (decode error: %v)", tt.id, outcome.Error.Code, tt.code, err)
			}
			if strings.HasPrefix(tt.id, "protected-") && (outcome.Error.Category != "protected_context" ||
				strings.Contains(string(result.Tools[index].Result), "fixture") || strings.Contains(string(result.Tools[index].Result), "background-test-host")) {
				t.Errorf("%s: expected a generic protected context error, got %s", tt.id, result.Tools[index].Result)
			}
		}
	}
	beforeAssets := webCase{"first", aitools.WebSearchTool, "PostgreSQL execution plan cache behavior", "/search", ""}
	checkCall(beforeAssets)
	replyCall("assets", "asset_list", map[string]string{})
	if !strings.Contains(string(req.body), "background-test-host") {
		t.Fatal("asset provenance fixture did not deliver the asset result")
	}
	replyCall("memory", "memory_list", map[string]string{"kind": "personal"})
	if !strings.Contains(string(req.body), privateMemory) {
		t.Fatal("memory fixture did not deliver the private result")
	}
	const forgejoGuide = "https://forgejo.org/docs/latest/admin/upgrade/"
	toolID := f.service.ids.NewID()
	args := f.service.vault.Seal(fmt.Sprintf("ai-tool-args:%d", toolID), []byte(`{}`))
	result := f.service.vault.Seal(fmt.Sprintf("ai-tool-result:%d", toolID), []byte(`{"hostname":"nginx","name":"DSM","address":"6.7.8.9","session":{"cwd":"/"},"file":{"path":"/private-fixture"}}`))
	refs, err := json.Marshal([]aitools.Ref{{Kind: "host", ID: f.host}})
	if err != nil {
		t.Fatal(err)
	}
	// Use the persisted Shell result consumed by the web disclosure preflight.
	if _, err := f.db.ExecContext(ctx, `INSERT INTO ai_tool_calls
		(id,turn_id,call_id,name,status,encrypted_arguments,encrypted_result,resource_refs,finished_at)
		VALUES ($1,$2,'shell-root','asset_execute_shell','completed',$3,$4,$5,now())`,
		toolID, run.turn.ID, args, result, refs); err != nil {
		t.Fatal(err)
	}
	tests := []webCase{
		{"fetch-after-root-shell", aitools.WebFetchTool, forgejoGuide, "/extract", ""},
		{"fetch-with-private-path", aitools.WebFetchTool, forgejoGuide + "?source=%2Fprivate-fixture", "", "public_input_required"},
		{"product", aitools.WebSearchTool, "nginx docs", "/search", ""},
		{"version", aitools.WebSearchTool, "linux 6.6.1.2 changelog", "/search", ""},
		{"asset-version", aitools.WebSearchTool, "linux 6.7.8.9 changelog", "", "public_input_required"},
		{"rewrite-chinese", aitools.WebSearchTool, "查询计划", "/search", ""},
		{"rewrite-english", aitools.WebSearchTool, "PostgreSQL execution performance", "/search", ""},
		{"site", aitools.WebSearchTool, "site:docs.oracle.com Oracle JDBC", "/search", ""},
		{"site-path", aitools.WebSearchTool, publicSiteQuery, "/search", ""},
		{"search-url", aitools.WebSearchTool, publicURL, "/search", ""},
		{"fetch-url", aitools.WebFetchTool, publicURL, "/extract", ""},
		{"unrelated", aitools.WebSearchTool, "C++ std::filesystem and `path` documentation", "/search", ""},
		{"over-300", aitools.WebSearchTool, strings.Repeat("PostgreSQL query planning fundamentals ", 9) + "documentation", "/search", ""},
		{"private-host", aitools.WebSearchTool, "site:db.internal JDBC", "", "public_input_required"},
		{"credential", aitools.WebSearchTool, "https://docs.oracle.com/?(a)=1&%74oken=fixture-private", "", "public_input_required"},
		{"userinfo", aitools.WebSearchTool, "https://user:fixture-private@docs.oracle.com/", "", "public_input_required"},
		{"provider-failure", aitools.WebSearchTool, providerFailure, "/search", "web_provider_failed"},
		{"private-asset-name", aitools.WebSearchTool, "Search for background-test-host driver details", "", "public_input_required"},
		{"private-excerpt", aitools.WebSearchTool, excerpt, "", "public_input_required"},
		{"private-memory", aitools.WebSearchTool, privateMemory, "", "public_input_required"},
		{"fetch-with-private-asset", aitools.WebFetchTool, publicURL + "?source=background-test-host", "", "public_input_required"},
		{"fetch-with-password", aitools.WebFetchTool, publicURL + "?password=fixture-only", "", "public_input_required"},
		{"fetch-internal", aitools.WebFetchTool, "https://db.internal/index", "", "public_input_required"},
	}
	for _, tt := range tests {
		checkCall(tt)
	}
	finish(append([]webCase{beforeAssets}, tests...), 3)

	if _, err := f.db.ExecContext(ctx, "UPDATE hosts SET address=$1 WHERE id=$2", "managed-fixture.example.org", f.host); err != nil {
		t.Fatal(err)
	}
	second, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "再查一个公开主题。")
	if err != nil {
		t.Fatal(err)
	}
	go func() { finished <- second.Execute(func(Event) error { return nil }) }()
	req = f.next(t)
	crossTurn := []webCase{
		{"cross-turn-search", aitools.WebSearchTool, "site:go.dev Go specification", "/search", ""},
		{"cross-turn-fetch", aitools.WebFetchTool, "https://go.dev/ref/spec", "/extract", ""},
		{"cross-turn-private", aitools.WebSearchTool, "background-test-host configuration", "", "public_input_required"},
		{"protected-site-host", aitools.WebSearchTool, "site:managed-fixture.example.org/api/docs", "", "public_input_required"},
		{"protected-site-path", aitools.WebSearchTool, "site:github.com/background-test-host/docs", "", "public_input_required"},
		{"protected-encoded-name", aitools.WebSearchTool, "site:github.com/%62ackground-test-host/docs CPU 100%", "", "public_input_required"},
		{"protected-shell-path", aitools.WebSearchTool, "site:github.com/private-fixture/docs", "", "public_input_required"},
		{"protected-outside", aitools.WebSearchTool, "site:github.com/a/b " + privateMemory, "", "public_input_required"},
		{"protected-id", aitools.WebSearchTool, fmt.Sprintf("site:github.com/a/%d", f.host), "", "public_input_required"},
		{"private-local-path", aitools.WebSearchTool, "site:github.com/a/b /etc/passwd", "", "public_input_required"},
		{"private-site-credential", aitools.WebSearchTool, "site:github.com/a/b?%74oken=fixture-private", "", "public_input_required"},
	}
	for _, tt := range crossTurn {
		checkCall(tt)
	}
	finish(crossTurn, 0)
}

func TestWebSearchTurnEvidenceAndReuse(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := t.Context()
	admin, _, err := f.audit.CreateUserWithRole(ctx, "web-settings-fixture", "admin")
	if err != nil {
		t.Fatal(err)
	}
	settings := systemsettings.New(f.db, f.audit).WithVault(f.service.vault)
	if view, err := settings.WebSearch(ctx, admin); err != nil || view.Configured || view.MaxResults != 10 {
		t.Fatalf("invalid setting defaults: %+v %v", view, err)
	}
	f.service.WithApprovalReview(settings)
	version := idgen.Long(0)
	key := "fake-tavily-fixture-only"
	in := systemsettings.WebSearchInput{MaxResults: 4, APIKey: &key, Version: &version}
	if _, err := settings.SaveWebSearch(ctx, f.actor, in); err == nil {
		t.Fatal("member can change settings")
	}
	view, err := settings.SaveWebSearch(ctx, admin, in)
	if err != nil || !view.Configured || view.MaxResults != 4 {
		t.Fatalf("failed to configure test service: %+v %v", view, err)
	}
	if _, err := settings.SaveWebSearch(ctx, admin, in); err != systemsettings.ErrConflict {
		t.Fatal("stale write was not rejected", err)
	}
	var stored string
	if err := f.db.QueryRow("SELECT value::text FROM system_settings WHERE key='ai.web_search'").Scan(&stored); err != nil || strings.Contains(stored, key) {
		t.Fatal("credential leaked or settings not readable", err)
	}
	var calls atomic.Int32
	firstPair := make(chan struct{})
	f.service.web = &tavilyClient{client: &http.Client{Transport: webTransport(func(r *http.Request) (*http.Response, error) {
		var req struct {
			Query      string
			MaxResults int `json:"max_results"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.MaxResults != 4 {
			t.Error("invalid deployed search request", err)
		}
		if calls.Add(1) == 2 {
			close(firstPair)
		}
		select {
		case <-firstPair:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-time.After(5 * time.Second):
			return nil, fmt.Errorf("search requests did not run in parallel")
		}
		if req.Query != "Go syntax" && req.Query != "Go types" {
			t.Error("unexpected query")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"results":[
{"title":"Go specification","url":"https://go.dev/ref/spec#Packages","content":"Evidence for packages."},
{"title":"Go type system","url":"https://go.dev/ref/spec#Types","content":"Evidence for types."},
{"title":"Go packages duplicate","url":"https://GO.DEV:443/ref/spec#Packages","content":"Duplicate evidence."}],"usage":{"credits":1}}`))}, nil
	})}}
	first, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "Search Go syntax and Go types")
	if err != nil {
		t.Fatal(err)
	}
	partial := make(chan struct{})
	finish := make(chan struct{})
	replayed := make(chan struct{})
	allowComplete := make(chan struct{})
	done := make(chan Turn, 1)
	go func() {
		done <- first.Execute(func(e Event) error {
			if e.Type == "text" && strings.HasSuffix(e.Text, "[[web:") {
				close(partial)
				select {
				case <-finish:
				case <-first.ctx.Done():
				}
			}
			if e.Type == "text" && strings.Contains(e.Text, "Unknown [[web:") {
				close(replayed)
				select {
				case <-allowComplete:
				case <-first.ctx.Done():
				}
			}
			return nil
		})
	}()
	req := f.next(t)
	if !strings.Contains(string(req.body), `"name":"web_search"`) || strings.Contains(string(req.body), key) {
		t.Fatal("tool schema missing or provider credential present")
	}
	req.reply <- toolSearchFixture("Go syntax", "Go types")
	continued := f.next(t)
	if strings.Contains(string(continued.body), key) || !strings.Contains(string(continued.body), `credits`) {
		t.Fatal("credential or provider usage handling in tool results")
	}
	snapshot, err := f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(snapshot) != 1 {
		t.Fatal("snapshot unavailable", err)
	}
	sources := webCandidates(snapshot[0])
	if len(sources) != 2 || !slices.ContainsFunc(sources, func(s WebSource) bool { return strings.HasSuffix(s.URL, "#Types") }) {
		t.Fatal("did not atomically deduplicate results", sources)
	}
	a, b := sources[0], sources[1]
	if !strings.HasSuffix(a.URL, "#Packages") {
		a, b = b, a
	}
	mark := "[[web:" + a.ID + "]]"
	replies := fixtureSSE(map[string]any{"type": "response.output_text.delta", "delta": "Public facts [[web:"}) +
		fixtureSSE(map[string]any{"type": "response.output_text.delta", "delta": a.ID + "]] Unknown [[web:Wunknown.99]]"}) +
		fixtureCompletedResponse("Public facts "+mark+" Unknown [[web:Wunknown.99]]")
	continued.reply <- replies
	select {
	case <-partial:
	case <-time.After(7 * time.Second):
		t.Fatal("partial citation not streamed")
	}
	sub, err := f.service.SubscribeTurn(ctx, f.actor, f.conversation, first.turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	breakPoint, err := f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(breakPoint) != 1 || len(webCandidates(breakPoint[0])) != 2 || !strings.HasSuffix(breakPoint[0].Output, "[[web:") {
		t.Fatal("reconnect snapshot lost candidate metadata or citation prefix", err)
	}
	cursor := breakPoint[0].Sequence
	if cursor == nil {
		t.Fatal("running snapshot has no subscription cursor")
	}
	deltas, _ := sub.Read(*cursor)
	if len(deltas) != 0 {
		t.Fatal("resuming a snapshot replayed the incomplete marker twice")
	}
	close(finish)
	select {
	case <-replayed:
	case <-time.After(7 * time.Second):
		t.Fatal("remaining citation marker not streamed")
	}
	deltas, _ = sub.Read(*cursor)
	if len(deltas) != 1 || deltas[0].Type != "text" || !strings.HasPrefix(deltas[0].Text, a.ID+"]]") {
		t.Fatal("journal did not resume with the remaining citation marker", deltas)
	}
	close(allowComplete)
	firstTurn := <-done
	sub.Close()
	if firstTurn.Status != "completed" || strings.Contains(firstTurn.Output, b.ID) || calls.Load() != 2 {
		t.Fatal("first answer not durable or replayed search", firstTurn.Status, firstTurn.Error, calls.Load())
	}
	second, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "Please explain types using the earlier results")
	if err != nil {
		t.Fatal(err)
	}
	go func() { done <- second.Execute(func(Event) error { return nil }) }()
	req = f.next(t)
	reused, err := f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(reused) != 2 {
		t.Fatal(err)
	}
	var newB WebSource
	for _, c := range webCandidates(reused[1]) {
		if c.URL == b.URL {
			newB = c
		}
	}
	if newB.ID == "" || newB.ID == b.ID || newB.OriginID != b.ID || !strings.Contains(string(req.body), newB.ID) {
		t.Fatal("original unquoted result not available as a scoped new ID", newB)
	}
	req.reply <- fixtureCompletedResponse("Types " + "[[web:" + newB.ID + "]]")
	if turn := <-done; turn.Status != "completed" || calls.Load() != 2 {
		t.Fatal("reuse performed another search", turn.Status, calls.Load())
	}
	reopened, err := f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(reopened) != 2 || !strings.Contains(reopened[1].Output, newB.ID) ||
		!strings.Contains(reopened[0].Output, a.ID) || strings.Contains(reopened[0].Output, newB.ID) {
		t.Fatal("refresh lost source scope", err)
	}
	other, err := f.service.Create(ctx, f.actor, first.model.ID)
	if err != nil {
		t.Fatal(err)
	}
	external, err := f.service.Start(ctx, f.actor, f.token, other.ID, "Separate conversation")
	if err != nil {
		t.Fatal(err)
	}
	go func() { done <- external.Execute(func(Event) error { return nil }) }()
	req = f.next(t)
	if strings.Contains(string(req.body), a.ID) || strings.Contains(string(req.body), newB.ID) {
		t.Fatal("separate conversation received candidate metadata")
	}
	req.reply <- fixtureCompletedResponse("Separate response")
	<-done
	outsider := &auth.User{ID: admin.ID}
	if _, err := f.service.Turns(ctx, outsider, f.conversation); err == nil {
		t.Fatal("another account could read sources")
	}
}

func TestPublicHostingDomains(t *testing.T) {
	for _, host := range []string{"github.com", "docs.github.com", "raw.githubusercontent.com", "example.github.io", "example.pages.dev"} {
		page := "https://" + host + "/project/docs"
		catalog := webCatalog{byURL: make(map[string]WebSource)}
		sources, _ := catalog.register("W1", []WebSource{{URL: page}})
		if _, err := extractionURL(page); err != nil || checkSearchText("See "+page) != nil || len(sources) != 1 || faviconHostname(page) != host {
			t.Errorf("expected public hosting domain across all web paths: %s", host)
		}
	}
	for _, host := range []string{"demo.unknownsuffix", "example.local", "com", "co.uk", "127.0.0.1", "bad-.github.io"} {
		if _, ok := publicWebURL("https://" + host); ok {
			t.Errorf("unexpected public host: %s", host)
		}
	}
}
