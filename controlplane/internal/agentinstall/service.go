// Package agentinstall renders version-bound commands and verifies Agent archives.
package agentinstall

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
)

//go:embed assets/*.json assets/install.sh assets/linux-services.sh assets/service-migration.sh
var assets embed.FS

//go:embed assets/linux-bootstrap.sh
var linuxBootstrap string

//go:embed assets/linux-packages.sh
var linuxPackages string

//go:embed assets/linux-dependencies.sh
var linuxDependencies string

//go:embed assets/installer-output.sh
var installerOutput string

//go:embed assets/download-package.sh
var packageDownload string

//go:embed assets/release-update.sh
var releaseUpdateScript string

// Set by the build pipeline alongside the generated, embedded manifest.
var buildCommit string

var ErrUnavailable = errors.New("Agent 安装产物未就绪")
var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type Target struct {
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	Filename     string `json:"filename"`
	SHA256       string `json:"sha256"`
	Size         int64  `json:"size"`
	BinarySHA256 string `json:"binary_sha256,omitempty"`
	BinarySize   int64  `json:"binary_size,omitempty"`
}

type Manifest struct {
	FormatVersion int      `json:"format_version"`
	Version       string   `json:"version"`
	Commit        string   `json:"commit"`
	Targets       []Target `json:"targets"`
}

type Service struct {
	settings config.Enrollment
	manifest Manifest
	cache    *artifactCache
}

func New(settings config.Enrollment, fetch AssetFetcher) (*Service, error) {
	if settings.ValidateAgentEndpoint() != nil {
		return nil, nil
	}
	content, err := assets.ReadFile("assets/release-manifest.json")
	if os.IsNotExist(err) {
		// Plain source builds have no generated release manifest.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s, err := fromManifest(settings, content, buildCommit)
	if err != nil {
		return nil, err
	}
	if s.UsesReleaseScripts() {
		if !filepath.IsAbs(settings.ArtifactsDir) {
			return nil, ErrUnavailable
		}
		s.settings.ArtifactsDir = filepath.Join(settings.ArtifactsDir, s.manifest.Version)
		s.cache = &artifactCache{fetch: fetch, entries: make(map[string]*cacheEntry)}
	}
	return s, nil
}

func fromManifest(settings config.Enrollment, content []byte, commit string) (*Service, error) {
	var manifest Manifest
	if json.Unmarshal(content, &manifest) != nil || manifest.FormatVersion != 1 || !safeName.MatchString(manifest.Version) || commit == "" || manifest.Commit != commit || len(manifest.Targets) == 0 || len(manifest.Targets) > 7 {
		return nil, errors.New("the Panel build does not have a matching Agent manifest; use artifacts from the same build")
	}
	seen := map[string]bool{}
	names := map[string]bool{}
	for _, target := range manifest.Targets {
		platform := target.OS + "-" + target.Arch
		if seen[platform] || names[target.Filename] || !safeName.MatchString(target.Filename) || !digestPattern.MatchString(target.SHA256) || target.Size <= 0 || target.Size > 128*1024*1024 {
			return nil, ErrUnavailable
		}
		if !digestPattern.MatchString(target.BinarySHA256) || target.BinarySize <= 0 || target.BinarySize > 128*1024*1024 {
			return nil, ErrUnavailable
		}
		seen[platform] = true
		names[target.Filename] = true
		switch platform {
		case "linux-amd64", "linux-arm64", "linux-armv7", "darwin-amd64", "darwin-arm64", "windows-amd64", "windows-arm64":
		default:
			return nil, ErrUnavailable
		}
	}
	return &Service{settings: settings, manifest: manifest}, nil
}

func (s *Service) Manifest() Manifest { return s.manifest }

// Release builds fetch immutable-by-convention, version-specific scripts.
// A development build has no GitHub tag and uses the local installer routes.
func (s *Service) UsesReleaseScripts() bool {
	return s != nil && releasePattern.MatchString(s.manifest.Version)
}

func releaseBase(version string) string {
	if !releasePattern.MatchString(version) {
		return ""
	}
	return "https://github.com/naluoxi/opscairn/releases/download/" + version + "/"
}

func (s *Service) releaseURL(name string) string {
	return releaseBase(s.manifest.Version) + name
}

func (s *Service) shellCommand(name, interpreter, server, args string) string {
	if strings.HasPrefix(server, "http://") {
		args += " --allow-http true"
	}
	return "curl --disable -fsSL --proto '=https' " + shellQuote(s.releaseURL(name)) +
		" | " + interpreter + " -s -- --server " + shellQuote(server) + args
}

func (s *Service) OpenArtifact(name string) (*os.File, Target, error) {
	if s == nil || !safeName.MatchString(name) || filepath.Base(name) != name {
		return nil, Target{}, os.ErrNotExist
	}
	var target Target
	for _, candidate := range s.manifest.Targets {
		if candidate.Filename == name {
			target = candidate
			break
		}
	}
	if target.Filename == "" {
		return nil, target, os.ErrNotExist
	}
	path := filepath.Join(s.settings.ArtifactsDir, name)
	before, err := os.Lstat(path)
	if err != nil {
		return nil, target, err
	}
	if !before.Mode().IsRegular() {
		return nil, target, ErrUnavailable
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, target, err
	}
	info, err := file.Stat()
	if err != nil || !os.SameFile(before, info) || !info.Mode().IsRegular() || info.Size() != target.Size {
		file.Close()
		return nil, target, ErrUnavailable
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, io.LimitReader(file, target.Size+1)); err != nil {
		file.Close()
		return nil, target, ErrUnavailable
	}
	if hex.EncodeToString(hash.Sum(nil)) != target.SHA256 {
		// A corrupt file can retain the original timestamp and size. Ensure
		// the next preparation repairs it even on a coarse-grained filesystem.
		if c := s.cache; c != nil {
			c.mu.Lock()
			if e := c.entries[name]; e != nil && e.verified != nil && os.SameFile(info, e.verified) {
				delete(c.entries, name)
			}
			c.mu.Unlock()
		}
		file.Close()
		return nil, target, ErrUnavailable
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		file.Close()
		return nil, target, ErrUnavailable
	}
	return file, target, nil
}

func (s *Service) Ready() bool {
	for _, t := range s.manifest.Targets {
		if t.OS == "linux" {
			return true
		}
	}
	return false
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }

func (s *Service) Script() ([]byte, error) {
	template, err := assets.ReadFile("assets/install.sh")
	if err != nil {
		return nil, err
	}
	var choices strings.Builder
	for _, target := range s.manifest.Targets {
		if target.OS != "linux" {
			continue
		}
		pattern := ""
		switch target.Arch {
		case "amd64":
			pattern = "x86_64|amd64"
		case "arm64":
			pattern = "aarch64|arm64"
		case "armv7":
			pattern = "armv7l|armv7"
		}
		fmt.Fprintf(&choices, "    %s) asset=%s; expected=%s; package_arch=%s ;;\n", pattern, shellQuote(target.Filename), shellQuote(target.SHA256), shellQuote(target.Arch))
	}
	services, err := assets.ReadFile("assets/linux-services.sh")
	if err != nil {
		return nil, err
	}
	migration, err := assets.ReadFile("assets/service-migration.sh")
	if err != nil {
		return nil, err
	}
	content := strings.ReplaceAll(string(template), "# @INSTALL_OUTPUT@", installerOutput)
	content = strings.ReplaceAll(content, "# @PACKAGE_DOWNLOAD@", packageDownload)
	content = strings.ReplaceAll(content, "# @AGENT_BASE@", shellQuote(releaseBase(s.manifest.Version)))
	content = strings.ReplaceAll(content, "# @LINUX_SERVICES@", string(services))
	content = strings.ReplaceAll(content, "# @SERVICE_MIGRATION@", string(migration))
	content = strings.ReplaceAll(content, "# @RELEASE_UPDATE@", releaseUpdateScript)
	content = strings.ReplaceAll(content, "# @AGENT_TARGETS@", choices.String())
	content = strings.ReplaceAll(content, "# @AGENT_VERSION@", shellQuote(s.manifest.Version))
	content = strings.ReplaceAll(content, "# @LINUX_DEPENDENCIES@", linuxDependencies)
	content = strings.ReplaceAll(linuxBootstrap, "# @LINUX_INSTALLER@", content)
	content = strings.ReplaceAll(content, "# @LINUX_PACKAGES@", linuxPackages)
	return []byte(content), nil
}

func (s *Service) Command(publicURL, token, caSHA256 string) string {
	return s.CommandWithOptions(publicURL, token, caSHA256, false)
}

func (s *Service) CommandWithOptions(publicURL, token, caSHA256 string, disableRemoteUpdate bool) string {
	return s.installationCommand(publicURL, token, caSHA256, "", disableRemoteUpdate)
}

func (s *Service) installationCommand(publicURL, token, caSHA256, suffix string, disableRemoteUpdate bool) string {
	// Preparation and installation belong to the downloaded script. All values
	// remain individually quoted; the registration token is never a URL value.
	arguments := " --endpoint " + shellQuote(s.settings.AgentEndpoint) + " --token " + shellQuote(token)
	if caSHA256 != "" {
		arguments += " --ca-sha256 " + shellQuote(caSHA256)
	}
	arguments += suffix
	if disableRemoteUpdate {
		arguments += " --disable-remote-update"
	}
	if s.UsesReleaseScripts() {
		return s.shellCommand("install.sh", "sudo sh", publicURL, arguments)
	}
	scriptURL, _ := url.JoinPath(publicURL, "api/agent/install.sh")
	arguments = "--server " + shellQuote(publicURL) + arguments
	if strings.HasPrefix(publicURL, "http://") {
		return s.pinnedScriptCommand(scriptURL, arguments, true, "Agent 安装脚本下载或 SHA-256 校验失败，未执行 / Agent installer download or SHA-256 verification failed. The installer was not run.")
	}
	return "curl --disable -fsSL --proto '=https' --proto-redir '=https' --tlsv1.2 " + shellQuote(scriptURL) +
		" | sudo sh -s -- " + arguments
}

// Pin the exact rendered script before executing it as root, including the
// version and per-architecture package digests in that script.
func (s *Service) pinnedScriptCommand(scriptURL, arguments string, allowHTTP bool, failure string) string {
	script, _ := s.Script() // The build requires the embedded install.sh.
	digest := fmt.Sprintf("%x", sha256.Sum256(script))
	protocols := "=https"
	if allowHTTP {
		protocols = "=http,https"
		arguments = "--allow-http true " + arguments
	}
	return `installer=$(mktemp) && (trap 'rm -f -- "$installer"' EXIT; ` +
		`if curl --disable -fsSL --proto ` + shellQuote(protocols) + ` --proto-redir '=https' --tlsv1.2 --output "$installer" ` + shellQuote(scriptURL) +
		` && printf '%s  %s\n' ` + shellQuote(digest) + ` "$installer" | sha256sum --check --status; ` +
		`then sudo sh "$installer" ` + arguments +
		`; else printf '%s\n' ` + shellQuote(failure) + ` >&2; exit 1; fi)`
}

// ReplacementCommand is used only after the enrollment service has confirmed
// permanent retirement of this exact Agent ID on the original Host.
func (s *Service) ReplacementCommand(publicURL, token, caSHA256, expectedOldAgentID string) (string, error) {
	return s.ReplacementCommandWithOptions(publicURL, token, caSHA256, expectedOldAgentID, false)
}

func (s *Service) ReplacementCommandWithOptions(publicURL, token, caSHA256, expectedOldAgentID string, disableRemoteUpdate bool) (string, error) {
	id, err := uuid.Parse(expectedOldAgentID)
	if err != nil || id.String() != expectedOldAgentID || id == uuid.Nil {
		return "", errors.New("待替换 Agent 身份无效")
	}
	return s.installationCommand(publicURL, token, caSHA256, " --replace-agent "+shellQuote(expectedOldAgentID), disableRemoteUpdate), nil
}
