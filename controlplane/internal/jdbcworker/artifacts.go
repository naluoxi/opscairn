package jdbcworker

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

//go:embed drivers.lock.json
var driverCatalog []byte

var (
	ErrDriverMissing   = errors.New("JDBC driver is not installed")
	ErrDriverDownload  = errors.New("JDBC driver download failed")
	ErrDriverIntegrity = errors.New("JDBC driver integrity check failed")
)

type Dependency struct {
	Name       string `json:"name"`
	Coordinate string `json:"coordinate"`
	URL        string `json:"url"`
	SHA256     string `json:"sha256"`
	License    string `json:"license"`
	LicenseURL string `json:"license_url"`
}

type DriverRelease struct {
	Version     string       `json:"version"`
	ID          string       `json:"id"`
	Engine      string       `json:"engine"`
	Class       string       `json:"class"`
	MinimumJava int          `json:"minimum_java"`
	Artifacts   []Dependency `json:"artifacts"`
}

// Catalog returns a fresh copy of the maintained release manifest. Selecting a
// release never resolves arbitrary POMs or executes Maven plugins at runtime.
func Catalog() []DriverRelease {
	var catalog struct {
		FormatVersion int             `json:"format_version"`
		Drivers       []DriverRelease `json:"drivers"`
	}
	if json.Unmarshal(driverCatalog, &catalog) != nil || catalog.FormatVersion != 1 {
		return nil
	}
	return catalog.Drivers
}

type installation struct {
	done  chan struct{}
	files []Artifact
	err   error
}

// Store is rooted in the management server's persistent data volume. It has no
// automatic download side effect on startup or connection open: the caller must
// separately authorize the administrator's connection-local install action.
type Store struct {
	downloadConfig func(context.Context) (DownloadConfig, error)
	releases       []DriverRelease
	root           string
	client         *http.Client
	mu             sync.Mutex
	installing     map[string]*installation
}

func NewStore(dataDir string) (*Store, error) {
	if !filepath.IsAbs(dataDir) {
		return nil, ErrUnavailable
	}
	root := filepath.Join(dataDir, "jdbc", "drivers")
	if err := os.MkdirAll(root, 0750); err != nil {
		return nil, err
	}
	return &Store{root: root, releases: Catalog(), installing: make(map[string]*installation), client: &http.Client{
		Timeout:       45 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// WithDownloadConfig installs the management settings reader at startup. Each
// uncached install takes one immutable snapshot for all of its artifacts.
func (s *Store) WithDownloadConfig(load func(context.Context) (DownloadConfig, error)) *Store {
	s.downloadConfig = load
	return s
}

func (s *Store) releaseFor(id string) (DriverRelease, error) {
	for _, release := range s.releases {
		if release.ID == id {
			return release, nil
		}
	}
	return DriverRelease{}, ErrDriverMissing
}

func (s *Store) Available(id string) ([]Artifact, error) {
	release, err := s.releaseFor(id)
	if err != nil {
		return nil, err
	}
	return s.available(release)
}

func (s *Store) available(release DriverRelease) ([]Artifact, error) {
	dir := filepath.Join(s.root, release.ID)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrDriverMissing
	}
	receipt, err := os.ReadFile(filepath.Join(dir, "complete.json"))
	if err != nil || len(receipt) > 64*1024 {
		return nil, ErrDriverMissing
	}
	var installed DriverRelease
	if json.Unmarshal(receipt, &installed) != nil {
		return nil, ErrDriverIntegrity
	}
	wanted, _ := json.Marshal(release)
	actual, _ := json.Marshal(installed)
	if string(wanted) != string(actual) {
		return nil, ErrDriverIntegrity
	}
	files := make([]Artifact, 0, len(release.Artifacts))
	for _, dependency := range release.Artifacts {
		a := Artifact{filepath.Join(dir, dependency.Name), dependency.SHA256}
		info, err := os.Lstat(a.Path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, ErrDriverIntegrity
		}
		if _, err = checkedArtifact(a); err != nil {
			return nil, ErrDriverIntegrity
		}
		files = append(files, a)
	}
	return files, nil
}

// Install is idempotent for an intact package and deduplicates concurrent
// downloads. A cancelled/failed install never leaves a complete marker. A later
// explicit install can retry; installed packages need no network for reuse.
func (s *Store) Install(ctx context.Context, id string) ([]Artifact, error) {
	return s.InstallChecked(ctx, id, context.Context.Err)
}

// InstallChecked revalidates the initiating principal after downloading and
// verifying all files, before publishing or replacing a driver.
func (s *Store) InstallChecked(ctx context.Context, id string, check func(context.Context) error) ([]Artifact, error) {
	if check == nil {
		return nil, errors.New("missing driver publication check")
	}
	release, err := s.releaseFor(id)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if files, err := s.available(release); err == nil {
		return files, nil
	}
	s.mu.Lock()
	if active, ok := s.installing[id]; ok {
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-active.done:
			return append([]Artifact(nil), active.files...), active.err
		}
	}
	active := &installation{done: make(chan struct{})}
	s.installing[id] = active
	s.mu.Unlock()
	active.files, active.err = s.install(ctx, release, check)
	s.mu.Lock()
	delete(s.installing, id)
	close(active.done)
	s.mu.Unlock()
	return append([]Artifact(nil), active.files...), active.err
}

func (s *Store) install(ctx context.Context, release DriverRelease, check func(context.Context) error) ([]Artifact, error) {
	unlock, err := acquireInstallLock(ctx, filepath.Join(s.root, "."+release.ID+".lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	if files, err := s.available(release); err == nil {
		return files, nil
	}
	config := DownloadConfig{}
	if s.downloadConfig != nil {
		config, err = s.downloadConfig(ctx)
		if err != nil {
			return nil, err
		}
	}
	repository, err := RepositoryBase(config.Repository)
	if err != nil {
		return nil, err
	}
	client, closeIdle, err := config.Proxy.Client(s.client)
	if err != nil {
		return nil, err
	}
	defer closeIdle()
	temporary, err := os.MkdirTemp(s.root, ".download-"+release.ID+"-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(temporary)
	for _, dependency := range release.Artifacts {
		if filepath.Base(dependency.Name) != dependency.Name || !strings.HasPrefix(dependency.URL, MavenCentral+"/") {
			return nil, ErrDriverIntegrity
		}
		if digest, err := hex.DecodeString(dependency.SHA256); err != nil || len(digest) != sha256.Size {
			return nil, ErrDriverIntegrity
		}
		dependency.URL = repository + strings.TrimPrefix(dependency.URL, MavenCentral)
		if err = download(ctx, client, config.Proxy.Configured(), temporary, dependency); err != nil {
			return nil, err
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	receipt, _ := json.Marshal(release)
	marker, err := os.OpenFile(filepath.Join(temporary, "complete.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0640)
	if err != nil {
		return nil, err
	}
	_, err = marker.Write(receipt)
	if err == nil {
		err = marker.Sync()
	}
	closeErr := marker.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	dir, err := os.Open(temporary)
	if err != nil {
		return nil, err
	}
	err = dir.Sync()
	dir.Close()
	if err != nil {
		return nil, err
	}
	if err := check(ctx); err != nil {
		return nil, err
	}
	destination := filepath.Join(s.root, release.ID)
	if _, err = os.Lstat(destination); err == nil {
		if files, err := s.available(release); err == nil {
			return files, nil
		}
		// Preserve damaged installations for diagnosis. Never publish a partly
		// repaired directory or modify a different release used by a session.
		quarantine, err := os.MkdirTemp(s.root, ".damaged-"+release.ID+"-")
		if err != nil {
			return nil, err
		}
		if err = os.Remove(quarantine); err != nil {
			return nil, err
		}
		if err = os.Rename(destination, quarantine); err != nil {
			return nil, err
		}
	}
	if err = os.Rename(temporary, destination); err != nil {
		if files, otherErr := s.available(release); otherErr == nil {
			return files, nil
		}
		return nil, err
	}
	parent, err := os.Open(s.root)
	if err != nil {
		return nil, err
	}
	err = parent.Sync()
	parent.Close()
	if err != nil {
		return nil, err
	}
	return s.available(release)
}

func download(ctx context.Context, client *http.Client, proxied bool, dir string, dependency Dependency) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, dependency.URL, nil)
	if err != nil {
		return ErrDriverDownload
	}
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if proxied {
			return outboundproxy.ErrRoute
		}
		return ErrDriverDownload
	}
	defer response.Body.Close()
	if proxied && response.StatusCode == http.StatusProxyAuthRequired {
		return outboundproxy.ErrRoute
	}
	if response.StatusCode != http.StatusOK {
		return ErrDriverDownload
	}
	file, err := os.OpenFile(filepath.Join(dir, dependency.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0640)
	if err != nil {
		return err
	}
	digest := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, digest), io.LimitReader(response.Body, 16*1024*1024+1))
	if err == nil && (size > 16*1024*1024 || hex.EncodeToString(digest.Sum(nil)) != dependency.SHA256) {
		err = ErrDriverIntegrity
	}
	if err == nil {
		err = file.Chmod(0440)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	return closeErr
}
