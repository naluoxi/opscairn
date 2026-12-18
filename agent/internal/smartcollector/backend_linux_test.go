package smartcollector

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestEntwareLookupKeepsServicePath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	c := new(Collector)
	want := []string{"/opt/sbin/smartctl", "/opt/bin/smartctl"}
	if got := c.smartctlPaths(); !slices.Equal(got, want) {
		t.Fatalf("unexpected Entware candidates %v", got)
	}
	system := filepath.Join(dir, "smartctl")
	if err := os.WriteFile(system, nil, 0755); err != nil {
		t.Fatal(err)
	}
	if got := c.smartctlPaths(); !slices.Equal(got, append([]string{system}, want...)) || os.Getenv("PATH") != dir {
		t.Fatalf("system smartctl lost precedence or PATH changed: %v", got)
	}
}

func TestSelectSmartctl(t *testing.T) {
	paths := []string{"/usr/sbin/smartctl", "/opt/sbin/smartctl", "/opt/bin/smartctl"}
	for _, tc := range []struct {
		name     string
		versions []string
		want     int
		code     string
	}{
		{"prefer system", []string{"7.3"}, 0, ""},
		{"DSM 6", []string{"6.6", "7.5"}, 1, ""},
		{"second Entware path", []string{"7.2", "7.1", "7.4"}, 2, ""},
		{"NVMe fallback", []string{"7.0", "6.5", ""}, 0, ""},
		{"NVMe on Entware", []string{"6.6", "7.2", ""}, 1, ""},
		{"old", []string{"6.6", "", "6.0"}, 0, "json_unsupported"},
		{"broken system", []string{"", "7.4"}, 1, ""},
		{"unavailable", []string{"", "", ""}, 0, "backend_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seen []string
			c := Collector{Run: func(_ context.Context, binary string, args ...string) ([]byte, int, bool) {
				if !slices.Equal(args, []string{"--version"}) || len(seen) >= len(tc.versions) {
					t.Fatalf("unexpected probe: %s %v", binary, args)
				}
				v := tc.versions[len(seen)]
				seen = append(seen, binary)
				if v == "" {
					return nil, -1, false
				}
				return []byte("smartctl " + v + " test\nmore output"), 0, false
			}}
			binary, line, code := c.selectSmartctl(context.Background(), paths)
			if binary != paths[tc.want] || code != tc.code || !slices.Equal(seen, paths[:len(tc.versions)]) {
				t.Fatalf("selected %q with code %q after %v", binary, code, seen)
			}
			if code == "" && line != "smartctl "+tc.versions[tc.want]+" test" {
				t.Fatalf("wrong backend version: %q", line)
			}
		})
	}
}

func TestBackendVersionCachedUntilDiscovery(t *testing.T) {
	c, now, _ := strategyFixture(t, "7.4", "NVMe")
	run, probes := c.Run, 0
	c.Run = func(ctx context.Context, binary string, args ...string) ([]byte, int, bool) {
		if args[0] == "--version" {
			probes++
		}
		return run(ctx, binary, args...)
	}
	c.Poll(t.Context())
	c.Poll(t.Context())
	if probes != 1 {
		t.Fatalf("version probes before expiry: %d", probes)
	}
	*now = now.Add(11 * time.Minute)
	c.Poll(t.Context())
	c.Refresh(t.Context())
	if probes != 3 {
		t.Fatalf("version probes after expiry and refresh: %d", probes)
	}
}

func TestTrustedSmartctlPath(t *testing.T) {
	root := t.TempDir()
	uid := uint32(os.Geteuid())
	tree := os.DirFS(root)
	volume := filepath.Join(root, "volume1")
	bin := filepath.Join(volume, "entware", "bin")
	file := filepath.Join(bin, "smartctl")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("fixture"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/volume1/entware", filepath.Join(root, "opt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("bin", filepath.Join(volume, "entware", "sbin")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/opt/sbin/smartctl", "/opt/bin/smartctl"} {
		if !trustedExecutable(tree, path, uid) {
			t.Fatalf("rejected protected path %q", path)
		}
		if trustedExecutable(tree, path, uid+1) {
			t.Fatalf("accepted wrong owner %q", path)
		}
	}
	for _, path := range []string{"opt/bin/smartctl", "/opt/bin", "/opt/sbin/missing"} {
		if trustedExecutable(tree, path, uid) {
			t.Fatalf("accepted path %q", path)
		}
	}
	for _, name := range []string{volume, bin, file} {
		if err := os.Chmod(name, 0775); err != nil {
			t.Fatal(err)
		}
		if trustedExecutable(tree, "/opt/sbin/smartctl", uid) {
			t.Fatalf("accepted group-writable %q", name)
		}
		if err := os.Chmod(name, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if trustedExecutable(tree, "/opt/sbin/smartctl", uid) {
		t.Fatal("accepted non-executable")
	}
	if err := os.Symlink("loop", filepath.Join(root, "loop")); err != nil {
		t.Fatal(err)
	}
	if trustedExecutable(tree, "/loop/smartctl", uid) {
		t.Fatal("accepted symlink cycle")
	}
}

func TestSmartctlRefusesUntrustedExecution(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "smartctl")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho ran > \"$0.ran\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	_, status, _ := Run(t.Context(), path, "--version")
	if _, err := os.Stat(path + ".ran"); !os.IsNotExist(err) || status != -1 {
		t.Fatal("executed smartctl from untrusted parent")
	}
}
