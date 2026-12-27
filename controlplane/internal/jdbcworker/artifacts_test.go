package jdbcworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDriverInstallCoordinatesIndependentStoresAndCancelsLockWait(t *testing.T) {
	first, id, body := storeFixture(t)
	second, err := NewStore(filepath.Dir(filepath.Dir(first.root)))
	if err != nil {
		t.Fatal(err)
	}
	second.releases = first.releases
	var downloads atomic.Int32
	entered, proceed := make(chan struct{}), make(chan struct{})
	client := &http.Client{Transport: roundTrip(func(request *http.Request) (*http.Response, error) {
		if downloads.Add(1) == 1 {
			close(entered)
		}
		select {
		case <-proceed:
		case <-request.Context().Done():
			return nil, request.Context().Err()
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}
	first.client, second.client = client, client
	finished := make(chan error, 1)
	go func() { _, err := first.Install(context.Background(), id); finished <- err }()
	<-entered
	ctx, stop := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer stop()
	_, err = second.Install(ctx, id)
	close(proceed)
	if firstErr := <-finished; firstErr != nil {
		t.Fatal(firstErr)
	}
	if !errors.Is(err, context.DeadlineExceeded) || downloads.Load() != 1 {
		t.Fatal("independent store ignored lock or cancellation", err)
	}
	if _, err := second.Install(context.Background(), id); err != nil || downloads.Load() != 1 {
		t.Fatal("independent store did not reuse completed package", err)
	}
}

func storeFixture(t *testing.T) (*Store, string, []byte) {
	t.Helper()
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("controlled artifact bytes")
	sum := sha256.Sum256(body)
	id := "test-release"
	s.releases = []DriverRelease{{ID: id, Engine: "oracle", MinimumJava: 11, Artifacts: []Dependency{{Name: "test.jar", URL: "https://repo.maven.apache.org/maven2/test/test.jar", SHA256: hex.EncodeToString(sum[:]), License: "test"}}}}
	return s, id, body
}

func TestDriverInstallDeduplicatesAndSurvivesOfflineRestart(t *testing.T) {
	s, id, body := storeFixture(t)
	var downloads atomic.Int32
	entered, proceed := make(chan struct{}), make(chan struct{})
	s.client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "" {
			t.Error("credentials in artifact download")
		}
		downloads.Add(1)
		close(entered)
		<-proceed
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}
	var wait sync.WaitGroup
	wait.Add(2)
	for i := 0; i < 2; i++ {
		go func() {
			defer wait.Done()
			files, err := s.Install(context.Background(), id)
			if err != nil || len(files) != 1 {
				t.Errorf("install failed %v", err)
			}
		}()
	}
	<-entered
	close(proceed)
	wait.Wait()
	if downloads.Load() != 1 {
		t.Fatal("duplicate download")
	}
	// A fresh Store has no in-memory completion state; it trusts only the
	// on-disk receipt and pinned hash, and must not require the network.
	restarted, err := NewStore(filepath.Dir(filepath.Dir(s.root)))
	if err != nil {
		t.Fatal(err)
	}
	restarted.releases = s.releases
	restarted.client = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		t.Error("offline reuse made request")
		return nil, errors.New("offline")
	})}
	if files, err := restarted.Install(context.Background(), id); err != nil || len(files) != 1 {
		t.Fatal("persistent offline reuse failed", err)
	}
}

func TestDriverInstallRejectsCorruptionAndDoesNotPublishPartial(t *testing.T) {
	s, id, body := storeFixture(t)
	fail := true
	s.client = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		value := string(body)
		if fail {
			value = "partial / corrupt"
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(value))}, nil
	})}
	if _, err := s.Install(context.Background(), id); !errors.Is(err, ErrDriverIntegrity) {
		t.Fatal("corrupt package accepted", err)
	}
	if _, err := os.Stat(filepath.Join(s.root, id, "complete.json")); !os.IsNotExist(err) {
		t.Fatal("partial receipt published")
	}
	fail = false
	files, err := s.Install(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(files[0].Path, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(files[0].Path, []byte("damaged installed artifact"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Available(id); !errors.Is(err, ErrDriverIntegrity) {
		t.Fatal("installed corruption ignored")
	}
	if _, err = s.Install(context.Background(), id); err != nil {
		t.Fatal("repair failed", err)
	}
	damaged, err := filepath.Glob(filepath.Join(s.root, ".damaged-"+id+"-*"))
	if err != nil || len(damaged) != 1 {
		t.Fatal("damaged package not preserved")
	}
}

func TestDriverInstallRepairsAddedDependency(t *testing.T) {
	s, id, body := storeFixture(t)
	dependencyBody := []byte("maintained character set dependency")
	dependencySum := sha256.Sum256(dependencyBody)
	var downloads atomic.Int32
	s.client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		downloads.Add(1)
		content := body
		if strings.HasSuffix(r.URL.Path, "/charset.jar") {
			content = dependencyBody
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(content)))}, nil
	})}
	if _, err := s.Install(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	s.releases[0].Artifacts = append(s.releases[0].Artifacts, Dependency{
		Name: "charset.jar", URL: "https://repo.maven.apache.org/maven2/test/charset.jar",
		SHA256: hex.EncodeToString(dependencySum[:]), License: "test",
	})
	if _, err := s.Available(id); !errors.Is(err, ErrDriverIntegrity) {
		t.Fatal("old receipt accepted without the added dependency", err)
	}
	files, err := s.Install(context.Background(), id)
	if err != nil || len(files) != 2 || downloads.Load() != 3 {
		t.Fatal("explicit repair did not install the complete package", err)
	}
	restarted, err := NewStore(filepath.Dir(filepath.Dir(s.root)))
	if err != nil {
		t.Fatal(err)
	}
	restarted.releases = s.releases
	if files, err := restarted.Available(id); err != nil || len(files) != 2 {
		t.Fatal("complete package not reusable offline", err)
	}
	if err := os.Remove(files[1].Path); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Available(id); !errors.Is(err, ErrDriverIntegrity) {
		t.Fatal("missing character set dependency accepted", err)
	}
}

func TestCancelledArtifactDownloadCanBeRetriedExplicitly(t *testing.T) {
	s, id, _ := storeFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	s.client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		cancel()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	if _, err := s.Install(ctx, id); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled install completed", err)
	}
	if _, err := s.Available(id); !errors.Is(err, ErrDriverMissing) {
		t.Fatal("cancel published completion")
	}
	if _, err := s.Install(context.Background(), "arbitrary-pom"); !errors.Is(err, ErrDriverMissing) {
		t.Fatal("unknown coordinate accepted")
	}
}

func TestDriverGrantRevokedBeforePublication(t *testing.T) {
	store, id, body := storeFixture(t)
	var downloaded bool
	store.client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		downloaded = true
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}
	denied := errors.New("grant revoked")
	_, err := store.InstallChecked(t.Context(), id, func(ctx context.Context) error {
		if !downloaded {
			t.Fatal("expected publication check after download")
		}
		return denied
	})
	if !errors.Is(err, denied) {
		t.Fatal("revoked install", err)
	}
	if _, err := store.Available(id); err == nil {
		t.Fatal("published after revocation")
	}
	if _, err := store.Install(t.Context(), id); err != nil {
		t.Fatal("explicit new installation", err)
	}
}
