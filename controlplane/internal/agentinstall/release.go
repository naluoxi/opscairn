package agentinstall

import (
	"archive/zip"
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
		if t.OS == "windows" && !validWindowsArchive(file, t.Size) {
			file.Close()
			return nil, fmt.Errorf("%s must contain the Agent and service installer", t.Filename)
		}
		file.Close()
		if opened != t {
			return nil, fmt.Errorf("ambiguous Agent package %s", t.Filename)
		}
	}
	win := s.WindowsTargets()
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

// Validate Windows layout while packaging. Runtime previews need only the manifest.
func validWindowsArchive(file *os.File, size int64) bool {
	archive, err := zip.NewReader(file, size)
	if err != nil {
		return false
	}
	var agents, installers int
	for _, entry := range archive.File {
		if !entry.Mode().IsRegular() {
			continue
		}
		switch entry.Name {
		case "opscairn-agent.exe":
			agents++
		case "install-agent.ps1":
			installers++
		}
	}
	return agents == 1 && installers == 1
}
