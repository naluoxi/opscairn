package agentinstall

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Only the test's fake package manager and the two platform probes are on PATH.
func TestLinuxBootstrapWithoutBash(t *testing.T) {
	script, err := (&Service{}).Script()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, action string }{
		{"apk", "add --no-cache bash"}, {"apt-get", "install -y --no-install-recommends bash"},
		{"dnf", "-y install bash"}, {"yum", "-y install bash"},
		{"zypper", "--non-interactive install --no-recommends bash"},
		{"pacman", "-S --needed --noconfirm bash"}, {"opkg", "install bash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			fixtureWrite(t, filepath.Join(dir, "id"), []byte("#!/bin/sh\necho 0\n"), 0755)
			fixtureWrite(t, filepath.Join(dir, "uname"), []byte("#!/bin/sh\necho Linux\n"), 0755)
			fixtureWrite(t, filepath.Join(dir, tc.name), []byte(`#!/bin/sh
echo "package log: $*"
if [ "$1" != update ]; then /bin/mv "$PATH/installed" "$PATH/bash"; fi
`), 0755)
			fixtureWrite(t, filepath.Join(dir, "installed"), []byte(`#!/bin/sh
[ "$1" = -s ] && [ "$2" = -- ] && [ "$6" = "$SECRET" ] || exit 2
read -r header
[ "$header" = '#!/bin/bash' ] || exit 3
echo payload
`), 0755)
			run := func(body string, args ...string) (string, error) {
				cmd := exec.Command("/bin/sh", append([]string{"-s", "--"}, args...)...)
				cmd.Env = []string{"PATH=" + dir, "SECRET=token with ' quotes", "LANG=C"}
				cmd.Stdin = strings.NewReader(body)
				out, err := cmd.CombinedOutput()
				return string(out), err
			}
			args := []string{"--server", "https://example.org", "--token", "token with ' quotes"}
			prefix, _, ok := strings.Cut(string(script), "\nOPSCAIRN_BASH_INSTALLER\n")
			if !ok {
				t.Fatal("missing payload terminator")
			}
			if out, err := run(prefix, args...); err == nil || strings.Contains(out, "package log:") {
				t.Fatalf("truncated script ran: %v %s", err, out)
			}
			if out, err := run(string(script), "--uninstall"); err == nil || strings.Contains(out, "package log:") {
				t.Fatalf("uninstall attempted provisioning: %v %s", err, out)
			}
			out, err := run(string(script), args...)
			if err != nil || !strings.Contains(out, "package log: "+tc.action) || !strings.Contains(out, "payload") || strings.Contains(out, "token with") {
				t.Fatalf("bootstrap: %v %s", err, out)
			}
		})
	}
}

func TestLinuxDependencyFailures(t *testing.T) {
	for _, required := range []bool{true, false} {
		t.Run(map[bool]string{true: "required", false: "optional"}[required], func(t *testing.T) {
			f := newInstallerFixture(t, false)
			fixtureWrite(t, f.trace, nil, 0600)
			dir := filepath.Join(f.root, "commands")
			// Prevent the host's managers and /opt from influencing the test.
			f.script = strings.ReplaceAll(f.script, "manager=$(package_manager)", "manager=apk")
			f.script = strings.ReplaceAll(f.script, "/opt/", f.root+"/opt/")
			fixtureWrite(t, filepath.Join(dir, "apk"), []byte("#!/bin/sh\necho \"package error: $*\" >&2\nexit 1\n"), 0755)
			fixtureWrite(t, filepath.Join(dir, "smartctl"), []byte("#!/bin/sh\necho 'smartctl 7.2'\n"), 0755)
			if required {
				fixtureWrite(t, filepath.Join(dir, "flock"), []byte("#!/bin/sh\nexit 1\n"), 0755)
			}
			out, err := f.run(t, false, "LC_ALL=C")
			if !strings.Contains(string(out), "package error: add --no-cache") {
				t.Fatalf("package output lost: %v %s", err, out)
			}
			if required {
				if err == nil || strings.Contains(f.events(t), "download") {
					t.Fatalf("continued despite missing flock: %s", out)
				}
				f.assertUnchanged(t)
			} else if err != nil || !strings.Contains(string(out), "smartctl 7.3+ unavailable") || !strings.Contains(string(out), "Agent service started") {
				t.Fatalf("optional dependency: %v %s", err, out)
			}
		})
	}
}

func TestLinuxDependencyCollectionUnderNounset(t *testing.T) {
	// Exercise the actual dependency scan without touching system package managers.
	// The system Bash on macOS also covers pre-4.4 empty-array expansion.
	cmd := exec.Command("bash", "-euc", linuxDependencies+`
manager=apt-get
ca_base64=
init_kind=systemd
installed=no
command() {
  if [[ $installed = no && ( $2 = install || $2 = stat || $2 = cmp ) ]]; then return 1; fi
  return 0
}
flock() { return 0; }
tar() { return 0; }
install_packages() {
  [[ $installed = no && $# = 2 && $1 = coreutils && $2 = diffutils ]] || return 1
  installed=yes
}
fail() { echo "$2" >&2; exit 1; }
ensure_linux_tools
[[ $installed = yes ]]
ensure_linux_tools
`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dependency collection: %v %s", err, out)
	}
}

func TestLinuxBashPayloadSyntax(t *testing.T) {
	body, err := (&Service{}).Script()
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(body), "<<'OPSCAIRN_BASH_INSTALLER'\n")
	if !ok {
		t.Fatal("missing Bash payload")
	}
	payload, _, ok := strings.Cut(rest, "\nOPSCAIRN_BASH_INSTALLER\n")
	if !ok {
		t.Fatal("unterminated Bash payload")
	}
	for shell, script := range map[string]string{"sh": string(body), "bash": payload} {
		cmd := exec.Command(shell, "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s syntax: %v %s", shell, err, out)
		}
	}
}
