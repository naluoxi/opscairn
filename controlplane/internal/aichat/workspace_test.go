package aichat

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/proto/workspace"
)

type catalogNode struct{ online bool }

func (n *catalogNode) Available() bool { return n.online }

func (*catalogNode) Execute(context.Context, idgen.ID, idgen.ID, workspace.Request, func(workspace.Output)) (workspace.Result, error) {
	panic("opening the chat must not allocate a Workspace")
}

func TestWorkspaceCatalog(t *testing.T) {
	node := &catalogNode{}
	r := &Run{service: &Service{execution: new(operation.ExecutionService).WithWorkspace(node)}, toolVersion: operation.InlineSessionToolVersion, turn: Turn{Source: "user"}}
	names := func(definitions []aitools.Definition) []string {
		var out []string
		for _, item := range definitions {
			if strings.HasPrefix(item.Name, "workspace_") {
				if !aitools.IsExecutionTool(r.toolVersion, item.Name) {
					t.Fatalf("missing execution binding for %s", item.Name)
				}
				out = append(out, item.Name)
			}
		}
		return out
	}
	checkHidden := func() {
		t.Helper()
		if got := names(r.initialOptions().definitions); len(got) != 0 {
			t.Fatalf("unexpected tools %v", got)
		}
	}
	before := r.initialOptions().definitions
	node.online = true
	want := []string{"workspace_execute_shell", "workspace_read_file", "workspace_write_file", "workspace_edit_file", "workspace_list", "workspace_search", "workspace_import", "workspace_export"}
	if got := names(r.initialOptions().definitions); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	if got := names(aitools.LatestDefinitions()); len(got) != 0 {
		t.Fatalf("Workspace advertised outside of chat: %v", got)
	}
	r.turn.Source = "execution"
	if !reflect.DeepEqual(r.initialOptions().definitions, before) {
		t.Fatal("continuation changed catalog")
	}
	r.turn.Source = "user"
	r.toolVersion--
	checkHidden()
	r.toolVersion++
	node.online = false
	r.turn.ExecutionMode = operation.FullAccess
	r.turn.Images = []Image{{ID: 123}}
	if !reflect.DeepEqual(r.initialOptions().definitions, before) {
		t.Fatal("offline, mode or image altered catalog")
	}
}
