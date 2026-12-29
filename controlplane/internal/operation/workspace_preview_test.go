package operation

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWorkspacePreview(t *testing.T) {
	const size = 2048
	long := strings.Repeat("一&\n", size)
	raw, _ := json.Marshal(map[string]any{"path": "one", "content": long, "total_lines": size})
	var preview struct {
		Path       string `json:"path"`
		Content    string `json:"content"`
		TotalLines int    `json:"total_lines"`
		Truncated  bool   `json:"truncated"`
	}
	out := workspacePreview("workspace_read_file", raw, size)
	if len(out) > size || json.Unmarshal(out, &preview) != nil || !preview.Truncated || preview.Path != "one" || preview.TotalLines != size || preview.Content == "" || !strings.HasPrefix(long, preview.Content) {
		t.Fatal("expected a bounded UTF-8 prefix with metadata")
	}
	for action, key := range map[string]string{"workspace_list": "entries", "workspace_search": "matches"} {
		raw, _ = json.Marshal(map[string]any{key: []string{"first", long, "last"}})
		out = workspacePreview(action, raw, size)
		var projected map[string]json.RawMessage
		if len(out) > size || json.Unmarshal(out, &projected) != nil || string(projected["truncated"]) != "true" || string(projected[key]) != `["first"]` {
			t.Fatal("expected complete entries", action)
		}
	}
}
