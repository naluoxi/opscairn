package aichat

import (
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

func TestAlertDiagnosticCatalogCannotExecuteOrWriteMemory(t *testing.T) {
	if latestExecutionToolVersion != 12 || isExecutionToolVersion(alertDiagnosticToolVersion) {
		t.Fatal("alert diagnosis changed ordinary execution conversations")
	}
	definitions := aitools.AlertDefinitions()
	if len(definitions) != 1 || definitions[0].Name != "alert_get_context" {
		t.Fatal("unexpected diagnostic catalog")
	}
	for _, version := range []int{0, 2, 3, 4, 5, 6, 7, 8, 9, 11, 12} {
		if _, allowed := toolBackendAction(version, "alert_get_context"); allowed {
			t.Fatalf("alert tool changed version %d", version)
		}
	}
	for _, definition := range executionDefinitionsForVersion(9) {
		if _, allowed := toolBackendAction(alertDiagnosticToolVersion, definition.Name); allowed || executionToolAllowed(alertDiagnosticToolVersion, definition.Name) {
			t.Fatalf("diagnosis acquired an undeclared tool: %s", definition.Name)
		}
	}
	if action, allowed := toolBackendAction(alertDiagnosticToolVersion, "alert_get_context"); !allowed || action != "alert_get_context" {
		t.Fatal("diagnostic read tool is unavailable")
	}
}
