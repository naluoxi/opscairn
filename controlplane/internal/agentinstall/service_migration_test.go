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
	fixtureWrite(t, filepath.Join(proc, "stat"), []byte("123 (opscairn-agent) S "+strings.Repeat("0 ", 18)+"456\n"), 0444)
	fixtureWrite(t, filepath.Join(proc, "status"), []byte("Uid:\t0\t0\t0\t0\n"), 0444)
	fixtureWrite(t, filepath.Join(proc, "cmdline"), []byte(f.binary+"\x00--endpoint\x00isolated.invalid:9091\x00--state\x00"+f.state+"/agent-state.json\x00"), 0600)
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
	if output, err := f.runArgs(t, args, "TEST_VERSION=v1.1.0", "LANG=C"); err != nil {
		t.Fatalf("local opt-in: %v: %s", err, output)
	}
	f.checkPreference(t, false, false)
}

func TestInstallerDoesNotMigrateLocalOverrides(t *testing.T) {
	f := newMigrationFixture(t)
	if output, err := f.migrate(t, nil, "LANG=C", "TEST_DROPINS=/etc/example.conf"); err != nil || !bytes.Contains(output, []byte("systemd overrides")) {
		t.Fatalf("manual update: %v: %s", err, output)
	}
	if body, err := os.ReadFile(f.unit); err != nil || !bytes.Equal(body, f.previousUnit) {
		t.Fatal("rewrote unit with a drop-in")
	}
	f = newMigrationFixture(t)
	f.previousUnit = append(f.previousUnit, []byte("# custom directive\n")...)
	fixtureWrite(t, f.unit, f.previousUnit, 0644)
	if output, err := f.migrate(t, nil, "LANG=C"); err == nil || !bytes.Contains(output, []byte("nonstandard")) {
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

func TestLinuxShortUpdateAndUninstall(t *testing.T) {
	f := newMigrationFixture(t)
	args := []string{"-s", "--", "--server", "https://isolated.invalid", "--update-agent", installerOldID}
	if out, err := f.runArgs(t, args, "TEST_VERSION=v1.1.0", "LANG=C"); err != nil {
		t.Fatalf("short update: %v: %s", err, out)
	}
	f.checkPreference(t, false, false)
	if out, err := f.runArgs(t, args, "TEST_VERSION=v1.1.0", "LANG=C"); err == nil || !bytes.Contains(out, []byte("not eligible")) {
		t.Fatalf("duplicate update: %v: %s", err, out)
	}
	if out, err := f.runArgs(t, []string{"-s", "--", "--uninstall"}); err != nil {
		t.Fatalf("short uninstall: %v: %s", err, out)
	}
	for _, path := range []string{f.unit, f.binary} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed: %v", path, err)
		}
	}
	for name, want := range f.identity {
		if got, err := os.ReadFile(filepath.Join(f.state, name)); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("lost identity %s: %v", name, err)
		}
	}
}

func TestLinuxUpdateRejectsUnverifiedServiceBeforeStop(t *testing.T) {
	for _, name := range []string{"downgrade", "force-unbound", "wrong-arch", "wrong-version", "writable-unit", "writable-parent", "wrong-state", "non-root", "pid-reuse"} {
		t.Run(name, func(t *testing.T) {
			f := newMigrationFixture(t)
			args := []string{"-s", "--", "--server", "https://isolated.invalid", "--update-agent", installerOldID}
			switch name {
			case "downgrade":
				f.previousBinary = []byte("#!/bin/bash\necho v2.0.0\n")
				fixtureWrite(t, f.binary, f.previousBinary, 0755)
			case "force-unbound":
				args = append(args, "--force")
			case "wrong-arch":
				args = append(args, "--update-from", "v1.0.0", "--update-arch", "arm64")
			case "wrong-version":
				args = append(args, "--update-from", "v0.1.0", "--update-arch", "amd64")
			case "writable-unit":
				if err := os.Chmod(f.unit, 0664); err != nil {
					t.Fatal(err)
				}
			case "writable-parent":
				if err := os.Chmod(filepath.Dir(f.binary), 0775); err != nil {
					t.Fatal(err)
				}
			case "wrong-state":
				fixtureWrite(t, filepath.Join(f.root, "proc/123/cmdline"), []byte(f.binary+"\x00--endpoint\x00isolated.invalid:9091\x00--state\x00/unknown\x00"), 0600)
			case "non-root":
				filename := filepath.Join(f.root, "proc/123/status")
				if err := os.Chmod(filename, 0600); err != nil {
					t.Fatal(err)
				}
				fixtureWrite(t, filename, []byte("Uid:\t0\t1000\t0\t0\n"), 0600)
			case "pid-reuse":
				// Simulate a restart at the last possible pre-publication check.
				f.script = strings.Replace(f.script, "\n    begin_service_update\n", `
    sed -i 's/456/789/' "$TEST_ROOT/proc/123/stat"
    begin_service_update
`, 1)
			}
			out, err := f.runArgs(t, args, "TEST_VERSION=v1.1.0", "LANG=C")
			if err == nil {
				t.Fatalf("unexpected update: %s", out)
			}
			if name == "pid-reuse" && !bytes.Contains(out, []byte("process or configuration changed")) {
				t.Fatalf("PID reuse should fail before stop: %s", out)
			}
			if trace, err := os.ReadFile(f.trace); (!os.IsNotExist(err) && err != nil) || bytes.Contains(trace, []byte("stop")) {
				t.Fatalf("service touched: %v: %s", err, trace)
			}
			f.assertUnchanged(t)
		})
	}
}
