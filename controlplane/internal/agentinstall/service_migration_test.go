package agentinstall

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxServiceTemplates(t *testing.T) {
	script, err := assets.ReadFile("assets/linux-services.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"systemd", "sysvinit", "busybox-init", "openrc", "procd"} {
		t.Run(kind, func(t *testing.T) {
			cmd := exec.Command("bash", "-eu", "-c", string(script)+`
init_kind=$1
unit=./unit
state_dir=/var/lib/opscairn-agent
if [ "$init_kind" = procd ]; then state_dir=/etc/opscairn-agent; fi
systemctl() { echo DropInPaths=; }
for revision in 1 2; do
  for disabled in true false; do
    write_linux_unit /usr/local/lib/opscairn-agent/v1/opscairn-agent '[::1]:9091' "$revision" "$disabled" > "$unit"
    if [ "$init_kind" != systemd ]; then sh -n "$unit"; fi
    remote_disabled=false
    inspect_linux_unit
    if [ "$revision" = 2 ]; then
      grep -Fxq '# OpsCairn service template: 2' "$unit"
      [ "$disabled" = "$remote_disabled" ]
      case "$init_kind" in
        procd) grep -q 'procd_set_param respawn' "$unit" ;;
        openrc|sysvinit|busybox-init) grep -q '/stop-requested' "$unit" ;;
      esac
    else
      [ "$remote_disabled" = false ]
    fi
    echo 'touch unexpected-execution' >> "$unit"
    if inspect_linux_unit || [ -f unexpected-execution ]; then exit 1; fi
  done
done
`, "test", kind)
			cmd.Dir = t.TempDir()
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("service template: %v: %s", err, output)
			}
		})
	}
}

func newMigrationFixture(t *testing.T) *installerFixture {
	t.Helper()
	f := newInstallerFixture(t, false)
	f.previousBinary = []byte("#!/bin/bash\necho v1.0.0\n")
	fixtureWrite(t, f.binary, f.previousBinary, 0755)
	proc := filepath.Join(f.root, "proc/123")
	if err := os.Mkdir(proc, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.binary, filepath.Join(proc, "exe")); err != nil {
		t.Fatal(err)
	}
	f.script = strings.Replace(f.script, "version='v1'", "version='v1.1.0'", 1)
	return f
}

func (f *installerFixture) migrate(t *testing.T, flags []string, extra ...string) ([]byte, error) {
	t.Helper()
	args := []string{"-s", "--", "--server", "https://isolated.invalid", "--update-agent", installerOldID,
		"--update-from", "v1.0.0", "--update-arch", "amd64"}
	return f.runArgs(t, append(args, flags...), append(extra, "TEST_VERSION=v1.1.0")...)
}

func (f *installerFixture) checkPreference(t *testing.T, legacy, disabled bool) {
	t.Helper()
	body, err := os.ReadFile(f.unit)
	if err != nil || bytes.Contains(body, []byte("# OpsCairn service template: 2")) == legacy ||
		bytes.Contains(body, []byte("--disable-remote-update")) != (disabled && !legacy) {
		t.Fatalf("unexpected unit: %v\n%s", err, body)
	}
	if _, err := os.Stat(filepath.Join(f.state, "disable-remote-update")); disabled && err != nil || !disabled && !os.IsNotExist(err) {
		t.Fatalf("expected persisted disable preference %t: %v", disabled, err)
	}
}

func TestInstallerMigratesAndPreservesLocalPreference(t *testing.T) {
	f := newMigrationFixture(t)
	if output, err := f.migrate(t, []string{"--disable-remote-update"}); err != nil {
		t.Fatalf("migration: %v: %s", err, output)
	}
	f.checkPreference(t, false, true)
	for _, legacy := range []bool{false, true, false} {
		var env []string
		if legacy {
			env = []string{"TEST_LEGACY=1"}
		}
		if output, err := f.run(t, false, append(env, "TEST_VERSION=v1.1.0")...); err != nil {
			t.Fatalf("reinstall: %v: %s", err, output)
		}
		f.checkPreference(t, legacy, true)
	}
	args := []string{"-s", "--", "--server", "https://isolated.invalid", "--endpoint", "isolated.invalid:9091", "--enable-remote-update"}
	if output, err := f.runArgs(t, args, "TEST_VERSION=v1.1.0"); err != nil {
		t.Fatalf("local opt-in: %v: %s", err, output)
	}
	f.checkPreference(t, false, false)
}

func TestInstallerDoesNotMigrateLocalOverrides(t *testing.T) {
	f := newMigrationFixture(t)
	if output, err := f.migrate(t, nil, "TEST_DROPINS=/etc/example.conf"); err != nil || !bytes.Contains(output, []byte("systemd overrides")) {
		t.Fatalf("manual update: %v: %s", err, output)
	}
	if body, err := os.ReadFile(f.unit); err != nil || !bytes.Equal(body, f.previousUnit) {
		t.Fatal("rewrote unit with a drop-in")
	}
	f = newMigrationFixture(t)
	f.previousUnit = append(f.previousUnit, []byte("# custom directive\n")...)
	fixtureWrite(t, f.unit, f.previousUnit, 0644)
	if output, err := f.migrate(t, nil); err == nil || !bytes.Contains(output, []byte("nonstandard")) {
		t.Fatalf("expected refusal for locally edited service: %v: %s", err, output)
	}
	f.assertUnchanged(t)
}

func TestManualUpdateRecoversInterruptedMigration(t *testing.T) {
	for _, point := range []struct{ name, line string }{
		{"binary", `mv -f "$binary_tmp" "$binary"`},
		{"unit", "apply_linux_unit"},
	} {
		t.Run(point.name, func(t *testing.T) {
			f := newMigrationFixture(t)
			journal := filepath.Join(f.state, "update-state.json")
			fixtureWrite(t, journal, []byte("previous"), 0600)
			original := f.script
			f.script = strings.Replace(original, "\n    "+point.line+"\n", "\n    "+point.line+"\n    kill -KILL $$\n", 1)
			if output, err := f.migrate(t, []string{"--disable-remote-update"}); err == nil {
				t.Fatalf("migration was not interrupted: %s", output)
			}
			f.script = original
			if output, err := f.migrate(t, nil); err == nil || !bytes.Contains(output, []byte("--recover-service-update")) {
				t.Fatalf("rerun did not require recovery: %s", output)
			}
			args := []string{"-s", "--", "--recover-service-update"}
			if output, err := f.runArgs(t, args); err != nil {
				t.Fatalf("recovery: %v: %s", err, output)
			}
			f.assertUnchanged(t)
			f.checkPreference(t, true, false)
			if content, err := os.ReadFile(journal); err != nil || string(content) != "previous" {
				t.Fatalf("lost remote update record: %v", err)
			}
			if _, err := os.Stat(f.active); err != nil {
				t.Fatal("recovery did not restart the old service")
			}
			if output, err := f.migrate(t, nil); err != nil {
				t.Fatalf("manual update after recovery: %v: %s", err, output)
			}
			f.checkPreference(t, false, false)
			if _, err := os.Stat(journal); !os.IsNotExist(err) {
				t.Fatal("manual update left a stale update record for a different binary")
			}
		})
	}
}
