package memory

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

func TestHybridMemoryKeywords(t *testing.T) {
	f := newFixture(t)
	forgejo := f.save(t, f.admin, SaveInput{Kind: Environment, Summary: "Forgejo 在CT160的证书切换", Body: "路径 /srv/git v1.2.3."}, "forgejo")
	backup := f.save(t, f.admin, SaveInput{Kind: Environment, Summary: "CT1600 的新 PG 备份", Body: "路径 /srv/git/archive v1.2.30"}, "backup")
	query := strings.Repeat("云", 101)
	long := f.save(t, f.admin, SaveInput{Kind: Personal, Summary: "长中文", Body: "开始" + query + "结束"}, "long")
	for _, tc := range []struct {
		query string
		want  []idgen.ID
	}{
		{"CT160", []idgen.ID{forgejo.ID}},
		{"/srv/git", []idgen.ID{forgejo.ID}},
		{"v1.2.3", []idgen.ID{forgejo.ID}},
		{"CT160 PG Forgejo", []idgen.ID{forgejo.ID, backup.ID}},
		{"Forgejo 未出现的词", []idgen.ID{forgejo.ID}},
		{query, []idgen.ID{long.ID}},
	} {
		result, err := f.service.List(f.ctx, f.admin, ListOptions{Hybrid: true, Query: tc.query})
		if err != nil || len(result.Items) != len(tc.want) {
			t.Fatalf("query %q returned %d results: %v", tc.query, len(result.Items), err)
		}
		for i, entry := range result.Items {
			if entry.ID != tc.want[i] || entry.SearchMatch != "keyword" || entry.Body != "" {
				t.Fatalf("query %q: unexpected result %#v", tc.query, entry)
			}
		}
	}
	for _, invalid := range []string{strings.Repeat("云", MaxQueryRunes+1), "\x00", "\xff"} {
		if _, err := f.service.List(f.ctx, f.admin, ListOptions{Hybrid: true, Query: invalid}); !errors.Is(err, ErrInvalid) {
			t.Fatal("accepted invalid query")
		}
	}
	if got := indexContent("摘要", strings.Repeat("字", 4000)); !utf8.ValidString(got) || len(got) > 8000 {
		t.Fatal("truncating index content must preserve UTF-8")
	}
}

func TestMemoryEmbeddingVisibilityAndClaims(t *testing.T) {
	f := newFixture(t)
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	settings := systemsettings.New(f.db, f.service.audit).WithVault(vault)
	f.service.WithEmbeddings(settings)
	var requested string
	f.service.embed = func(_ context.Context, _ systemsettings.MemoryEmbeddingConfig, input string) (embedding, error) {
		requested = input
		return embedding{"[1,0]", 2}, nil
	}
	entry := f.save(t, f.admin, SaveInput{Kind: Environment, Summary: "Forgejo CT160 代理证书", Body: "重新载入 TLS"}, "old")
	entry, err = f.service.SetReaders(f.ctx, f.admin, entry.ID, entry.Version, []idgen.ID{f.alice.ID})
	if err != nil {
		t.Fatal(err)
	}
	zero := idgen.Long(0)
	key := "isolated-fake-embedding-key"
	config, err := settings.SaveMemoryEmbedding(f.ctx, f.admin, systemsettings.MemoryEmbeddingInput{
		Enabled: true, Model: "text-embedding-3-small", APIKey: &key, Version: &zero,
	})
	if err != nil {
		t.Fatal(err)
	}
	if config.PGVector {
		t.Fatal("the isolated fixture must start without pgvector")
	}
	page, err := f.service.List(f.ctx, f.alice, ListOptions{Hybrid: true, Query: "CT160"})
	if err != nil || len(page.Items) != 1 || page.Items[0].SearchMatch != "keyword" || requested != "" {
		t.Fatalf("pgvector absence must use keyword search without calling the provider: %#v %v", page, err)
	}
	if _, err := f.db.Exec(`CREATE SCHEMA test_vectors; CREATE EXTENSION vector WITH SCHEMA test_vectors`); err != nil {
		t.Skipf("pgvector is unavailable in this test PostgreSQL cluster: %v", err)
	}
	job, err := f.service.claimEmbedding(f.ctx, config.Version)
	if err != nil || job.id != entry.ID || !strings.Contains(job.content, entry.Body) {
		t.Fatalf("existing current entry must be claimed for backfill: %#v %v", job, err)
	}
	initial := embedding{"[1,0]", 2}
	if err := f.service.finishEmbedding(f.ctx, config.Version, job, initial, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.QueueEmbedding(f.ctx, f.alice, entry.ID, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("reader was allowed to rebuild: %v", err)
	}
	receipt, err := f.service.QueueEmbedding(f.ctx, f.admin, 0, false)
	if err != nil || receipt.Queued != 1 || receipt.BatchID == 0 {
		t.Fatalf("batch rebuild: %#v %v", receipt, err)
	}
	beforeReplace, err := f.service.claimEmbedding(f.ctx, config.Version)
	if err != nil || beforeReplace.claim == job.claim {
		t.Fatalf("force rebuild should have a different claim: %#v %v", beforeReplace, err)
	}
	if err := f.service.finishEmbedding(f.ctx, config.Version, job, embedding{"[0,1]", 2}, nil); err != nil {
		t.Fatal(err)
	}
	var stored, status string
	if err := f.db.QueryRow(`SELECT embedding,status FROM memory_embedding_indexes WHERE entry_id=$1`, entry.ID).Scan(&stored, &status); err != nil || stored != initial.literal || status != "processing" {
		t.Fatalf("obsolete result replaced current rebuild: %s %s %v", stored, status, err)
	}
	natural := "  网页身份更新 浏览器仍不信任  "
	page, err = f.service.List(f.ctx, f.alice, ListOptions{Hybrid: true, Query: natural})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != entry.ID || page.Items[0].SearchMatch != "semantic" || requested != natural {
		t.Fatalf("active rebuild must still use the prior vector and receive one original query: %#v %v", page, err)
	}
	page, err = f.service.List(f.ctx, f.bob, ListOptions{Hybrid: true, Query: natural})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("semantic search exposed another user's environment memory: %#v %v", page, err)
	}
	if err := f.service.finishEmbedding(f.ctx, config.Version, beforeReplace, embedding{}, errEmbeddingProvider); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.QueueEmbedding(f.ctx, f.admin, entry.ID, true); err != nil {
		t.Fatal(err)
	}
	inFlight, err := f.service.claimEmbedding(f.ctx, config.Version)
	if err != nil {
		t.Fatal(err)
	}
	entry, err = f.service.SetReaders(f.ctx, f.admin, entry.ID, entry.Version, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.finishEmbedding(f.ctx, config.Version, inFlight, initial, nil); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("obsolete memory revision was not rejected: %v", err)
	}
	for _, actor := range []struct {
		name     string
		isReader bool
	}{{"admin", false}, {"revoked", true}} {
		user := f.admin
		if actor.isReader {
			user = f.alice
		}
		page, err := f.service.List(f.ctx, user, ListOptions{Hybrid: true, Query: natural})
		if err != nil || len(page.Items) != 0 {
			t.Fatalf("%s must not receive an old revision vector: %#v %v", actor.name, page, err)
		}
	}
	job, err = f.service.claimEmbedding(f.ctx, config.Version)
	if err != nil || job.version != entry.Version {
		t.Fatalf("the new revision was not claimed: %#v %v", job, err)
	}
	oldConfig := config.Version
	config, err = settings.SaveMemoryEmbedding(f.ctx, f.admin, systemsettings.MemoryEmbeddingInput{
		Enabled: true, Model: "text-embedding-3-large", Version: &oldConfig,
	})
	if err != nil || config.Version == oldConfig {
		t.Fatalf("model update: %#v %v", config, err)
	}
	if err := f.service.finishEmbedding(f.ctx, oldConfig, job, initial, nil); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("obsolete model result was not rejected: %v", err)
	}
	job, err = f.service.claimEmbedding(f.ctx, config.Version)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.finishEmbedding(f.ctx, config.Version, job, initial, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.QueueEmbedding(f.ctx, f.admin, entry.ID, false); err != nil {
		t.Fatal(err)
	}
	job, err = f.service.claimEmbedding(f.ctx, config.Version)
	if err != nil {
		t.Fatal(err)
	}
	previousProvider := config.Version
	newBase := "http://127.0.0.1:8090/compat/v1"
	config, err = settings.SaveMemoryEmbedding(f.ctx, f.admin, systemsettings.MemoryEmbeddingInput{
		Enabled: true, Model: "text-embedding-3-large", BaseURL: &newBase, Version: &previousProvider,
	})
	if err != nil || config.Version == previousProvider {
		t.Fatalf("provider URL change must advance the same model's version: %#v %v", config, err)
	}
	if err := f.service.finishEmbedding(f.ctx, previousProvider, job, initial, nil); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old provider result was not rejected: %v", err)
	}
	page, err = f.service.List(f.ctx, f.admin, ListOptions{Hybrid: true, Query: natural})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("previous endpoint's vector remained searchable: %#v %v", page, err)
	}
	f.service.embed = func(context.Context, systemsettings.MemoryEmbeddingConfig, string) (embedding, error) {
		return embedding{}, context.DeadlineExceeded
	}
	page, err = f.service.List(f.ctx, f.admin, ListOptions{Hybrid: true, Query: "CT160"})
	if err != nil || len(page.Items) != 1 || page.Items[0].SearchMatch != "keyword" {
		t.Fatalf("embedding timeout must fall back to keywords: %#v %v", page, err)
	}
}

func TestMemoryEmbeddingStatusTracksCurrentWork(t *testing.T) {
	f := newFixture(t)
	settings := systemsettings.New(f.db, f.service.audit)
	f.service.WithEmbeddings(settings)
	if _, err := f.service.EmbeddingStatus(f.ctx, f.bob); !errors.Is(err, ErrDenied) {
		t.Fatalf("non-admin status access: %v", err)
	}
	assertStatus := func(want EmbeddingIndexStatus) {
		t.Helper()
		got, err := f.service.EmbeddingStatus(f.ctx, f.admin)
		if err != nil || got.Version != want.Version || got.EmbeddingCounts != want.EmbeddingCounts {
			t.Fatalf("embedding status: got %#v (%v), want %#v", got, err, want)
		}
	}
	assertStatus(EmbeddingIndexStatus{})
	if _, err := f.db.Exec(`CREATE EXTENSION vector`); err != nil {
		t.Skipf("pgvector is unavailable in this test PostgreSQL cluster: %v", err)
	}
	endpoint := "http://127.0.0.1/v1"
	version := idgen.Long(0)
	saveConfig := func(model string) idgen.Long {
		t.Helper()
		view, err := settings.SaveMemoryEmbedding(f.ctx, f.admin, systemsettings.MemoryEmbeddingInput{
			Enabled: true, BaseURL: &endpoint, Model: model, Version: &version,
		})
		if err != nil {
			t.Fatal(err)
		}
		return view.Version
	}
	version = saveConfig("embedding-status-fixture")
	assertStatus(EmbeddingIndexStatus{Version: version})
	entry := f.save(t, f.admin, SaveInput{Kind: Personal, Summary: "Track this index"}, "embedding-status")
	assertStatus(EmbeddingIndexStatus{Version: version, EmbeddingCounts: EmbeddingCounts{Pending: 1}})
	claim := func() embeddingJob {
		t.Helper()
		job, err := f.service.claimEmbedding(f.ctx, version)
		if err != nil || job.id != entry.ID {
			t.Fatalf("claim %v: %v", job.id, err)
		}
		return job
	}
	job := claim()
	assertStatus(EmbeddingIndexStatus{Version: version, EmbeddingCounts: EmbeddingCounts{Processing: 1}})
	if _, err := f.db.Exec(`UPDATE memory_embedding_indexes SET lease_until=now() WHERE entry_id=$1`, entry.ID); err != nil {
		t.Fatal(err)
	}
	assertStatus(EmbeddingIndexStatus{Version: version, EmbeddingCounts: EmbeddingCounts{Pending: 1}})
	job = claim()
	if err := f.service.finishEmbedding(f.ctx, version, job, embedding{}, errEmbeddingDimensions); err != nil {
		t.Fatal(err)
	}
	assertStatus(EmbeddingIndexStatus{Version: version, EmbeddingCounts: EmbeddingCounts{Failed: 1, DimensionMismatch: 1}})
	if _, err := f.service.QueueEmbedding(f.ctx, f.admin, 0, false); err != nil {
		t.Fatal(err)
	}
	assertStatus(EmbeddingIndexStatus{Version: version, EmbeddingCounts: EmbeddingCounts{Pending: 1}})
	if err := f.service.finishEmbedding(f.ctx, version, claim(), embedding{"[1,0]", 2}, nil); err != nil {
		t.Fatal(err)
	}
	assertStatus(EmbeddingIndexStatus{Version: version, EmbeddingCounts: EmbeddingCounts{Ready: 1}})
	version = saveConfig("embedding-status-next-config")
	assertStatus(EmbeddingIndexStatus{Version: version, EmbeddingCounts: EmbeddingCounts{Pending: 1}})
	if _, err := f.service.Delete(f.ctx, f.admin, entry.ID, entry.Version, Source{Kind: "manual", RequestID: "delete-status"}); err != nil {
		t.Fatal(err)
	}
	assertStatus(EmbeddingIndexStatus{Version: version})
}

func TestMemoryRebuildBatchFailureScopeAndRetry(t *testing.T) {
	f := newFixture(t)
	if _, err := f.db.Exec(`CREATE EXTENSION vector`); err != nil {
		t.Skipf("pgvector is unavailable in this test PostgreSQL cluster: %v", err)
	}
	settings := systemsettings.New(f.db, f.service.audit)
	f.service.WithEmbeddings(settings)
	endpoint := "http://127.0.0.1/v1"
	zero := idgen.Long(0)
	cfg, err := settings.SaveMemoryEmbedding(f.ctx, f.admin, systemsettings.MemoryEmbeddingInput{
		Enabled: true, BaseURL: &endpoint, Model: "rebuild-batch", Version: &zero,
	})
	if err != nil {
		t.Fatal(err)
	}
	first := f.save(t, f.admin, SaveInput{Kind: Personal, Summary: "Visible failing memory"}, "visible")
	second := f.save(t, f.admin, SaveInput{Kind: Personal, Summary: "Visible succeeding memory"}, "success")
	private := f.save(t, f.alice, SaveInput{Kind: Personal, Summary: "Someone else's private memory"}, "private")
	start := func() EmbeddingQueueReceipt {
		t.Helper()
		result, err := f.service.QueueEmbedding(f.ctx, f.admin, 0, false)
		if err != nil || result.BatchID == 0 {
			t.Fatalf("start rebuild: %#v %v", result, err)
		}
		return result
	}
	batch := start()
	late := f.save(t, f.admin, SaveInput{Kind: Personal, Summary: "Outside this batch"}, "outside")
	if batch.Queued != 3 {
		t.Fatalf("batch must snapshot the existing targets: %#v", batch)
	}
	finish := func(entry Entry, failure error) {
		t.Helper()
		job, err := f.service.claimEmbedding(f.ctx, cfg.Version)
		if err != nil || job.id != entry.ID {
			t.Fatalf("claim %v, want %v: %v", job.id, entry.ID, err)
		}
		if err := f.service.finishEmbedding(f.ctx, cfg.Version, job, embedding{"[1,0]", 2}, failure); err != nil {
			t.Fatal(err)
		}
	}
	assertBatch := func(id idgen.ID, counts EmbeddingCounts) EmbeddingIndexStatus {
		t.Helper()
		got, err := f.service.EmbeddingStatus(f.ctx, f.admin)
		if err != nil || got.Batch == nil || got.Batch.ID != id || got.Batch.EmbeddingCounts != counts {
			t.Fatalf("batch %v wants %#v, got %#v: %v", id, counts, got.Batch, err)
		}
		return got
	}
	finish(first, errEmbeddingDimensions)
	finish(second, nil)
	assertBatch(batch.BatchID, EmbeddingCounts{Pending: 1, Ready: 1, Failed: 1, DimensionMismatch: 1})
	finish(private, errEmbeddingProvider)
	finish(late, errEmbeddingProvider)
	got := assertBatch(batch.BatchID, EmbeddingCounts{Ready: 1, Failed: 2, DimensionMismatch: 1})
	if got.Failed != 3 {
		t.Fatalf("global and batch failures should differ: %#v", got)
	}
	page, err := f.service.RebuildFailures(f.ctx, f.admin, batch.BatchID, 0)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != first.ID ||
		page.Items[0].Reason != "dimension_mismatch" || !page.Items[0].CanWrite {
		t.Fatalf("failure details must include only readable batch matches: %#v %v", page, err)
	}
	if _, err := f.service.RebuildFailures(f.ctx, f.bob, batch.BatchID, 0); !errors.Is(err, ErrDenied) {
		t.Fatalf("non-admin read rebuild details: %v", err)
	}
	if _, err := f.service.RetryRebuildTarget(f.ctx, f.admin, private.ID, batch.BatchID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("retried someone else's private memory: %v", err)
	}
	if _, err := f.service.RetryRebuildTarget(f.ctx, f.admin, late.ID, batch.BatchID); !errors.Is(err, ErrConflict) {
		t.Fatalf("retried an out-of-batch failure: %v", err)
	}
	if receipt, err := f.service.RetryRebuildTarget(f.ctx, f.admin, first.ID, batch.BatchID); err != nil || receipt.Queued != 1 || receipt.BatchID != batch.BatchID {
		t.Fatalf("single retry: %#v %v", receipt, err)
	}
	assertBatch(batch.BatchID, EmbeddingCounts{Pending: 1, Ready: 1, Failed: 1})
	finish(first, nil)
	assertBatch(batch.BatchID, EmbeddingCounts{Ready: 2, Failed: 1})
	next := start()
	if next.BatchID == batch.BatchID || next.Queued != 4 {
		t.Fatalf("bulk retry did not start a new batch: %#v", next)
	}
	assertBatch(next.BatchID, EmbeddingCounts{Pending: 4})
	old, err := f.service.RebuildFailures(f.ctx, f.admin, batch.BatchID, 0)
	if err != nil || len(old.Items) != 0 {
		t.Fatalf("historical failures leaked through current batch API: %#v %v", old, err)
	}
}

func TestEmbeddingDimensionSwitchDoesNotCompareOldVectors(t *testing.T) {
	f := newFixture(t)
	if _, err := f.db.Exec(`CREATE SCHEMA test_vectors; CREATE EXTENSION vector WITH SCHEMA test_vectors`); err != nil {
		t.Skip("pgvector unavailable in isolated database")
	}
	settings := systemsettings.New(f.db, f.service.audit)
	f.service.WithEmbeddings(settings)
	entry := f.save(t, f.admin, SaveInput{Kind: Environment, Summary: "CT160 入口接入"}, "dimension-sample")
	vector := func(dim int) embedding {
		return embedding{"[1" + strings.Repeat(",0", dim-1) + "]", dim}
	}
	saveProvider := func(base, model string, version idgen.Long) systemsettings.MemoryEmbeddingConfig {
		t.Helper()
		if _, err := settings.SaveMemoryEmbedding(f.ctx, f.admin, systemsettings.MemoryEmbeddingInput{
			Enabled: true, BaseURL: &base, Model: model, Version: &version,
		}); err != nil {
			t.Fatal(err)
		}
		cfg, err := settings.MemoryEmbeddingConfig(f.ctx)
		if err != nil || cfg.Version <= version {
			t.Fatalf("provider change did not yield a new configuration: %v", err)
		}
		return cfg
	}
	publish := func(cfg systemsettings.MemoryEmbeddingConfig, value embedding) {
		t.Helper()
		job, err := f.service.claimEmbedding(f.ctx, cfg.Version)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.finishEmbedding(f.ctx, cfg.Version, job, value, nil); err != nil {
			t.Fatal(err)
		}
	}
	rank := func(cfg systemsettings.MemoryEmbeddingConfig, query string, value embedding, want string) {
		t.Helper()
		terms, patterns, exact := searchTerms(query)
		// Call the SQL path directly. A database error cannot be hidden by keyword fallback.
		page, err := f.service.rankSearch(f.ctx, f.admin.ID, ListOptions{Query: query, Limit: 20}, terms, patterns, exact, cfg, value)
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != entry.ID || page.Items[0].SearchMatch != want {
			t.Fatalf("vector ranking at dimension %d expected %s: %#v %v", value.dim, want, page, err)
		}
	}
	verifyStored := func(version idgen.Long, dim int) {
		t.Helper()
		var gotVersion idgen.Long
		var gotDim int
		if err := f.db.QueryRow(`SELECT config_version,dimensions FROM memory_embedding_indexes WHERE entry_id=$1`, entry.ID).
			Scan(&gotVersion, &gotDim); err != nil || gotVersion != version || gotDim != dim {
			t.Fatalf("old index should still be stored: version %v, dim %d, error %v", gotVersion, gotDim, err)
		}
	}

	first := saveProvider("https://first.example.invalid/v1", "fixture/original", 0)
	publish(first, vector(1536))
	rank(first, "CT160", vector(4096), "keyword") // Same config, mismatched response dimensions.
	second := saveProvider("https://second.example.invalid/v1", "fixture/large", first.Version)
	verifyStored(first.Version, 1536)
	rank(second, "CT160", vector(4096), "keyword")
	publish(second, vector(4096))
	rank(second, "网页之夜", vector(4096), "semantic")

	third := saveProvider("https://third.example.invalid/v1", "fixture/other-large", second.Version)
	verifyStored(second.Version, 4096)
	rank(third, "CT160", vector(4096), "keyword")
	publish(third, vector(4096))
	rank(third, "网页之夜", vector(4096), "semantic")

	if _, err := f.service.QueueEmbedding(f.ctx, f.admin, entry.ID, false); err != nil {
		t.Fatal(err)
	}
	late, err := f.service.claimEmbedding(f.ctx, third.Version)
	if err != nil {
		t.Fatal(err)
	}
	next, err := settings.SaveMemoryEmbedding(f.ctx, f.admin, systemsettings.MemoryEmbeddingInput{
		Enabled: true, Model: "fixture/other-large", Dimensions: json.RawMessage("512"), Version: &third.Version,
	})
	if err != nil || next.Version <= third.Version {
		t.Fatalf("changing only dimensions must create a new configuration revision: %#v %v", next, err)
	}
	if err := f.service.finishEmbedding(f.ctx, third.Version, late, vector(4096), nil); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("the previous dimensions' in-flight result was not rejected: %v", err)
	}
}
