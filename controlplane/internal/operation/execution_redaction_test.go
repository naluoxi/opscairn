package operation

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExecutionOutputRedactsSecretsBeforeModelPreview(t *testing.T) {
	secret := "fixture-do-not-expose"
	value := map[string]any{
		"result": map[string]any{
			"stdout":        "-----BEGIN OPENSSH PRIVATE KEY-----\n" + secret + "\n-----END OPENSSH PRIVATE KEY-----\nAPI_KEY=" + secret + "\nOPSCAIRN_TCP=retained\n",
			"stderr":        `{"credential":"` + secret + `"}`,
			"statement_sql": "CREATE ROLE test PASSWORD '" + secret + "'",
			"columns":       []string{"id", "password", "credential_id", "access_key", "AUTHENTICATION_STRING"},
			"rows":          [][]any{{"2113839411190718464", secret, "123", secret, secret}},
		},
		"session": map[string]any{"cwd": "/tmp/acceptance", "id": "2113839411190718464"},
	}
	raw, _ := json.Marshal(value)
	filtered, changed := redactExecutionData(raw)
	if !changed || strings.Contains(string(filtered), secret) || !json.Valid(filtered) {
		t.Fatal("secret reached model output", string(filtered))
	}
	for _, retained := range []string{"OPSCAIRN_TCP=retained", "2113839411190718464", "credential_id", "123", "/tmp/acceptance"} {
		if !strings.Contains(string(filtered), retained) {
			t.Fatal("ordinary state or resource identity was lost", retained)
		}
	}
}

func TestExecutionOutputPreservesOrdinaryStateAndIntegerPrecision(t *testing.T) {
	raw := []byte(`{"sequence":9007199254740993,"stdout":"retained:/tmp/acceptance","credential_id":"42"}`)
	filtered, changed := redactExecutionData(raw)
	if changed || !strings.Contains(string(filtered), "9007199254740993") || !strings.Contains(string(filtered), "retained:/tmp/acceptance") {
		t.Fatal("ordinary execution result changed", string(filtered))
	}
}
