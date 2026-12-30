package aichat

import (
	"encoding/json"
	"testing"
)

func TestConversationDisclosureMatchesComparableValues(t *testing.T) {
	refs := json.RawMessage(`[{"name":"DSM","id":"912345678912345678","path":"/","host_name":"Backup-Node"}]`)
	data := json.RawMessage(`{"items":[{"host_id":912345678912345678,"cwd":"/srv/inventory","output":"short\n  Protected   sample LINE\nsecond documented value","unrelated":"irrelevant metadata"}],"count":17}`)
	for query, want := range map[string]bool{
		"site:github.com/RROrg/rr DSM synoboot": false,
		"backup-node status":                    true,
		"backup-node2 status":                   false,
		"https://example.org/srv/inventory":     true,
		"host 912345678912345678":               true,
		"protected sample line":                 true,
		"second documented value":               true,
		"short":                                 false,
		"irrelevant metadata":                   false,
	} {
		if (matchesDisclosureJSON(query, refs) || matchesDisclosureJSON(query, data)) != want {
			t.Errorf("disclosure mismatch on %q", query)
		}
	}
}

func TestLibraryPreviewDisclosure(t *testing.T) {
	file := Turn{libraryContext: []byte(`[{"library_id":"123456789012345","name":"private.log","text":"internal deployment note"}]`)}
	for _, run := range []*Run{{turn: file}, {history: []Turn{file}}} {
		for _, query := range []string{"123456789012345", "private.log", "internal deployment note"} {
			if err := run.checkConversationDisclosure(query); err != errWebContext {
				t.Fatalf("%q: %v", query, err)
			}
		}
	}
}
