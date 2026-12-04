package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

func TestAgentListeners(t *testing.T) {
	// Exercise the YAML values even when the caller has an environment override.
	t.Setenv("AGENT_LISTEN", "")
	if err := os.Unsetenv("AGENT_LISTEN"); err != nil {
		t.Fatal(err)
	}
	const local = "127.0.0.1:0"
	for _, tc := range []struct{ name, plain, tls string }{
		{"TLS only", "", local},
		{"both enabled", local, local},
		{"plaintext only", local, ""},
		{"both disabled", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			body := fmt.Sprintf("database: {name: test, user: test}\nagent: {listen: %q, tls_listen: %q}\n", tc.plain, tc.tls)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, _, err := config.LoadStartup(path, "")
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Agent.Listen != tc.plain || cfg.Agent.TLSListen != tc.tls {
				t.Fatalf("loaded listener addresses = %q, %q; want %q, %q", cfg.Agent.Listen, cfg.Agent.TLSListen, tc.plain, tc.tls)
			}
			plain, secure, err := openAgentListeners(cfg.Agent)
			if err != nil {
				t.Fatal(err)
			}
			checkAgentListener(t, "plaintext", plain, tc.plain != "")
			checkAgentListener(t, "TLS", secure, tc.tls != "")
		})
	}
}

func checkAgentListener(t *testing.T, name string, listener net.Listener, enabled bool) {
	t.Helper()
	if listener != nil {
		t.Cleanup(func() { listener.Close() })
	}
	if (listener != nil) != enabled {
		t.Errorf("%s listener = %v, want enabled = %t", name, listener, enabled)
		return
	}
	if enabled {
		conn, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
		if err != nil {
			t.Errorf("dial %s: %v", name, err)
			return
		}
		conn.Close()
	}
}
