package config

import (
	"fmt"
	"os"
	"testing"
)

func TestEnrollmentValidatesConfiguredWebAddressAndExplicitEndpoint(t *testing.T) {
	for _, test := range []struct {
		url, endpoint           string
		validURL, validEndpoint bool
	}{
		{"", "agent.example:9091", true, true},
		{"https://panel.example", "agent.example:9091", true, true},
		{"https://panel.example/panel", "[::1]:9091", true, true},
		{"http://192.168.1.10:8080", "agent.example:9091", true, true},
		{"ftp://panel.example", "agent.example:9091", false, true},
		{"http://panel.example:65536", "agent.example:9091", false, true},
		{"https://user:pass@panel.example", "agent.example:9091", false, true},
		{"https://panel.example?token=x", "agent.example:9091", false, true},
		{"https://panel.example#fragment", "agent.example:9091", false, true},
		{"https://panel.example", "", true, false},
		{"https://panel.example", "https://agent.example:9091", true, false},
		{"https://panel.example", "agent.example:9091 --token x", true, false},
		{"https://panel.example", "agent.example:0", true, false},
		{"https://panel.example", "agent.example:65536", true, false},
	} {
		t.Run(test.url+test.endpoint, func(t *testing.T) {
			path := writeConfig(t, fmt.Sprintf("database:\n  name: opscairn\n  user: opscairn\nenrollment:\n  public_url: %q\n  agent_endpoint: %q\n  artifacts_dir: /var/lib/opscairn/artifacts\n", test.url, test.endpoint))
			cfg, err := Load(path, "")
			if (err == nil) != test.validURL {
				t.Fatalf("valid URL=%v, error=%v", test.validURL, err)
			}
			if err == nil {
				if endpointErr := cfg.Enrollment.ValidateAgentEndpoint(); (endpointErr == nil) != test.validEndpoint {
					t.Fatalf("valid endpoint=%v, error=%v", test.validEndpoint, endpointErr)
				}
			}
		})
	}
}

func TestEnrollmentBundledArtifactDirectory(t *testing.T) {
	previous := bundledAgentArtifactsDir
	bundledAgentArtifactsDir = "/usr/local/share/opscairn/agent-artifacts"
	t.Cleanup(func() { bundledAgentArtifactsDir = previous })
	const addresses = "  public_url: https://panel.example\n  agent_endpoint: agent.example:9091\n"
	const configHeader = "database:\n  name: opscairn\n  user: opscairn\nenrollment:\n"
	for _, tc := range []struct {
		name, yaml, env, want string
	}{
		{name: "disabled without addresses"},
		{name: "bundled", yaml: addresses, want: bundledAgentArtifactsDir},
		{name: "yaml override", yaml: addresses + "  artifacts_dir: /mnt/agent-assets\n", want: "/mnt/agent-assets"},
		{name: "environment override", yaml: addresses + "  artifacts_dir: /mnt/agent-assets\n", env: "/mnt/env-assets", want: "/mnt/env-assets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ENROLLMENT_ARTIFACTS_DIR", tc.env)
			if tc.env == "" {
				if err := os.Unsetenv("ENROLLMENT_ARTIFACTS_DIR"); err != nil {
					t.Fatal(err)
				}
			}
			path := writeConfig(t, configHeader+tc.yaml)
			cfg, err := Load(path, "")
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Enrollment.ArtifactsDir != tc.want {
				t.Fatalf("artifact directory = %q, want %q", cfg.Enrollment.ArtifactsDir, tc.want)
			}
		})
	}
	for _, invalid := range []string{
		addresses + "  artifacts_dir: relative-path\n",
	} {
		if _, err := Load(writeConfig(t, configHeader+invalid), ""); err == nil {
			t.Fatalf("invalid enrollment configuration accepted: %s", invalid)
		}
	}
}
