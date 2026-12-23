package aichat

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestMergeWebContextRetainsOnlyComparableTerms(t *testing.T) {
	refs := json.RawMessage(`[{"name":"DSM","id":"912345678912345678","path":"/","host_name":"Backup-Node"}]`)
	data := json.RawMessage(`{"items":[{"host_id":912345678912345678,"cwd":"/srv/inventory","output":"short\n  Protected   sample LINE\nsecond documented value","unrelated":"irrelevant metadata"}],"count":17}`)
	terms, err := MergeWebContext(refs, data)
	if err != nil {
		t.Fatal(err)
	}
	for _, omitted := range []string{"dsm", "short", "irrelevant metadata", "count"} {
		if bytes.Contains(bytes.ToLower(terms), []byte(omitted)) {
			t.Errorf("retained unused term %q", omitted)
		}
	}
	for query, want := range map[string]bool{
		"site:github.com/RROrg/rr DSM synoboot": false,
		"backup-node status":                    true,
		"backup-node2 status":                   false,
		"https://example.org/srv/inventory":     true,
		"host 912345678912345678":               true,
		"protected sample line":                 true,
		"second documented value":               true,
		"irrelevant metadata":                   false,
	} {
		if matchesDisclosureJSON(query, terms) != want || (matchesDisclosureJSON(query, refs) || matchesDisclosureJSON(query, data)) != want {
			t.Errorf("projected comparison mismatch on %q", query)
		}
	}
	again, err := MergeWebContext(terms, refs, data)
	if err != nil || !bytes.Equal(terms, again) || bytes.Count(again, []byte("912345678912345678")) != 1 {
		t.Fatal("repeating the same results changed the protected terms", err)
	}
	if _, err := MergeWebContext(terms, json.RawMessage("{")); err == nil {
		t.Fatal("accepted malformed history")
	}
}
