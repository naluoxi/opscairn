package systemsettings

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

const SQLFormatShortcut = "sql.editor.format_shortcut"

type SQLShortcuts struct {
	WindowsLinux string `json:"windows_linux"`
	Mac          string `json:"mac"`
}

type SQLEditorConfig struct {
	FormatShortcut SQLShortcuts `json:"format_shortcut"`
	Version        idgen.Long   `json:"version"`
}

func defaultSQLShortcuts() SQLShortcuts {
	return SQLShortcuts{WindowsLinux: "Ctrl+Alt+L", Mac: "Ctrl+Cmd+L"}
}

// SQLEditor exposes only this registered, non-secret setting to enabled users.
func (s *Service) SQLEditor(ctx context.Context, actor *auth.User) (SQLEditorConfig, error) {
	if actor == nil || actor.ID <= 0 {
		return SQLEditorConfig{}, authz.ErrDenied
	}
	var enabled bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND enabled)", actor.ID).Scan(&enabled); err != nil {
		return SQLEditorConfig{}, err
	}
	if !enabled {
		return SQLEditorConfig{}, authz.ErrDenied
	}
	setting, err := s.read(ctx, SQLFormatShortcut)
	if err != nil {
		return SQLEditorConfig{}, err
	}
	shortcuts := defaultSQLShortcuts()
	if setting.Version != 0 {
		value, err := normalizeSQLShortcuts(setting.Value)
		if err != nil {
			return SQLEditorConfig{}, err
		}
		_ = json.Unmarshal(value, &shortcuts)
	}
	return SQLEditorConfig{FormatShortcut: shortcuts, Version: setting.Version}, nil
}

func normalizeSQLShortcuts(value json.RawMessage) (json.RawMessage, error) {
	var shortcuts SQLShortcuts
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.DisallowUnknownFields()
	if !json.Valid(value) || decoder.Decode(&shortcuts) != nil {
		return nil, ErrInvalid
	}
	var err error
	shortcuts.WindowsLinux, err = normalizeShortcut(shortcuts.WindowsLinux, false)
	if err != nil {
		return nil, err
	}
	shortcuts.Mac, err = normalizeShortcut(shortcuts.Mac, true)
	if err != nil {
		return nil, err
	}
	return json.Marshal(shortcuts)
}

// Keep configurable bindings to modified letter keys. Reserve editor, SQL
// execution and common browser shortcuts; OS/global bindings remain external.
func normalizeShortcut(input string, mac bool) (string, error) {
	parts := strings.Split(input, "+")
	if len(parts) < 2 || len(parts) > 5 {
		return "", ErrInvalid
	}
	mods := map[string]bool{}
	for _, part := range parts[:len(parts)-1] {
		var name string
		switch strings.ToLower(strings.TrimSpace(part)) {
		case "ctrl", "control":
			name = "Ctrl"
		case "cmd", "command", "meta":
			if !mac {
				return "", ErrInvalid
			}
			name = "Cmd"
		case "alt", "option":
			name = "Alt"
		case "shift":
			name = "Shift"
		default:
			return "", ErrInvalid
		}
		if mods[name] {
			return "", ErrInvalid
		}
		mods[name] = true
	}
	key := strings.ToUpper(strings.TrimSpace(parts[len(parts)-1]))
	if len(key) != 1 || key[0] < 'A' || key[0] > 'Z' || (!mods["Ctrl"] && !mods["Cmd"]) {
		return "", ErrInvalid
	}
	var normalized []string
	for _, name := range []string{"Ctrl", "Cmd", "Alt", "Shift"} {
		if mods[name] {
			normalized = append(normalized, name)
		}
	}
	binding := strings.Join(append(normalized, key), "+")
	primary := "Ctrl+"
	if mac {
		primary = "Cmd+"
	}
	for _, reserved := range []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K", "L", "N", "O", "P", "R", "S", "T", "U", "V", "W", "X", "Y", "Z", "Shift+C", "Shift+D", "Shift+F", "Shift+H", "Shift+I", "Shift+J", "Shift+K", "Shift+L", "Shift+O", "Shift+P", "Shift+T", "Shift+W", "Shift+Z"} {
		if binding == primary+reserved {
			return "", ErrInvalid
		}
	}
	return binding, nil
}
