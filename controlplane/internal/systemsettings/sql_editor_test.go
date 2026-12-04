package systemsettings

import (
	"encoding/json"
	"testing"
)

func TestSQLShortcutValidation(t *testing.T) {
	value, modelID, err := normalizeValue(SQLFormatShortcut, json.RawMessage(`{"windows_linux":"alt+control+l","mac":"Command+Control+l"}`))
	if err != nil || modelID != 0 || string(value) != `{"windows_linux":"Ctrl+Alt+L","mac":"Ctrl+Cmd+L"}` {
		t.Fatalf("shortcut normalization: %s, %d, %v", value, modelID, err)
	}
	for _, input := range []string{
		`null`, `{}`, `{"windows_linux":"Ctrl+Alt+L","mac":"Ctrl+Cmd+L","secret":"x"}`,
		`{"windows_linux":"L","mac":"Ctrl+Cmd+L"}`, `{"windows_linux":"Shift+L","mac":"Ctrl+Cmd+L"}`,
		`{"windows_linux":"Cmd+Alt+L","mac":"Ctrl+Cmd+L"}`, `{"windows_linux":"Ctrl+Ctrl+L","mac":"Ctrl+Cmd+L"}`,
		`{"windows_linux":"Ctrl+Enter","mac":"Ctrl+Cmd+L"}`, `{"windows_linux":"Ctrl+Space","mac":"Ctrl+Cmd+L"}`,
		`{"windows_linux":"Ctrl+L","mac":"Ctrl+Cmd+L"}`, `{"windows_linux":"Ctrl+Alt+L","mac":"Cmd+R"}`,
		`{"windows_linux":"Ctrl+Shift+P","mac":"Ctrl+Cmd+L"}`,
	} {
		if _, _, err := normalizeValue(SQLFormatShortcut, json.RawMessage(input)); err == nil {
			t.Errorf("invalid/conflicting shortcut accepted: %s", input)
		}
	}
}
