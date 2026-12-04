package jdbcworker

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"github.com/naluoxi/opscairn/controlplane/internal/testutil/proxyfixture"
)

func TestJDBCDownloadMirrorProxyAndPinnedDigest(t *testing.T) {
	for _, kind := range []string{"http", "socks5"} {
		for _, auth := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/auth=%t", kind, auth), func(t *testing.T) {
				store, id, body := storeFixture(t)
				var hits atomic.Int32
				var corrupt atomic.Bool
				var redirect atomic.Bool
				other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("redirect reached another repository") }))
				defer other.Close()
				origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					if r.URL.Path != "/repo/test/test.jar" || r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("Authorization") != "" {
						t.Error("incorrect mirror path or forwarded authentication")
						return
					}
					if redirect.Load() {
						http.Redirect(w, r, other.URL, http.StatusFound)
						return
					}
					if corrupt.Load() {
						w.Write([]byte("other fixture JAR"))
						return
					}
					w.Write(body)
				}))
				defer origin.Close()
				store.client.Transport = origin.Client().Transport
				pw, user := "", ""
				if auth {
					pw, user = "fixture-password", "fixture-user"
				}
				peer := proxyfixture.Start(t, kind, origin.Listener.Addr().String(), user, pw)
				in := outboundproxy.Input{Type: kind, Address: peer.Address, Username: user, Password: &pw}
				vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
				var snapshots int
				store.WithDownloadConfig(func(context.Context) (DownloadConfig, error) {
					snapshots++
					encrypted, err := outboundproxy.Update(vault, "jdbc", nil, &in)
					if err != nil {
						return DownloadConfig{}, err
					}
					cfg, err := outboundproxy.Open(vault, "jdbc", encrypted)
					return DownloadConfig{Repository: origin.URL + "/repo/", Proxy: cfg}, err
				})
				install := func() error { _, err := store.Install(context.Background(), id); return err }
				if auth {
					bad := "incorrect"
					in.Password = &bad
					if err := install(); !errors.Is(err, outboundproxy.ErrRoute) || hits.Load() != 0 {
						t.Fatal("failed proxy reached origin")
					}
					in.Password = &pw
				}
				denied := proxyfixture.Start(t, kind, origin.Listener.Addr().String(), "required-user", "required-password")
				configured := in
				in = outboundproxy.Input{Type: kind, Address: denied.Address}
				if err := install(); !errors.Is(err, outboundproxy.ErrRoute) || hits.Load() != 0 {
					t.Fatal("anonymous proxy refusal did not fail closed")
				}
				in = configured
				dep := &store.releases[0].Artifacts[0]
				pin := dep.SHA256
				dep.SHA256 = ""
				if err := install(); !errors.Is(err, ErrDriverIntegrity) || hits.Load() != 0 {
					t.Fatal("download attempted without an independent pin")
				}
				dep.SHA256 = pin
				corrupt.Store(true)
				if err := install(); !errors.Is(err, ErrDriverIntegrity) {
					t.Fatal("mirror changed the trust anchor", err)
				}
				corrupt.Store(false)
				redirect.Store(true)
				if err := install(); !errors.Is(err, ErrDriverDownload) {
					t.Fatal("repository redirect accepted", err)
				}
				redirect.Store(false)
				if err := install(); err != nil || hits.Load() != 3 || peer.Accepted.Load() != 3 {
					t.Fatal("valid package failed", err)
				}
				if auth && peer.Authenticated.Load() != 3 {
					t.Fatal("proxy auth absent")
				}
				before := snapshots
				in.Address = "127.0.0.1:0"
				if err := install(); err != nil || snapshots != before || hits.Load() != 3 {
					t.Fatal("cached package used new network settings")
				}
			})
		}
	}
}

func TestJDBCRepositoryBoundary(t *testing.T) {
	for _, v := range []string{"http://mirror.invalid", "https://u:p@mirror.invalid", "https://mirror.invalid/?token=x", "https://mirror.invalid/#x", "https://mirror.invalid/a/../repo", "https://mirror.invalid/%2fother", "https://mirror.invalid:65536", "https://mirror.invalid:", "https://mirror.invalid/%2e%2e/private", "https://mirror.invalid/a%5Cb"} {
		if _, err := RepositoryBase(v); !errors.Is(err, ErrRepository) {
			t.Errorf("invalid repository accepted")
		}
	}
}

func TestJDBCDownloadCompanionUnderMirrorPrefix(t *testing.T) {
	store, id, mainBody := storeFixture(t)
	companionBody := []byte("synthetic companion artifact")
	pin := sha256.Sum256(companionBody)
	const suffix = "/org/example/companion/1/companion-1.jar"
	store.releases[0].Artifacts = append(store.releases[0].Artifacts, Dependency{
		Name: "companion-1.jar", URL: MavenCentral + suffix, SHA256: hex.EncodeToString(pin[:]),
	})
	const prefix = "/nexus/repository/maven-public"
	var mainHits, companionHits atomic.Int32
	var corrupt atomic.Bool
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case prefix + "/test/test.jar":
			mainHits.Add(1)
			w.Write(mainBody)
		case prefix + suffix:
			companionHits.Add(1)
			if corrupt.Load() {
				w.Write([]byte("wrong companion"))
				return
			}
			w.Write(companionBody)
		default:
			t.Error("requested a path outside the declared coordinates")
			http.NotFound(w, r)
		}
	}))
	defer origin.Close()
	store.client.Transport = origin.Client().Transport
	peer := proxyfixture.Start(t, "http", origin.Listener.Addr().String(), "", "")
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	b, err := outboundproxy.Update(vault, "fixture", nil, &outboundproxy.Input{Type: "http", Address: peer.Address})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := outboundproxy.Open(vault, "fixture", b)
	if err != nil {
		t.Fatal(err)
	}
	settings := func(context.Context) (DownloadConfig, error) {
		return DownloadConfig{Repository: origin.URL + prefix, Proxy: proxy}, nil
	}
	store.WithDownloadConfig(settings)
	ctx := context.Background()
	corrupt.Store(true)
	if _, err := store.Install(ctx, id); !errors.Is(err, ErrDriverIntegrity) {
		t.Fatal("companion digest mismatch ignored")
	}
	if _, err := store.Available(id); !errors.Is(err, ErrDriverMissing) {
		t.Fatal("partial installation published")
	}
	corrupt.Store(false)
	files, err := store.Install(ctx, id)
	if err != nil || len(files) != 2 || mainHits.Load() != 2 || companionHits.Load() != 2 {
		t.Fatal("multi-artifact install failed", err)
	}
	peer.Close()
	if _, err := store.Install(ctx, id); err != nil {
		t.Fatal("validated cache failed offline", err)
	}
	uncached, _, _ := storeFixture(t)
	uncached.client.Transport = origin.Client().Transport
	uncached.WithDownloadConfig(settings)
	if _, err := uncached.Install(ctx, id); !errors.Is(err, outboundproxy.ErrRoute) {
		t.Fatal("offline proxy did not block new install")
	}
	if mainHits.Load() != 2 || companionHits.Load() != 2 {
		t.Fatal("offline proxy triggered direct download")
	}
}
