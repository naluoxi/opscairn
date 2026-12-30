package aitools

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestAssetTransfersPanelOnly(t *testing.T) {
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.FullAccess} {
		for _, tool := range AssetTransferDefinitions(mode) {
			var schema struct {
				Required []string `json:"required"`
			}
			if json.Unmarshal(tool.Parameters, &schema) != nil || slices.Contains(schema.Required, "reason") != (mode != operation.FullAccess) || slices.Contains(schema.Required, "library_id") != (tool.Name == "asset_import_file") {
				t.Fatal(tool.Name, mode, schema)
			}
			if !IsExecutionTool(operation.InlineSessionToolVersion, tool.Name) || IsExecutionTool(AlertVersion, tool.Name) || IsExecutionTool(operation.PersonalCopyToolVersion, tool.Name) {
				t.Fatal("version gate", tool.Name)
			}
			for _, d := range ExecutionDefinitions(operation.InlineSessionToolVersion, mode) {
				if d.Name == tool.Name {
					t.Fatalf("interactive transfer published in shared catalog: %s", d.Name)
				}
			}
		}
	}
}
