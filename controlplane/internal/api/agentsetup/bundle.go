// Package agentsetup owns the public client guides and the portable OpsCairn skill.
package agentsetup

import (
	"bytes"
	"embed"
	"errors"
	"regexp"

	"gopkg.in/yaml.v3"
)

// Files contains only material intended for public download. The two 128px
// icons are the light and dark variants from assets/brand/opscairn-b.
//
//go:embed icons/opscairn-light.png icons/opscairn-dark.png
//go:embed prompt.md skills-update.md skills/opscairn/SKILL.md skills/opscairn/references/*.md
var Files embed.FS

const skillPath = "skills/opscairn/SKILL.md"

var releaseVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// SkillVersion is independent of the Panel release. Read the exact front
// matter clients download, so a new reference only needs one version bump.
func SkillVersion() (string, error) {
	body, err := Files.ReadFile(skillPath)
	if err != nil {
		return "", err
	}
	version, err := metadataVersion(body)
	if err != nil || !releaseVersion.MatchString(version) {
		return "", errors.New("expected metadata.version in MAJOR.MINOR.PATCH format in " + skillPath)
	}
	return version, nil
}

func metadataVersion(body []byte) (string, error) {
	var header struct {
		Metadata struct {
			Version string `yaml:"version"`
		} `yaml:"metadata"`
	}
	// The Markdown body follows a second YAML document separator.
	if err := yaml.NewDecoder(bytes.NewReader(body)).Decode(&header); err != nil {
		return "", err
	}
	return header.Metadata.Version, nil
}
