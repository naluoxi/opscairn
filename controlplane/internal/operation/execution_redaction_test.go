package operation

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestInspectionPreservesAdmissionChecks(t *testing.T) {
	for _, raw := range []string{
		`{"description":"TOKEN=fixture"}`,
		`{"items":[{"private_credential":"fixture"}]}`,
		`{"items":[{"api_key":"fixture"}]}`,
	} {
		if !inspectionContainsSecret([]byte(raw)) {
			t.Fatalf("missed sensitive request or review material: %s", raw)
		}
	}
	if inspectionContainsSecret([]byte(`{"credential_id":"42","reason":"read status"}`)) {
		t.Fatal("ordinary request rejected")
	}
}

func TestPublicExecutionResultPreservesBusinessValues(t *testing.T) {
	raw := []byte(`{"result":{"columns":["next_token","pagination_token","require_password","password","api_key"],"rows":[["fixture-a",9007199254740993,false,null,{"token":"fixture-b"}]],"stdout":"TOKEN=example","stderr":"password=example"}}`)
	if public := currentResultVersion.project(raw, false); string(public) != string(raw) {
		t.Fatalf("unexpected result projection: %s", public)
	}
	legacy := []byte(`{"result":{"stdout":"[REDACTED]"},"sensitive_output_redacted":true}`)
	if public := currentResultVersion.project(legacy, false); string(public) != string(legacy) {
		t.Fatal("legacy preview changed")
	}
}

func TestBoundedShellOutputStripsInternalFieldsBeforePreview(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{
		"private_credential": map[string]string{"content": "internal-only"},
		"file_snapshot":      map[string]string{"content": "snapshot-only"},
		"result":             map[string]string{"stdout": "TOKEN=fixture-page\n" + strings.Repeat("x", 60*1024)},
	})
	public := string(currentResultVersion.project(raw, true))
	if strings.Contains(public, "internal-only") || strings.Contains(public, "snapshot-only") ||
		!strings.Contains(public, "TOKEN=fixture-page") || !strings.Contains(public, `"truncated":true`) {
		t.Fatal("unexpected private fields or missing preview")
	}
}

func TestFailedDispatchStripsRecoveryFieldsBeforePreview(t *testing.T) {
	raw := []byte(`{"error":"failed","result":{"private_credential":{"content":"internal-only"},"file_snapshot":"snapshot-only","result":{"rows":[[{"private_credential":"business"}]]}}}`)
	for _, version := range []resultVersion{0, currentResultVersion} {
		got := string(version.project(raw, false))
		if strings.Contains(got, "internal-only") || strings.Contains(got, "snapshot-only") || !strings.Contains(got, "failed") {
			t.Fatalf("unexpected failure projection for version %d", version)
		}
		if version == currentResultVersion && !strings.Contains(got, "business") {
			t.Fatal("removed a business field with the same name")
		}
	}
}

func TestLegacyResultKeepsNestedMasking(t *testing.T) {
	raw := []byte(`{"result":{"items":[{"token":"old-value"},"TOKEN=old-value",9007199254740993]}}`)
	got := string(resultVersion(0).project(raw, true))
	if strings.Contains(got, "old-value") || !strings.Contains(got, "9007199254740993") || !strings.Contains(got, `"sensitive_output_redacted":true`) {
		t.Fatal("legacy replay changed nested visibility or precision")
	}
}
