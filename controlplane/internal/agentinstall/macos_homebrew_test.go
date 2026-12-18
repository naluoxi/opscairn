package agentinstall

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the rendered installer with isolated Homebrew prefixes. Even on
// macOS these tests must not invoke the host's brew, smartctl or sudo.
func TestMacOSHomebrew(t *testing.T) {
	full := string((&Service{}).MacOSScript(nil))
	start := strings.Index(full, "as_brew_user() (")
	end := strings.Index(full, "valid_update_argument() {")
	if start < 0 || end < start {
		t.Fatal("missing Homebrew helpers")
	}
	for _, tc := range []struct {
		name, prefix, current, uid, sudoUID, owner, expected string
	}{
		{"Apple Silicon", "arm", "", "501", "", "501:755", "install"},
		{"Intel", "intel", "7.2", "501", "", "501:755", "upgrade"},
		{"current", "arm", "7.3", "501", "", "501:755", "skip"},
		{"future", "intel", "8.0", "501", "", "501:755", "skip"},
		{"daemon", "arm", "6.6", "0", "501", "501:755", "upgrade"},
		{"direct root", "arm", "", "0", "", "501:755", "warn"},
		{"no root brew", "arm", "", "0", "0", "0:755", "warn"},
		{"foreign owner", "intel", "", "501", "", "502:755", "warn"},
		{"unsafe permissions", "arm", "", "501", "", "501:777", "warn"},
		{"no Homebrew", "", "", "501", "", "501:755", "warn"},
		{"brew failure", "intel", "broken", "501", "", "501:755", "warn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, tc.prefix, "bin")
			if err := os.MkdirAll(bin, 0755); err != nil {
				t.Fatal(err)
			}
			fixtureWrite(t, filepath.Join(bin, "brew"), []byte(`#!/bin/bash
[ "$uid" != 0 ] || [ "$DROPPED" = 501 ] || { echo UNSAFE >> "$TRACE"; exit 1; }
case "$*" in
  "list --versions smartmontools") exit 0 ;;
  "install --formula smartmontools"|"upgrade --formula smartmontools") ;;
  *) echo BADARGS >> "$TRACE"; exit 1 ;;
esac
echo "$1" >> "$TRACE"
echo 'formula output'
if [ "$CURRENT" = broken ]; then exit 2; fi
cp "$FIXTURE" "${0%/*}/smartctl"
`), 0755)
			tool := `#!/bin/bash
[ "$uid" != 0 ] || [ "$DROPPED" = 501 ] || { echo UNSAFE >> "$TRACE"; exit 1; }
[ "$*" = --version ] || exit 1
echo smartctl `
			fixtureWrite(t, filepath.Join(dir, "tool"), []byte(tool+"7.5\n"), 0755)
			if tc.current != "" {
				fixtureWrite(t, filepath.Join(bin, "smartctl"), []byte(tool+tc.current+"\n"), 0755)
			}
			script := strings.NewReplacer("/opt/homebrew", "$ROOT/arm", "/usr/local", "$ROOT/intel",
				"/usr/bin/sudo", "fake_sudo", "/usr/bin/arch", "fake_arch").Replace(full[start:end])
			cmd := exec.Command("/bin/bash", "-p", "-s")
			cmd.Env = []string{"PATH=/usr/bin:/bin", "ROOT=" + dir, "FIXTURE=" + filepath.Join(dir, "tool"), "PREFIX=" + tc.prefix,
				"uid=" + tc.uid, "SUDO_UID=" + tc.sudoUID, "OWNER=" + tc.owner, "CURRENT=" + tc.current, "TRACE=" + filepath.Join(dir, "trace")}
			cmd.Stdin = strings.NewReader(`set -euo pipefail
stat() { printf '%s\n' "$OWNER"; }
message() { echo "$2"; }
fake_arch() {
  case "$PREFIX:$1" in
    arm:-arm64|intel:-x86_64) shift; "$@" ;;
    *) echo BADARGS >> "$TRACE"; return 1 ;;
  esac
}
fake_sudo() {
  [ "$1 $2 $3 $4 $5" = "-n -H -u #501 --" ] || return 1
  shift 5
  DROPPED=501 "$@"
}
` + script + `
ensure_smartmontools || echo "warn"
echo continued
`)
			out, err := cmd.CombinedOutput()
			trace, _ := os.ReadFile(filepath.Join(dir, "trace"))
			if err != nil || !strings.Contains(string(out), "continued") || strings.Contains(string(trace), "UNSAFE") || strings.Contains(string(trace), "BADARGS") {
				t.Fatalf("%v: %s, trace %q", err, out, trace)
			}
			if strings.Contains(string(out), "warn") != (tc.expected == "warn") {
				t.Fatalf("unexpected optional dependency status: %s", out)
			}
			if tc.expected == "install" || tc.expected == "upgrade" || tc.current == "broken" {
				if !strings.Contains(string(out), "formula output") || (tc.current != "broken" && strings.TrimSpace(string(trace)) != tc.expected) {
					t.Fatalf("unexpected brew output %s, trace %q", out, trace)
				}
			} else if len(trace) != 0 {
				t.Fatalf("unexpected brew invocation %q", trace)
			}
		})
	}
}
