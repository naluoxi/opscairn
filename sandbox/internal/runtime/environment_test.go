package runtime

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/proto/workspace"
)

func TestEnvironmentValidation(t *testing.T) {
	if !validEnvironment(nil) || !validEnvironment(map[string]string{
		strings.Repeat("A", 64): strings.Repeat("x", 4096), "_mixed_123": "", "https_proxy": "http://proxy.invalid:8080",
	}) {
		t.Fatal("valid environment was rejected")
	}
	tooMany := map[string]string{}
	for i := range 65 {
		tooMany[fmt.Sprintf("KEY_%d", i)] = ""
	}
	for _, env := range []map[string]string{
		tooMany,
		{"": "x"}, {"0": "x"}, {"X=Y": "x"}, {"a\nb": "x"}, {"a-b": "x"},
		{strings.Repeat("A", 65): "x"}, {"X": "a\x00b"}, {"X": strings.Repeat("a", 4097)},
		{"A": strings.Repeat("a", 4096), "B": strings.Repeat("b", 4096),
			"C": strings.Repeat("c", 4096), "D": strings.Repeat("d", 4096)},
	} {
		if validEnvironment(env) {
			t.Fatal("invalid env accepted")
		}
	}
	for _, name := range []string{"EXECD_ACCESS_TOKEN", "execd_envs", "EXECD_INIT_AUTH", "OPENSANDBOX_EGRESS_MODE",
		"OPSCAIRN_SANDBOX_TOKEN", "LD_PRELOAD", "BASH_ENV", "PATH", "TMPDIR", "HOME", "JUPYTER_TOKEN"} {
		cfg := Config{Endpoint: "https://example.invalid", APIKey: "test", Image: "fixture", Env: map[string]string{name: "private-marker"}}
		if _, err := New(cfg, t.TempDir()); err == nil || strings.Contains(err.Error(), "private-marker") {
			t.Fatal("reserved key accepted or value disclosed", name)
		}
	}
}

func TestEnvironmentUsesOnlyLocalPresetsOnEveryCreate(t *testing.T) {
	t.Setenv("INHERITED_TEST", "must-not-escape")
	f := newFixture(t)
	dir := t.TempDir()
	presets := map[string]string{"HTTPS_PROXY": "http://proxy.invalid:4444", "NO_PROXY": "localhost", "LABEL": "$(HOME) $x $$"}
	f.config.Env = maps.Clone(presets)
	m := f.manager(dir)
	id := randomID()
	for i := range 2 {
		f.config.Env["LABEL"] = "not-yet-applied"
		if _, err := m.Execute(t.Context(), workspace.Request{WorkspaceID: id, Tool: "workspace_execute_shell", Command: "fixture"}, nil); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		env := maps.Clone(f.req.Env)
		f.mu.Unlock()
		if env["EXECD_ACCESS_TOKEN"] == "" || env["TMPDIR"] != "/dev/shm" {
			t.Fatal("missing reserved settings")
		}
		delete(env, "EXECD_ACCESS_TOKEN")
		delete(env, "TMPDIR")
		if !maps.Equal(env, presets) {
			t.Fatal("unexpected environment in sandbox create request")
		}
		data, err := os.ReadFile(filepath.Join(dir, "workspaces.json"))
		if err != nil || strings.Contains(string(data), "proxy.invalid") {
			t.Fatal("journal missing or contains a local preset")
		}
		if i == 0 {
			presets["LABEL"] = "updated"
			f.config.Env = maps.Clone(presets)
			m = f.manager(dir)
		}
	}
	if f.creates != 2 || len(f.mounts) != 1 {
		t.Fatal("expected two runtimes and one persistent volume")
	}
}

func TestKubernetesEnvironmentValuesRemainLiteral(t *testing.T) {
	env := map[string]string{}
	applyEnvironment(env, map[string]string{"LABEL": "$(HOME) $x $$"}, false)
	if env["LABEL"] != "$$(HOME) $$x $$$$" {
		t.Fatal("pod env interpolation was not escaped")
	}
}
