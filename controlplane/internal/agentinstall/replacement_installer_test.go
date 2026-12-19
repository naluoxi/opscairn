package agentinstall

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

const installerOldID = "9721ce48-746b-4556-8e17-02e07710c533"

func TestReplacementCommandRequiresExactExplicitIdentity(t *testing.T) {
	service := &Service{settings: config.Enrollment{PublicURL: "https://panel.example", AgentEndpoint: "agent.example:9091"}}
	const webURL = "https://panel.example"
	ordinary := service.Command(webURL, "private-token", "private-ca")
	if strings.Contains(ordinary, "--replace-agent") {
		t.Fatal("ordinary installation can implicitly replace an identity")
	}
	replacement, err := service.ReplacementCommand(webURL, "private-token", "private-ca", installerOldID)
	if err != nil || replacement != ordinary+" --replace-agent '"+installerOldID+"'" {
		t.Fatal("replacement command did not bind the exact old identity", err)
	}
	if cmd := service.CommandWithOptions(webURL, "private-token", "private-ca", true); cmd != ordinary+" --disable-remote-update" {
		t.Fatal("ordinary installation ignored the remote update option")
	}
	if cmd, err := service.ReplacementCommandWithOptions(webURL, "private-token", "private-ca", installerOldID, true); err != nil || cmd != replacement+" --disable-remote-update" {
		t.Fatal("replacement ignored the remote update option", err)
	}
	check := exec.Command("bash", "-n")
	check.Stdin = strings.NewReader(replacement)
	if _, err := check.CombinedOutput(); err != nil {
		t.Fatal("replacement command is not valid Bash", err)
	}
	for _, invalid := range []string{"", "00000000-0000-0000-0000-000000000000", strings.ToUpper(installerOldID), "not-an-agent", installerOldID + "'; touch /tmp/forbidden"} {
		if command, err := service.ReplacementCommand(webURL, "private-token", "private-ca", invalid); err == nil || command != "" {
			t.Fatal("invalid identity produced an executable replacement command")
		}
	}
}

type installerFixture struct {
	root, state, binary, unit, trace, active string
	script                                   string
	identity                                 map[string][]byte
	previousBinary, previousUnit             []byte
}

// Exercise the real installer shell in private paths with simulated external
// commands. Agent identity validation and TLS enrollment have separate tests.
func newInstallerFixture(t *testing.T, invalidDigest bool) *installerFixture {
	t.Helper()
	root := t.TempDir()
	f := &installerFixture{
		root: root, state: filepath.Join(root, "state"), binary: filepath.Join(root, "binary/v1.0.0/opscairn-agent"),
		unit: filepath.Join(root, "systemd/opscairn-agent.service"), trace: filepath.Join(root, "trace"), active: filepath.Join(root, "active"),
		identity: make(map[string][]byte), previousBinary: []byte("previous-version-binary"),
	}
	for _, directory := range []string{f.state, filepath.Dir(f.binary), filepath.Dir(f.unit), filepath.Join(root, "run-systemd"), filepath.Join(root, "proc/1"), filepath.Join(root, "commands")} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"agent-state.json", "agent-state-client-cert.pem", "agent-state-client-key.pem", "agent-state-ca.pem"} {
		f.identity[name] = []byte("preserve-old-" + name)
		fixtureWrite(t, filepath.Join(f.state, name), f.identity[name], 0600)
	}
	if err := os.Symlink("/lib/systemd/systemd", filepath.Join(root, "proc/1/exe")); err != nil {
		t.Fatal(err)
	}
	f.previousUnit = []byte(fmt.Sprintf(`[Unit]
Description=OpsCairn Agent
Wants=network-online.target
After=network-online.target

[Service]
Type=simple
User=root
WorkingDirectory=%[1]s
ExecStart=%[2]s --endpoint isolated.invalid:9091 --state %[1]s/agent-state.json
Restart=on-failure
RestartSec=5
UMask=0077

[Install]
WantedBy=multi-user.target
`, f.state, f.binary))
	fixtureWrite(t, f.binary, f.previousBinary, 0755)
	fixtureWrite(t, f.unit, f.previousUnit, 0644)
	fixtureWrite(t, f.active, []byte("active"), 0600)
	fixtureWrite(t, filepath.Join(root, "enabled"), []byte("enabled"), 0600)
	// Shadow the first manager so a missing tool can never trigger a host install.
	fixtureWrite(t, filepath.Join(root, "commands/apk"), []byte("#!/bin/sh\nexit 1\n"), 0755)
	// A real sync flushes unrelated runner writes, including concurrent CI builds.
	fixtureWrite(t, filepath.Join(root, "commands/sync"), []byte("#!/bin/sh\nexit 0\n"), 0755)
	fixtureWrite(t, filepath.Join(root, "commands/smartctl"), []byte("#!/bin/sh\necho 'smartctl 7.4'\n"), 0755)
	fixtureWrite(t, filepath.Join(root, "commands/id"), []byte("#!/bin/bash\nprintf '0\\n'\n"), 0755)
	fixtureWrite(t, filepath.Join(root, "commands/uname"), []byte("#!/bin/bash\ncase \"$1\" in -s) printf 'Linux\\n';; -m) printf 'x86_64\\n';; *) exit 1;; esac\n"), 0755)
	fixtureWrite(t, filepath.Join(root, "commands/systemctl"), []byte(`#!/bin/bash
case "$1" in
  show)
    case "$3" in
      DropInPaths) echo "DropInPaths=${TEST_DROPINS:-}" ;;
      MainPID) echo 'MainPID=123' ;;
      FragmentPath) echo "FragmentPath=$TEST_ROOT/systemd/opscairn-agent.service" ;;
      ExecStart) echo "ExecStart={ path=$TEST_ROOT/binary/v1.0.0/opscairn-agent ; }" ;;
      *) exit 1 ;;
    esac ;;
  is-system-running) printf 'running\n' ;;
  is-active) test -f "$TEST_ROOT/active" ;;
  is-enabled) test -f "$TEST_ROOT/enabled" ;;
  stop)
    printf 'stop\n' >> "$TEST_TRACE"
    rm -f "$TEST_ROOT/active"
    test "${TEST_STOP_FAIL:-0}" != 1 ;;
  start)
    printf 'start\n' >> "$TEST_TRACE"
    test "${TEST_START_FAIL:-0}" != 1 || exit 1
    if [ -d "$TEST_ROOT/proc/123" ]; then
      unit="$TEST_ROOT/systemd/opscairn-agent.service"
      set -- "$TEST_ROOT/binary/v1.0.0/opscairn-agent" --endpoint isolated.invalid:9091 --state "$TEST_STATE/agent-state.json"
      if grep -Fq -- '--disable-remote-update' "$unit"; then set -- "$@" --disable-remote-update; fi
      printf '%s\0' "$@" > "$TEST_ROOT/proc/123/cmdline"
    fi
    if [ "${TEST_START_INACTIVE:-0}" != 1 ]; then touch "$TEST_ROOT/active"; fi ;;
  enable)
    test "$#" -eq 2 && test "$2" = opscairn-agent.service || exit 1
    printf 'enable\n' >> "$TEST_TRACE"
    test "${TEST_ENABLE_FAIL:-0}" != 1 || exit 1
    touch "$TEST_ROOT/enabled" ;;
  disable) printf 'disable\n' >> "$TEST_TRACE"; rm -f "$TEST_ROOT/enabled" ;;
  daemon-reload) printf 'reload\n' >> "$TEST_TRACE" ;;
  *) exit 1 ;;
esac
`), 0755)
	fixtureWrite(t, filepath.Join(root, "commands/curl"), []byte(`#!/bin/bash
printf 'download\n' >> "$TEST_TRACE"
printf '%s\n' "$*" >> "$TEST_ROOT/requests"
printf '%s\n' "$PWD" > "$TEST_ROOT/work-path"
stat -c '%a' . > "$TEST_ROOT/work-mode"
test "${TEST_DOWNLOAD_FAIL:-0}" != 1 || exit 22
output=
while [ "$#" -gt 0 ]; do
  if [ "$1" = --output ]; then output=$2; shift; fi
  shift
done
test -n "$output" || exit 1
if [[ $output == */controlplane-ca.pem ]]; then
  echo test-ca > "$output"
  printf 200
else
  cp "$TEST_ROOT/artifact.tar.gz" "$output"
fi
`), 0755)
	fakeAgent := []byte(`#!/bin/bash
case "$1" in
  --version) printf 'version\n' >> "$TEST_TRACE"; echo "${TEST_VERSION:-v1.0.0}"; exit 0 ;;
  --service-template-version) test "${TEST_LEGACY:-0}" != 1 || exit 2; echo 2; exit 0 ;;
  --check-identity|--check-replacement|--check-update-agent)
    echo "identity probe noise"
    echo "identity probe stderr" >&2
    printf 'check\n' >> "$TEST_TRACE"
    test "${TEST_CHECK_FAIL:-0}" != 1
    exit $? ;;
  --enroll-only) ;;
  *) exit 1 ;;
esac
replacement=false
has_token=false
while [ "$#" -gt 0 ]; do
  case "$1" in
    --replace-agent) replacement=true; shift ;;
    --token) has_token=true; shift ;;
  esac
  shift
done
if [ "$replacement" = true ]; then
  printf 'replace-enroll\n' >> "$TEST_TRACE"
  mkdir -m 700 "$TEST_STATE/fixture-backup"
  for name in agent-state.json agent-state-client-cert.pem agent-state-client-key.pem agent-state-ca.pem; do
    mv "$TEST_STATE/$name" "$TEST_STATE/fixture-backup/$name"
  done
  printf 'attempt-started' > "$TEST_STATE/agent-state.json.replacement-attempt.json"
  printf 'partial-new-material' > "$TEST_STATE/agent-state-client-key.pem"
elif [ "$has_token" = true ]; then
  printf 'register\n' >> "$TEST_TRACE"
  if [ "${TEST_ENROLL_FAIL:-0}" != 1 ]; then
    for name in agent-state.json agent-state-client-cert.pem agent-state-client-key.pem agent-state-ca.pem; do
      printf 'new-%s' "$name" > "$TEST_STATE/$name"
    done
  fi
else
  printf 'validate-existing\n' >> "$TEST_TRACE"
fi
test "${TEST_ENROLL_FAIL:-0}" != 1
`)
	var archive bytes.Buffer
	compressed := gzip.NewWriter(&archive)
	tarball := tar.NewWriter(compressed)
	if err := tarball.WriteHeader(&tar.Header{Name: "opscairn-agent", Mode: 0700, Size: int64(len(fakeAgent))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tarball.Write(fakeAgent); err != nil {
		t.Fatal(err)
	}
	if err := tarball.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, filepath.Join(root, "artifact.tar.gz"), archive.Bytes(), 0600)
	digest := sha256.Sum256(archive.Bytes())
	expected := hex.EncodeToString(digest[:])
	if invalidDigest {
		expected = strings.Repeat("0", 64)
	}
	service := &Service{manifest: Manifest{Version: "v1.0.0", Targets: []Target{{OS: "linux", Arch: "amd64", Filename: "fixture.tar.gz", SHA256: expected}}}}
	script, err := service.Script()
	if err != nil {
		t.Fatal(err)
	}
	replacements := []string{
		"/var/lib/opscairn-agent", f.state,
		"/usr/local/lib/opscairn-agent", filepath.Join(root, "binary"),
		"/etc/systemd/system", filepath.Join(root, "systemd"),
		"/run/systemd/system", filepath.Join(root, "run-systemd"),
		"/run/opscairn-agent-install.lock", filepath.Join(root, "install.lock"),
		"/etc/init.d", filepath.Join(root, "init.d"),
		"/etc/inittab", filepath.Join(root, "inittab"),
		"/run/openrc", filepath.Join(root, "openrc"),
		"/proc/", filepath.Join(root, "proc") + "/",
	}
	f.script = strings.NewReplacer(replacements...).Replace(string(script))
	for index := 0; index < len(replacements); index += 2 {
		if strings.Contains(f.script, replacements[index]) && replacements[index] != "/proc/" {
			t.Fatal("fixture retained a production installation path")
		}
	}
	return f
}

func fixtureWrite(t *testing.T, name string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(name, data, mode); err != nil {
		t.Fatal(err)
	}
}

func (f *installerFixture) run(t *testing.T, replacement bool, extra ...string) ([]byte, error) {
	t.Helper()
	arguments := []string{"-s", "--", "--server", "https://isolated.invalid", "--endpoint", "isolated.invalid:9091", "--token", "must-not-appear-in-installer-output", "--ca-base64", "dGVzdC1jYQ=="}
	if replacement {
		arguments = append(arguments, "--replace-agent", installerOldID)
	}
	return f.runArgs(t, arguments, extra...)
}

func (f *installerFixture) runArgs(t *testing.T, arguments []string, extra ...string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "/bin/bash", arguments...)
	command.Dir = f.root
	command.Stdin = strings.NewReader(f.script)
	command.Env = append(os.Environ(), "PATH="+filepath.Join(f.root, "commands")+":"+os.Getenv("PATH"), "BASH_ENV=", "TMPDIR=", "LC_ALL=", "LC_MESSAGES=", "LANG=zh_CN.UTF-8", "TEST_ROOT="+f.root, "TEST_STATE="+f.state, "TEST_TRACE="+f.trace)
	command.Env = append(command.Env, extra...)
	output, err := command.CombinedOutput()
	if bytes.Contains(output, []byte("must-not-appear-in-installer-output")) {
		t.Fatal("installer exposed a registration token")
	}
	return output, err
}

func (f *installerFixture) events(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(f.trace)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (f *installerFixture) assertUnchanged(t *testing.T) {
	t.Helper()
	for name, expected := range f.identity {
		content, err := os.ReadFile(filepath.Join(f.state, name))
		if err != nil || !bytes.Equal(content, expected) {
			t.Fatalf("installer changed preserved identity %s: %v", name, err)
		}
	}
	for name, expected := range map[string][]byte{f.binary: f.previousBinary, f.unit: f.previousUnit} {
		content, err := os.ReadFile(name)
		if err != nil || !bytes.Equal(content, expected) {
			t.Fatal("installer changed a previous installation before admission", err)
		}
	}
}

func TestInstallerReplacementAdmissionPrecedesStoppingService(t *testing.T) {
	for _, name := range []string{"download-failure", "hash-failure", "version-mismatch", "identity-check-failure"} {
		t.Run(name, func(t *testing.T) {
			f := newInstallerFixture(t, name == "hash-failure")
			var environment []string
			if name == "download-failure" {
				environment = append(environment, "TEST_DOWNLOAD_FAIL=1")
			}
			if name == "version-mismatch" {
				environment = append(environment, "TEST_VERSION=v0.9.0")
			}
			if name == "identity-check-failure" {
				environment = append(environment, "TEST_CHECK_FAIL=1")
			}
			output, err := f.run(t, true, environment...)
			if err == nil {
				t.Fatalf("failure injection unexpectedly installed: %s", output)
			}
			if name == "version-mismatch" {
				// Reading the version already ran the new binary.
				if !strings.Contains(f.events(t), "version\n") || !bytes.Contains(output, []byte("版本")) || bytes.Contains(output, []byte("未执行")) {
					t.Fatalf("misleading version diagnostic: %s", output)
				}
			}
			if name == "identity-check-failure" && (!bytes.Contains(output, []byte("identity probe stderr")) || !bytes.Contains(output, []byte("[错误]"))) {
				t.Fatalf("missing preflight diagnostic: %s", output)
			}
			if events := f.events(t); strings.Contains(events, "stop\n") || strings.Contains(events, "start\n") || strings.Contains(events, "replace-enroll\n") {
				t.Fatalf("admission failure changed service or identity: %s", events)
			}
			f.assertUnchanged(t)
		})
	}
}

func TestInstallerReplacementFailurePreservesEvidenceAndStopsRetiredService(t *testing.T) {
	f := newInstallerFixture(t, false)
	if output, err := f.run(t, true, "TEST_ENROLL_FAIL=1"); err == nil || !strings.Contains(string(output), "服务保持停止") {
		t.Fatalf("replacement failure lacks an honest stopped-service result: %s (%v)", output, err)
	}
	events := f.events(t)
	if !strings.Contains(events, "check\nstop\nreplace-enroll\n") || strings.Contains(events, "start\n") || strings.Contains(events, "enable\n") {
		t.Fatalf("replacement failure revived the retired service: %s", events)
	}
	if _, err := os.Stat(f.active); !os.IsNotExist(err) {
		t.Fatal("replacement failure left the service active")
	}
	for name, expected := range f.identity {
		content, err := os.ReadFile(filepath.Join(f.state, "fixture-backup", name))
		if err != nil || !bytes.Equal(content, expected) {
			t.Fatal("replacement rollback discarded an identity backup", err)
		}
	}
	for name, expected := range map[string][]byte{f.binary: f.previousBinary, f.unit: f.previousUnit} {
		content, err := os.ReadFile(name)
		if err != nil || !bytes.Equal(content, expected) {
			t.Fatal("replacement rollback did not restore installation structure", err)
		}
	}
	for _, name := range []string{"agent-state.json.replacement-attempt.json", "agent-state-client-key.pem"} {
		if _, err := os.Stat(filepath.Join(f.state, name)); err != nil {
			t.Fatal("replacement rollback removed partial new material or receipt", err)
		}
	}
}

func TestOrdinaryReinstallPreservesIdentityAndRestoresServiceOnValidationFailure(t *testing.T) {
	for _, failValidation := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "validation-failure"}[failValidation], func(t *testing.T) {
			f := newInstallerFixture(t, false)
			var environment []string
			if failValidation {
				environment = append(environment, "TEST_ENROLL_FAIL=1")
			}
			output, err := f.run(t, false, environment...)
			if (err != nil) != failValidation {
				t.Fatalf("unexpected reinstall outcome: %s (%v)", output, err)
			}
			events := f.events(t)
			if strings.Contains(events, "register\n") || strings.Contains(events, "replace-enroll\n") || !strings.Contains(events, "check\nstop\nvalidate-existing\n") {
				t.Fatalf("ordinary reinstall did not only validate the saved identity: %s", events)
			}
			for name, expected := range f.identity {
				content, err := os.ReadFile(filepath.Join(f.state, name))
				if err != nil || !bytes.Equal(content, expected) {
					t.Fatal("ordinary reinstall changed an identity", err)
				}
			}
			if _, err := os.Stat(f.active); err != nil {
				t.Fatal("ordinary reinstall did not preserve the original active state", err)
			}
			if failValidation {
				f.assertUnchanged(t)
				if !strings.HasSuffix(events, "stop\nstart\n") {
					t.Fatalf("ordinary rollback did not restart the previous service: %s", events)
				}
			}
		})
	}
}

func TestInstallerStopFailurePreservesIdentityAndRespectsReplacementMode(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "replacement"}[replacement], func(t *testing.T) {
			f := newInstallerFixture(t, false)
			if output, err := f.run(t, replacement, "TEST_STOP_FAIL=1"); err == nil {
				t.Fatalf("failed stop unexpectedly continued installation: %s", output)
			}
			events := f.events(t)
			if strings.Contains(events, "replace-enroll\n") || strings.Contains(events, "validate-existing\n") || strings.Contains(events, "register\n") || strings.Contains(events, "enable\n") {
				t.Fatalf("failed stop continued into enrollment or installation: %s", events)
			}
			f.assertUnchanged(t)
			_, activeErr := os.Stat(f.active)
			if replacement {
				if !os.IsNotExist(activeErr) || strings.Contains(events, "start\n") {
					t.Fatalf("replacement stop failure revived the retired service: %s", events)
				}
			} else if activeErr != nil || !strings.HasSuffix(events, "stop\nstop\nstart\n") {
				t.Fatalf("ordinary stop failure did not restore the previous active service: %s (%v)", events, activeErr)
			}
		})
	}
}

func TestInstallerStopsExistingInactiveUnitBeforeIdentityOperation(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "replacement"}[replacement], func(t *testing.T) {
			f := newInstallerFixture(t, false)
			if err := os.Remove(f.active); err != nil {
				t.Fatal(err)
			}
			if output, err := f.run(t, replacement, "TEST_ENROLL_FAIL=1"); err == nil {
				t.Fatalf("validation failure unexpectedly succeeded: %s", output)
			}
			events := f.events(t)
			operation := "validate-existing"
			if replacement {
				operation = "replace-enroll"
			}
			if !strings.Contains(events, "check\nstop\n"+operation+"\n") || strings.Contains(events, "start\n") || strings.Contains(events, "enable\n") {
				t.Fatalf("inactive managed unit was not explicitly stopped: %s", events)
			}
			if _, err := os.Stat(f.active); !os.IsNotExist(err) {
				t.Fatal("failed operation started a previously inactive service")
			}
		})
	}
}

func TestInstallerWorkspaceSelectionAndCleanup(t *testing.T) {
	for _, test := range []struct {
		name, override string
		fail           bool
		setgid         bool
	}{
		{name: "cwd"},
		{name: "explicit-relative-override", override: "other work dir"},
		{name: "setgid-parent", override: "setgid", setgid: true},
		{name: "failed-download", fail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newInstallerFixture(t, false)
			parent := f.root
			var environment []string
			if test.override != "" {
				parent = filepath.Join(f.root, test.override)
				if err := os.Mkdir(parent, 0700); err != nil {
					t.Fatal(err)
				}
				if test.setgid {
					if err := os.Chmod(parent, 0700|os.ModeSetgid); err != nil {
						t.Fatal(err)
					}
				}
				environment = append(environment, "TMPDIR="+test.override)
			}
			untouched := filepath.Join(parent, ".opscairn-agent.keep", "existing")
			if err := os.Mkdir(filepath.Dir(untouched), 0700); err != nil {
				t.Fatal(err)
			}
			fixtureWrite(t, untouched, []byte("existing file"), 0600)
			if test.fail {
				environment = append(environment, "TEST_DOWNLOAD_FAIL=1")
			}
			if output, err := f.run(t, false, environment...); (err != nil) != test.fail {
				t.Fatalf("unexpected installer result: %s (%v)", output, err)
			}
			work := assertInstallerWorkspaceRemoved(t, f)
			if filepath.Dir(work) != parent || !strings.HasPrefix(filepath.Base(work), ".opscairn-agent.") {
				t.Fatalf("installer did not create a private subdirectory under %q: %q", parent, work)
			}
			if content, err := os.ReadFile(untouched); err != nil || string(content) != "existing file" {
				t.Fatalf("installer changed an existing file: %v", err)
			}
		})
	}
}

func assertInstallerWorkspaceRemoved(t *testing.T, f *installerFixture) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.root, "work-path"))
	if err != nil {
		t.Fatal(err)
	}
	work := strings.TrimSuffix(string(raw), "\n")
	if mode, err := os.ReadFile(filepath.Join(f.root, "work-mode")); err != nil || string(mode) != "700\n" {
		t.Fatalf("installer workspace mode = %q (%v)", mode, err)
	}
	if _, err := os.Stat(work); !os.IsNotExist(err) {
		t.Fatalf("installer workspace was not cleaned: %q (%v)", work, err)
	}
	return work
}

func TestInstallerWorkspaceProbeRejectsBeforeDownloading(t *testing.T) {
	for _, failure := range []string{"missing-override", "execution-denied", "no-systemd"} {
		t.Run(failure, func(t *testing.T) {
			f := newInstallerFixture(t, false)
			var environment []string
			message := "请切换到可写且允许执行的目录"
			switch failure {
			case "missing-override":
				environment = append(environment, "TMPDIR="+filepath.Join(f.root, "missing"))
			case "execution-denied":
				fixtureWrite(t, filepath.Join(f.root, "commands/chmod"), []byte(`#!/bin/bash
if [ "$2" = ./.exec-probe ]; then exec /bin/chmod 600 "$2"; fi
exec /bin/chmod "$@"
`), 0755)
			case "no-systemd":
				if err := os.Remove(filepath.Join(f.root, "run-systemd")); err != nil {
					t.Fatal(err)
				}
				message = "systemd 服务管理器不可用"
			}
			if output, err := f.run(t, false, environment...); err == nil || !strings.Contains(string(output), message) {
				t.Fatalf("expected early diagnostic %q: %s (%v)", message, output, err)
			}
			if _, err := os.Stat(f.trace); !os.IsNotExist(err) {
				t.Fatalf("preflight failure proceeded to download, enrollment or service mutation: %v", err)
			}
			if work, err := filepath.Glob(filepath.Join(f.root, ".opscairn-agent.*")); err != nil || len(work) != 0 {
				t.Fatalf("preflight left installer work directories: %v (%v)", work, err)
			}
			f.assertUnchanged(t)
		})
	}
}

func TestInstallerServiceFailureKeepsNewIdentityForReinstall(t *testing.T) {
	for _, test := range []struct {
		failure, diagnostic string
	}{
		{"TEST_ENABLE_FAIL=1", "无法启用 Agent 服务"},
		{"TEST_START_FAIL=1", "无法启动 Agent 服务"},
		{"TEST_START_INACTIVE=1", "Agent 服务未运行"},
	} {
		t.Run(test.failure, func(t *testing.T) {
			f := newInstallerFixture(t, false)
			for file := range f.identity {
				if err := os.Remove(filepath.Join(f.state, file)); err != nil {
					t.Fatal(err)
				}
			}
			for _, file := range []string{f.binary, f.unit, f.active, filepath.Join(f.root, "enabled")} {
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
			}
			output, err := f.run(t, false, test.failure)
			if err == nil || !strings.Contains(string(output), test.diagnostic) || !strings.Contains(string(output), "身份已保留") || strings.Contains(string(output), "Agent 服务已启动") {
				t.Fatalf("service failure did not report the result accurately: %s (%v)", output, err)
			}
			assertInstallerWorkspaceRemoved(t, f)
			for _, file := range []string{f.binary, f.unit, f.active, filepath.Join(f.root, "enabled")} {
				if _, err := os.Stat(file); !os.IsNotExist(err) {
					t.Fatalf("failed fresh installation left %q (%v)", file, err)
				}
			}
			for file := range f.identity {
				if content, err := os.ReadFile(filepath.Join(f.state, file)); err != nil || string(content) != "new-"+file {
					t.Fatalf("service rollback discarded newly enrolled %q (%v)", file, err)
				}
			}
			if output, err := f.run(t, false); err != nil || !strings.Contains(string(output), "Agent 服务已启动") {
				t.Fatalf("reinstall failed to start with preserved identity: %s (%v)", output, err)
			}
			assertInstallerWorkspaceRemoved(t, f)
			if events := f.events(t); strings.Count(events, "register\n") != 1 ||
				!strings.HasSuffix(events, "validate-existing\nreload\nenable\nstart\n") {
				t.Fatalf("reinstall did not validate the saved identity and enable/start separately: %s", events)
			}
		})
	}
}

func TestInstallerRejectsUnavailableManagersAndUnknownBootBeforeChanges(t *testing.T) {
	for _, tc := range []struct {
		name, executable, inittab, diagnostic string
	}{
		{"openrc through busybox", "/bin/busybox", "::sysinit:/sbin/openrc sysinit\n", "使用 OpenRC"},
		{"openrc pid1", "/sbin/openrc-init", "", "使用 OpenRC"},
		{"procd unavailable", "/sbin/procd", "", "procd 服务管理器不可用"},
		{"unrecognized busybox layout", "/bin/busybox", "::sysinit:/etc/rc.d/start\n", "不支持此 BusyBox init 的 rcS/rcK 启动规则"},
		{"unrecognized init", "/sbin/runit", "", "不支持当前 Linux 服务管理器"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInstallerFixture(t, false)
			pid1 := filepath.Join(f.root, "proc/1/exe")
			if err := os.Remove(pid1); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tc.executable, pid1); err != nil {
				t.Fatal(err)
			}
			fixtureWrite(t, filepath.Join(f.root, "inittab"), []byte(tc.inittab), 0600)
			if output, err := f.run(t, false); err == nil || !strings.Contains(string(output), tc.diagnostic) {
				t.Fatalf("expected %q before changes: %s (%v)", tc.diagnostic, output, err)
			}
			if _, err := os.Stat(f.trace); !os.IsNotExist(err) {
				t.Fatalf("ambiguous init reached installation mutation: %v", err)
			}
			if _, err := os.Stat(filepath.Join(f.root, "install.lock")); !os.IsNotExist(err) {
				t.Fatalf("ambiguous init created the installer lock: %v", err)
			}
		})
	}
}

func TestInstallerRecognizesBuildrootServiceLoops(t *testing.T) {
	for _, tc := range []struct {
		name, separator, stopGlob string
		recognized                bool
	}{
		{"buildroot", " ;do", "S??*", true},
		{"compact", "; do", "S??*", true},
		{"different shutdown pattern", " ;do", "K??*", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInstallerFixture(t, true)
			pid1 := filepath.Join(f.root, "proc/1/exe")
			if err := os.Remove(pid1); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/bin/busybox", pid1); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(f.unit); err != nil {
				t.Fatal(err)
			}
			initDir := filepath.Join(f.root, "init.d")
			if err := os.Mkdir(initDir, 0755); err != nil {
				t.Fatal(err)
			}
			fixtureWrite(t, filepath.Join(f.root, "inittab"), []byte("::sysinit:"+initDir+"/rcS\n::shutdown:"+initDir+"/rcK\n"), 0644)
			fixtureWrite(t, filepath.Join(initDir, "rcS"), []byte("for i in "+initDir+"/S??*"+tc.separator+"\n"), 0755)
			fixtureWrite(t, filepath.Join(initDir, "rcK"), []byte("for i in $(ls -r "+initDir+"/"+tc.stopGlob+")"+tc.separator+"\n"), 0755)

			output, err := f.run(t, false)
			want := "不支持此 BusyBox init 的 rcS/rcK 启动规则"
			if tc.recognized {
				// An invalid fixture package stops installation after init detection.
				want = "Agent 安装包校验失败"
			}
			if err == nil || !strings.Contains(string(output), want) {
				t.Fatalf("wanted %q, got %s (%v)", want, output, err)
			}
		})
	}
}

func TestInstallerOutputLocaleAndRedirection(t *testing.T) {
	for _, tc := range []struct {
		name           string
		env            []string
		want, unwanted string
	}{
		{"Chinese", []string{"LANG=zh_TW.UTF-8"}, "[完成] Agent 服务已启动", "[OK]"},
		{"English fallback", []string{"LANG=fr_FR.UTF-8"}, "[OK] Agent service started", "[完成]"},
		{"messages over lang", []string{"LANG=C", "LC_MESSAGES=zh_CN.UTF-8"}, "[完成] Agent 服务已启动", "[OK]"},
		{"all over messages", []string{"LC_MESSAGES=zh_CN.UTF-8", "LC_ALL=C"}, "[OK] Agent service started", "[完成]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInstallerFixture(t, false)
			output, err := f.run(t, false, tc.env...)
			text := string(output)
			if err != nil || !strings.Contains(text, tc.want) || !strings.Contains(text, "Linux / amd64  |  systemd") {
				t.Fatalf("output: %v: %s", err, text)
			}
			for _, unwanted := range []string{tc.unwanted, "identity probe", "\x1b", "/__", "----"} {
				if strings.Contains(text, unwanted) {
					t.Fatalf("unexpected %q: %s", unwanted, text)
				}
			}
			for _, stage := range []string{"[1/3]", "[2/3]", "[3/3]"} {
				if strings.Count(text, stage) != 1 {
					t.Fatalf("missing or repeated step: %s", text)
				}
			}
		})
	}
}

func TestInstallerScopesProxiesToReleaseAssets(t *testing.T) {
	const proxy = "http://127.0.0.1:7890"
	const prefix = "https://mirror.example/path/"
	const url = "https://github.com/naluoxi/opscairn/releases/download/v1.0.0/fixture.tar.gz"
	f := newInstallerFixture(t, false)
	args := []string{"-s", "--", "--server", "https://isolated.invalid", "--endpoint", "isolated.invalid:9091",
		"--token", "private-test-token", "--replace-agent", installerOldID, "--ghproxy", prefix, "--proxy", proxy}
	if out, err := f.runArgs(t, args); err != nil {
		t.Fatalf("replacement: %v: %s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(f.root, "requests"))
	if err != nil {
		t.Fatal(err)
	}
	requests := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(requests) != 2 || strings.Contains(string(data), "private-test-token") ||
		!strings.HasSuffix(requests[0], " https://isolated.invalid/api/agent/ca.pem") ||
		strings.Contains(requests[0], proxy) || strings.Contains(requests[0], prefix) ||
		!strings.Contains(requests[1], "--proxy "+proxy+" ") || !strings.Contains(requests[1], " "+prefix+url) ||
		strings.Contains(requests[1], "isolated.invalid") {
		t.Fatalf("unexpected CA or package request: %s", data)
	}
}

func TestInstallerDevelopmentPackage(t *testing.T) {
	dir := t.TempDir()
	asset := "fixture.tar.gz"
	fixtureWrite(t, filepath.Join(dir, asset), []byte("test package"), 0600)
	for _, source := range []string{"", "relative", dir} {
		cmd := exec.Command("bash", "-c", installerOutput+"\n"+packageDownload+"\n"+`
set -euo pipefail
curl() { echo unexpected-request; exit 1; }
download_package ""
`)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "OPSCAIRN_AGENT_DIR=" + source, "work=" + t.TempDir(), "asset=" + asset}
		out, err := cmd.CombinedOutput()
		if (err == nil) != (source == dir) || strings.Contains(string(out), "unexpected-request") {
			t.Fatalf("local package from %q: %v: %s", source, err, out)
		}
	}
}
