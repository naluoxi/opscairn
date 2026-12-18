package agentinstall

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

// ReleaseScripts renders the four public bootstraps using the same manifest
// the Panel embeds. Only packaging invokes it. Never publish a partial matrix.
func ReleaseScripts(dir, version, commit string) (map[string][]byte, error) {
	content, err := os.ReadFile(filepath.Join(dir, "agent-manifest.json"))
	if err != nil {
		return nil, err
	}
	s, err := fromManifest(config.Enrollment{ArtifactsDir: dir}, content, commit)
	if err != nil {
		return nil, err
	}
	if !s.UsesReleaseScripts() || version != s.manifest.Version || len(s.manifest.Targets) != 7 {
		return nil, fmt.Errorf("expected a complete Agent manifest for release %q", version)
	}
	for _, t := range s.manifest.Targets {
		file, opened, err := s.OpenArtifact(t.Filename)
		if err != nil {
			return nil, fmt.Errorf("verify %s: %w", t.Filename, err)
		}
		file.Close()
		if opened != t {
			return nil, fmt.Errorf("ambiguous Agent package %s", t.Filename)
		}
	}
	win := s.WindowsTargets()
	if len(win) != 2 {
		return nil, fmt.Errorf("Windows archives must contain the Agent and service installer")
	}
	linux, err := s.Script()
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		"install.sh":       linux,
		"install-macos.sh": s.MacOSScript(s.MacOSTargets()),
		"install.ps1":      renderWindows(windowsInstallerTemplate, version, win),
		"update.ps1":       renderWindows(windowsUpdater, version, win),
	}, nil
}
