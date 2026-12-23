package aichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

func syntheticWebDNS(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
}

func TestTavilyExtractBoundary(t *testing.T) {
	const page = "https://go.dev/ref/spec?edition=latest#Packages"
	const requestPage = "https://go.dev/ref/spec?edition=latest"
	wantPayload := map[string]any{
		"urls":          requestPage,
		"extract_depth": "basic",
		"format":        "text",
		"timeout":       float64(10),
		"include_usage": true,
	}
	for _, addr := range []string{"10.0.0.2", "127.0.0.1", "::1", "::ffff:192.168.0.1", "100.64.1.1", "198.18.0.2", "2001:db8::4", "2001:2::d6", "fe80::1", "fd00::1"} {
		if publicWebIP(netip.MustParseAddr(addr)) {
			t.Errorf("private or reserved DNS address accepted: %s", addr)
		}
	}
	for _, tc := range []struct {
		name   string
		status int
		raw    string
		want   error
	}{
		{"content", 200, `{"results":[{"url":"` + requestPage + `","raw_content":"Public package clause."}],"usage":{"credits":0}}`, nil},
		{"redirected", 200, `{"results":[{"url":"https://go.dev/blog/other","raw_content":"different page"}]}`, errWebExtraction},
		{"resultPrivate", 200, `{"results":[{"url":"http://localhost","raw_content":"private"}]}`, errWebExtraction},
		{"failedResult", 200, `{"results":[],"failed_results":[{"url":"` + requestPage + `","error":"upstream failure"}]}`, errWebExtraction},
		{"tavilyHTTPError", 403, `{"error":"private upstream details"}`, errWebProvider},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := webTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != tavilyOrigin+"/extract" || r.Method != "POST" {
					t.Error("destination escaped official API")
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode Extract request JSON: %T", err)
				} else if !maps.Equal(body, wantPayload) {
					t.Errorf("unexpected Extract payload (%d fields): want exactly urls, extract_depth, format, timeout, and include_usage with the expected values", len(body))
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.raw))}, nil
			})
			client := tavilyClient{client: &http.Client{Transport: transport}, lookup: syntheticWebDNS}
			address, err := extractionURL(page)
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.extract(t.Context(), []byte("fixture-only"), page, address)
			if !errors.Is(err, tc.want) {
				t.Fatal("unexpected error", err)
			}
			if err == nil && (got.Source.URL != page || got.Content != "Public package clause." || got.Credits == nil || *got.Credits != 0) {
				t.Fatal("source fragment, text or credits changed", got)
			}
			client.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("10.1.0.7")}, nil
			}
			client.client.Transport = webTransport(func(*http.Request) (*http.Response, error) {
				t.Error("private destination forwarded to Tavily")
				return nil, errWebRejected
			})
			if _, err := client.extract(t.Context(), []byte("fixture-only"), page, address); err != errWebNonPublic {
				t.Fatal(err)
			}
		})
	}
}

func TestWebFetchPublicURLTurn(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := t.Context()
	admin, _, err := f.audit.CreateUserWithRole(ctx, "web-extract-fixture", "admin")
	if err != nil {
		t.Fatal(err)
	}
	settings := systemsettings.New(f.db, f.audit).WithVault(f.service.vault)
	key := "isolated-fixture-key"
	version := idgen.Long(0)
	_, err = settings.SaveWebSearch(ctx, admin, systemsettings.WebSearchInput{Version: &version, MaxResults: 10, APIKey: &key})
	if err != nil {
		t.Fatal(err)
	}
	f.service.WithApprovalReview(settings)
	const target = "https://go.dev/ref/spec#Packages"
	const selected = "https://go.dev/blog/other"
	const managedHost = "managed.example.org"
	if _, err := f.db.ExecContext(ctx, "UPDATE hosts SET address=$1 WHERE id=$2", managedHost, f.host); err != nil {
		t.Fatal(err)
	}
	upstream := make(chan string, 16)
	dns := func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		if host == managedHost {
			t.Error("managed asset hostname was sent to DNS")
		}
		if host == "broken.example.org" {
			return nil, errors.New("internal resolver detail")
		}
		if host == "private-dns.example.org" {
			return []netip.Addr{netip.MustParseAddr("10.1.0.7")}, nil
		}
		return syntheticWebDNS(ctx, network, host)
	}
	f.service.web = &tavilyClient{lookup: dns, client: &http.Client{Transport: webTransport(func(r *http.Request) (*http.Response, error) {
		var payload struct{ URLs string }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || r.Method != http.MethodPost || r.URL.String() != tavilyOrigin+"/extract" {
			t.Error("unexpected Tavily Extract request", err)
		}
		upstream <- payload.URLs
		content := "Public package facts from Go documentation. Further reading: " + selected
		raw, _ := json.Marshal(map[string]any{"results": []map[string]string{{"url": payload.URLs, "raw_content": content}}})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	})}}
	run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "Please open `"+target+"`.", SendOptions{
		References: []WorkspaceReference{{Kind: "target", Target: &WorkspaceResource{Kind: "host", ID: f.host, Name: "background-test-host"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan Turn, 1)
	go func() { finished <- run.Execute(func(Event) error { return nil }) }()
	req := f.next(t)
	if !strings.Contains(string(req.body), `"name":"web_fetch"`) {
		t.Fatal("fetch tool missing with key")
	}
	fixture := func(id, target string) map[string]string {
		arguments, _ := json.Marshal(map[string]string{"url": target})
		return map[string]string{"type": "function_call", "call_id": id, "name": webFetchTool, "arguments": string(arguments), "status": "completed"}
	}
	reply := func(items ...map[string]string) {
		req.reply <- fixtureSSE(map[string]any{"type": "response.completed", "response": map[string]any{"status": "completed", "output": items}})
		req = f.next(t)
	}
	reply(fixture("quoted", target))
	if !strings.Contains(string(req.body), selected) || strings.Contains(string(req.body), key) ||
		len(upstream) != 1 || <-upstream != "https://go.dev/ref/spec" {
		t.Fatal("quoted public URL with a workspace reference was not delivered")
	}
	reply(fixture("selected", selected), fixture("private", "https://dashboard.internal/"),
		fixture("broken", "https://broken.example.org/"), fixture("invalid", "ftp://example.org/"),
		fixture("private-dns", "https://private-dns.example.org/"), fixture("asset", "https://"+managedHost+"/"),
		fixture("userinfo", "https://user:fixture-password@go.dev/ref/spec"),
		fixture("encoded-token", "https://go.dev/ref/spec?%74oken=fixture-private"),
		fixture("signed", "https://go.dev/ref/spec?X-Amz-Signature=fixture-private"))
	if len(upstream) != 1 || <-upstream != selected {
		t.Fatal("expected only the model-selected public page to reach Extract")
	}
	snapshot, err := f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(snapshot) != 1 {
		t.Fatal(err)
	}
	candidates := webCandidates(snapshot[0])
	if len(candidates) != 2 || candidates[0].URL != target || candidates[1].URL != selected {
		t.Fatal("public pages or original navigational fragment not saved", candidates)
	}
	req.reply <- fixtureCompletedResponse(fmt.Sprintf("Public facts [[web:%s]]", candidates[0].ID))
	result := <-finished
	if result.Status != "completed" || !strings.Contains(result.Output, candidates[0].ID) {
		t.Fatal("extracted source was not citable", result.Status)
	}
	for id, want := range map[string]struct{ reason, category string }{
		"broken": {"web_dns_failed", ""}, "invalid": {"web_invalid_url", ""}, "private-dns": {"web_non_public_address", ""},
		"private":       {"web_disclosure_rejected", "non_public_address"},
		"asset":         {"web_disclosure_rejected", "protected_context"},
		"userinfo":      {"web_disclosure_rejected", "credential"},
		"encoded-token": {"web_disclosure_rejected", "credential"},
		"signed":        {"web_disclosure_rejected", "credential"},
	} {
		index := slices.IndexFunc(result.Tools, func(tool ToolView) bool { return tool.CallID == id })
		if index < 0 || result.Tools[index].Status != "failed" {
			t.Fatalf("expected fetch %s to record a preflight rejection", id)
		}
		var outcome struct {
			Error struct {
				Code     string
				Reason   string `json:"reason_code"`
				Category string `json:"category"`
			}
		}
		raw := result.Tools[index].Result
		code := "public_input_required"
		if id == "broken" {
			code = "web_dns_failed"
		}
		if err := json.Unmarshal(raw, &outcome); err != nil || outcome.Error.Code != code || outcome.Error.Reason != want.reason ||
			outcome.Error.Category != want.category || strings.Contains(string(raw), "internal resolver detail") || strings.Contains(string(raw), managedHost) {
			t.Errorf("unexpected failure for %s: %s", id, raw)
		}
	}
}
