package aitools

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestVersionedCatalogDispatch(t *testing.T) {
	catalogs := map[int][]Definition{Version: Definitions(), AlertVersion: AlertDefinitions()}
	for version := FirstExecutionVersion; version <= LatestExecutionVersion; version++ {
		if version != AlertVersion {
			catalogs[version] = ExecutionDefinitions(version, operation.RequestApproval)
		}
	}

	if !reflect.DeepEqual(catalogs[FirstExecutionVersion], executionDefinitions()) {
		t.Fatal("legacy execution catalog changed")
	}
	if len(catalogs[6]) != 20 || !reflect.DeepEqual(catalogs[6][18:], hostManagementDefinitions()) {
		t.Fatal("V6 file definitions changed")
	}

	// Exercise names from every catalog against each version, including names
	// that have been retired or are exclusive to a different conversation type.
	all := map[string]bool{WebSearchTool: true, WebFetchTool: true}
	for _, defs := range catalogs {
		for _, d := range defs {
			all[d.Name] = true
		}
	}
	for version, defs := range catalogs {
		declared := make(map[string]bool)
		for _, d := range defs {
			if d.Name == "" || declared[d.Name] || !json.Valid(d.Parameters) {
				t.Fatalf("invalid or duplicate V%d tool %q", version, d.Name)
			}
			declared[d.Name] = true
		}
		for name := range all {
			action, ok := BackendAction(version, name)
			if ok != declared[name] || ok && action == "" {
				t.Errorf("V%d %s: declared=%t, resolved=%q,%t", version, name, declared[name], action, ok)
			}
		}
	}
}

func TestCatalogsOwnTheirSchemas(t *testing.T) {
	for _, build := range []func() []Definition{
		Definitions, AlertDefinitions, WebDefinitions,
		func() []Definition { return ExecutionDefinitions(LatestExecutionVersion, operation.RequestApproval) },
	} {
		before, changed := build(), build()
		for i := range changed {
			changed[i].Name = "changed"
			changed[i].Parameters[0] = '!'
		}
		if !reflect.DeepEqual(before, build()) || before[0].Name == "changed" {
			t.Fatal("caller modified another catalog")
		}
		for _, d := range before {
			if !json.Valid(d.Parameters) {
				t.Fatalf("shared schema bytes in %s", d.Name)
			}
		}
	}
}
