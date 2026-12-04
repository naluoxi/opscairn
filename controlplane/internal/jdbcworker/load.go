package jdbcworker

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
)

// Load binds one engine to a maintained release for this process's entire
// lifetime. It never downloads. Installation and connection admission remain
// separate administrator/service actions. A class cannot change version while
// any original connection in the JVM may still reference it.
func (p *Process) Load(ctx context.Context, releaseID string, artifacts []Artifact) error {
	var selected *DriverRelease
	for _, release := range Catalog() {
		if release.ID == releaseID {
			copy := release
			selected = &copy
			break
		}
	}
	if selected == nil || len(artifacts) != len(selected.Artifacts) {
		return ErrDriverMissing
	}
	major, _ := strconv.Atoi(strings.SplitN(p.JavaVersion, ".", 2)[0])
	if major < selected.MinimumJava {
		return ErrUnavailable
	}
	p.loadMu.Lock()
	defer p.loadMu.Unlock()
	body := &encoder{}
	body.text(selected.Engine)
	body.text(selected.ID)
	body.text(selected.Class)
	body.value(uint32(len(artifacts)))
	for i, artifact := range artifacts {
		dependency := selected.Artifacts[i]
		if artifact.SHA256 != dependency.SHA256 || filepath.Base(artifact.Path) != dependency.Name {
			return ErrDriverIntegrity
		}
		if _, err := checkedArtifact(artifact); err != nil {
			return ErrDriverIntegrity
		}
		body.text(artifact.Path)
		body.text(artifact.SHA256)
	}
	if previous := p.loaded[selected.Engine]; previous != "" {
		if previous != releaseID {
			return ErrConflict
		}
		return nil
	}
	if _, err := p.call(ctx, opLoad, 0, 0, body.Bytes()); err != nil {
		return err
	}
	p.loaded[selected.Engine] = releaseID
	return nil
}
