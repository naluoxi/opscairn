package memory

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
	"github.com/naluoxi/opscairn/controlplane/internal/testutil/proxyfixture"
)

func TestEmbeddingProxyForProbeIndexAndSearch(t *testing.T) {
	f := newFixture(t)
	if _, err := f.db.Exec(`CREATE SCHEMA test_vectors; CREATE EXTENSION vector WITH SCHEMA test_vectors`); err != nil {
		t.Skipf("pgvector unavailable in isolated PostgreSQL: %v", err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	settings := systemsettings.New(f.db, f.service.audit).WithVault(vault)
	f.service.WithEmbeddings(settings)
	const providerKey = "fixture-provider-key"
	var hits, defaultRoutes atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/v1/embeddings" || r.Header.Get("Authorization") != "Bearer "+providerKey || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("wrong embedding destination or credential boundary")
		}
		_, _ = w.Write([]byte(`{"data":[{"embedding":[1,0]}]}`))
	}))
	defer upstream.Close()
	original := embeddingClient
	client := *original
	transport := upstream.Client().Transport.(*http.Transport).Clone()
	transport.Proxy = func(*http.Request) (*url.URL, error) {
		defaultRoutes.Add(1)
		return nil, nil
	}
	client.Transport, embeddingClient = transport, &client
	defer func() { embeddingClient = original; transport.CloseIdleConnections() }()

	endpoint, key, version := upstream.URL+"/v1", providerKey, idgen.Long(0)
	draft := systemsettings.MemoryEmbeddingInput{Enabled: true, BaseURL: &endpoint, Model: "fixture", APIKey: &key, Version: &version}
	probe, err := settings.MemoryEmbeddingProbe(f.ctx, f.admin, draft)
	if err != nil || TestEmbedding(f.ctx, probe) != nil || defaultRoutes.Load() != 1 {
		t.Fatal("unconfigured embeddings did not inherit the client transport", err)
	}
	entry := f.save(t, f.admin, SaveInput{Kind: Personal, Summary: "inventory"}, "proxy")
	waitIndex := func(ctx context.Context, expected string, version idgen.Long) {
		t.Helper()
		for ctx.Err() == nil {
			var status string
			_ = f.db.QueryRowContext(ctx, `SELECT status FROM memory_embedding_indexes WHERE entry_id=$1 AND config_version=$2`, entry.ID, version).Scan(&status)
			if status == expected {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("background embedding never reached " + expected)
	}
	ctx, stop := context.WithTimeout(f.ctx, 20*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); f.service.RunEmbeddings(ctx) }()
	defer func() { stop(); <-done }()
	for _, kind := range []string{"http", "socks5"} {
		password := "fixture-proxy-password"
		proxy := proxyfixture.Start(t, kind, upstream.Listener.Addr().String(), "fixture-user", password)
		draft.Proxy = &outboundproxy.Input{Type: kind, Address: proxy.Address, Username: "fixture-user", Password: &password}
		probe, err = settings.MemoryEmbeddingProbe(f.ctx, f.admin, draft)
		if err != nil || TestEmbedding(f.ctx, probe) != nil {
			t.Fatal(kind, "draft connection test failed", err)
		}
		before, err := settings.MemoryEmbedding(f.ctx, f.admin)
		if err != nil || before.Version != version {
			t.Fatal("connection test persisted its draft")
		}
		view, err := settings.SaveMemoryEmbedding(f.ctx, f.admin, draft)
		if err != nil || view.Proxy == nil || !view.Proxy.HasPassword || view.Version <= version {
			t.Fatal(kind, "proxy save failed", err)
		}
		version = view.Version
		draft.Proxy.Password = nil
		draft.APIKey = nil
		again, err := settings.SaveMemoryEmbedding(f.ctx, f.admin, draft)
		if err != nil || again.Version != version {
			t.Fatal("unchanged proxy should keep its password and version", err)
		}
		waitIndex(ctx, "ready", version)
		page, err := f.service.List(f.ctx, f.admin, ListOptions{Hybrid: true, Query: "unrelated"})
		if err != nil || len(page.Items) != 1 || page.Items[0].SearchMatch != "semantic" || proxy.Authenticated.Load() != 3 || defaultRoutes.Load() != 1 {
			t.Fatal(kind, "probe, index and semantic search did not use the same authenticated route", err)
		}
		count := hits.Load()
		bad := "fixture-wrong-password"
		draft.Proxy.Password = &bad
		probe, err = settings.MemoryEmbeddingProbe(f.ctx, f.admin, draft)
		if err != nil || !errors.Is(TestEmbedding(f.ctx, probe), outboundproxy.ErrRoute) || hits.Load() != count {
			t.Fatal(kind, "explicit authentication failure contacted the origin or lost its error", err)
		}
		if kind == "socks5" {
			view, err = settings.SaveMemoryEmbedding(f.ctx, f.admin, draft)
			if err != nil {
				t.Fatal(err)
			}
			version = view.Version
			waitIndex(ctx, "failed", version)
			page, err = f.service.List(f.ctx, f.admin, ListOptions{Hybrid: true, Query: "inventory"})
			if err != nil || len(page.Items) != 1 || page.Items[0].SearchMatch != "keyword" || hits.Load() != count {
				t.Fatal("explicit route failure did not stay on keyword fallback", err)
			}
		}
	}
	var raw string
	if err := f.db.QueryRow(`SELECT value FROM system_settings WHERE key=$1`, systemsettings.MemoryEmbeddingKey).Scan(&raw); err != nil || strings.Contains(raw, "fixture-wrong-password") || strings.Contains(raw, providerKey) {
		t.Fatal("settings persistence exposed a plaintext secret")
	}
}

func TestRequestEmbeddingUsesConfiguredBaseURL(t *testing.T) {
	const model = "BAAI/bge-m3"
	const input = "合成查询：完整发送"
	for _, test := range []struct{ name, key string }{{"no authentication", ""}, {"separate provider key", "fixture-provider-key"}} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/gateway/compat/v1/embeddings" || r.Method != http.MethodPost {
					t.Errorf("unexpected destination %s %s", r.Method, r.URL.Path)
				}
				want := ""
				if test.key != "" {
					want = "Bearer " + test.key
				}
				if r.Header.Get("Authorization") != want {
					t.Error("request had the wrong authorization header")
				}
				var data map[string]string
				if err := json.NewDecoder(r.Body).Decode(&data); err != nil || data["model"] != model || data["input"] != input {
					t.Errorf("incorrect embeddings request: %v", err)
				}
				_, _ = w.Write([]byte(`{"data":[{"embedding":[1,0]}]}`))
			}))
			defer server.Close()
			got, err := requestEmbedding(t.Context(), systemsettings.MemoryEmbeddingConfig{
				BaseURL: server.URL + "/gateway/compat/v1", Model: model, APIKey: []byte(test.key),
			}, input)
			if err != nil || got != (embedding{"[1,0]", 2}) {
				t.Fatalf("unexpected vector %#v %v", got, err)
			}
		})
	}
}

func TestRequestEmbeddingDoesNotFollowProviderRedirect(t *testing.T) {
	sink := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("embedding payload and key reached a redirect destination")
	}))
	defer sink.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sink.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	_, err := requestEmbedding(t.Context(), systemsettings.MemoryEmbeddingConfig{
		BaseURL: redirect.URL, Model: "fixture", APIKey: []byte("fixture-provider-key"),
	}, "合成记忆")
	if !errors.Is(err, errEmbeddingProvider) {
		t.Fatalf("redirect must fail without forwarding: %v", err)
	}
}

func TestRequestEmbeddingEnforcesConfiguredDimensions(t *testing.T) {
	for _, test := range []struct {
		name                 string
		configured, returned int
		want                 error
	}{
		{"default", 0, 3, nil},
		{"explicit", 2, 2, nil},
		{"mismatch", 3, 2, errEmbeddingDimensions},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var fields map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
					t.Error(err)
				}
				raw, present := fields["dimensions"]
				if test.configured == 0 && present {
					t.Error("default dimensions must be omitted")
				}
				if test.configured != 0 {
					var got int
					if err := json.Unmarshal(raw, &got); err != nil || got != test.configured {
						t.Error("configured dimensions were not passed as an integer", err)
					}
				}
				values := make([]float32, test.returned)
				values[0] = 1
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"embedding": values}}})
			}))
			defer server.Close()
			got, err := requestEmbedding(t.Context(), systemsettings.MemoryEmbeddingConfig{
				BaseURL: server.URL, Model: "fixture", Dimensions: test.configured,
			}, "合成内容")
			if !errors.Is(err, test.want) {
				t.Fatalf("want %v, got %v", test.want, err)
			}
			if (test.want == nil && got.dim != test.returned) || (test.want != nil && got != (embedding{})) {
				t.Fatalf("unexpected vector: %#v", got)
			}
		})
	}
}

func TestEmbeddingIdleBackoffWakeAndFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		service := New(nil, nil, nil)
		config := make(chan struct{}, 1)
		service.embeddingChanged = config
		var calls atomic.Int32
		service.embeddingConfig = func(context.Context) (systemsettings.MemoryEmbeddingConfig, error) {
			calls.Add(1)
			return systemsettings.MemoryEmbeddingConfig{}, nil
		}
		go service.RunEmbeddings(ctx)
		synctest.Wait()
		// No work: 0, 2, 6, 14, 30, 62, then once a minute.
		time.Sleep(121 * time.Second)
		synctest.Wait()
		if got := calls.Load(); got != 6 {
			t.Fatalf("idle scans = %d", got)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if calls.Load() != 7 {
			t.Fatal("lost hint was not recovered by periodic scan")
		}
		config <- struct{}{}
		synctest.Wait()
		service.wakeEmbeddings()
		synctest.Wait()
		if calls.Load() != 9 {
			t.Fatal("config or memory wake did not interrupt backoff")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if calls.Load() != 10 {
			t.Fatal("wake did not reset initial interval")
		}
		cancel()
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		if calls.Load() != 10 {
			t.Fatal("scan ran after cancellation")
		}
	})
}

func TestEmbeddingWakeAndExpiredLease(t *testing.T) {
	f := newFixture(t)
	if _, err := f.db.Exec("CREATE EXTENSION vector"); err != nil {
		t.Skipf("pgvector unavailable in isolated PostgreSQL: %v", err)
	}
	settings := systemsettings.New(f.db, f.service.audit)
	f.service.WithEmbeddings(settings)
	expectWake := func(wake <-chan struct{}) {
		t.Helper()
		select {
		case <-wake:
		default:
			t.Fatal("missing wake after commit")
		}
	}
	version := idgen.Long(0)
	endpoint := "http://127.0.0.1/v1"
	cfg, err := settings.SaveMemoryEmbedding(f.ctx, f.admin, systemsettings.MemoryEmbeddingInput{
		Enabled: true, Model: "fixture", Version: &version, BaseURL: &endpoint,
	})
	if err != nil {
		t.Fatal(err)
	}
	expectWake(f.service.embeddingChanged)
	entry := f.save(t, f.admin, SaveInput{Kind: Personal, Summary: "first"}, "create")
	expectWake(f.service.embeddingWake)
	edit := updateInput(entry)
	edit.Summary = "second"
	entry = f.save(t, f.admin, edit, "update")
	expectWake(f.service.embeddingWake)
	if _, err := f.service.QueueEmbedding(f.ctx, f.admin, entry.ID, false); err != nil {
		t.Fatal(err)
	}
	expectWake(f.service.embeddingWake)
	stale, err := f.service.claimEmbedding(f.ctx, cfg.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE memory_embedding_indexes SET lease_until=now()+interval '10 seconds'"); err != nil {
		t.Fatal(err)
	}
	if delay := f.service.embeddingPoll(f.ctx, cfg.Version, time.Minute); delay < 8*time.Second || delay > 10*time.Second {
		t.Fatal("idle worker would miss lease expiry", delay)
	}
	if _, err := f.db.Exec("UPDATE memory_embedding_indexes SET lease_until=now()-interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	current, err := f.service.claimEmbedding(f.ctx, cfg.Version)
	if err != nil || current.claim == stale.claim || current.id != entry.ID {
		t.Fatal("abandoned work not reclaimed", err)
	}
	if err := f.service.finishEmbedding(f.ctx, cfg.Version, stale, embedding{"[1,0]", 2}, nil); err != nil {
		t.Fatal(err)
	}
	var claim idgen.ID
	if err := f.db.QueryRow("SELECT claim FROM memory_embedding_indexes").Scan(&claim); err != nil || claim != current.claim {
		t.Fatal("expired worker replaced the current claim", err)
	}
	if _, err := f.service.Delete(f.ctx, f.admin, entry.ID, entry.Version, Source{Kind: "manual"}); err != nil {
		t.Fatal(err)
	}
	if err := f.service.finishEmbedding(f.ctx, cfg.Version, current, embedding{"[1,0]", 2}, nil); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("deleted entry accepted stale vector", err)
	}
}
