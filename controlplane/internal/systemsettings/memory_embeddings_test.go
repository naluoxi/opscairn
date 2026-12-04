package systemsettings

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func TestMemoryEmbeddingBaseURLValidation(t *testing.T) {
	const endpoint = "http://127.0.0.1:8090/compat/v1"
	if got, err := normalizeMemoryEmbeddingBaseURL("  " + endpoint + "/  "); got != endpoint || err != nil {
		t.Fatalf("valid custom base URL: %q %v", got, err)
	}
	for _, invalid := range []string{
		"", "//localhost/v1", "file:///tmp/v1", "https:///v1", "https://user:secret@example.invalid/v1",
		"https://example.invalid/v1?token=key", "https://example.invalid/v1?", "https://example.invalid/v1#",
	} {
		if _, err := normalizeMemoryEmbeddingBaseURL(invalid); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted invalid base URL %q: %v", invalid, err)
		}
	}
}

func TestMemoryEmbeddingKeysAreBoundToProvider(t *testing.T) {
	ctx := context.Background()
	db := settingsTestDB(t)
	const legacyKey = "fixture-official-key"
	const customKey = "fixture-custom-key"
	const model = "BAAI/bge-m3"
	admin := &auth.User{ID: 101}
	if _, err := db.Exec(`INSERT INTO users(id,username,password_hash,role) VALUES (101,'settings-admin','unused','admin')`); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(1)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	svc := New(db, auth.NewService(db, time.Hour, 4, ids)).WithVault(vault)
	legacy, err := json.Marshal(memoryEmbeddingStored{Enabled: true, Model: model,
		Encrypted: vault.Seal(MemoryEmbeddingKey, []byte(legacyKey))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO system_settings(key,value,version,updated_by) VALUES ($1,$2,1,101)`, MemoryEmbeddingKey, legacy); err != nil {
		t.Fatal(err)
	}
	original, err := svc.MemoryEmbedding(ctx, admin)
	if err != nil || original.BaseURL != defaultMemoryEmbeddingBaseURL || !original.HasKey {
		t.Fatalf("legacy view: %#v %v", original, err)
	}
	t.Run("load legacy runtime key", func(t *testing.T) {
		if _, err := db.Exec(`CREATE EXTENSION vector`); err != nil {
			t.Skip("pgvector unavailable in isolated database")
		}
		cfg, err := svc.MemoryEmbeddingConfig(ctx)
		if err != nil || cfg.BaseURL != defaultMemoryEmbeddingBaseURL || string(cfg.APIKey) != legacyKey || cfg.Version != original.Version {
			t.Fatal("legacy official credentials did not load at the original endpoint", err)
		}
	})
	base := "http://127.0.0.1:8090/openai/v1"
	changed, err := svc.SaveMemoryEmbedding(ctx, admin, MemoryEmbeddingInput{Enabled: true, Model: model, BaseURL: &base, Version: &original.Version})
	if err != nil || changed.HasKey || changed.BaseURL != base || changed.Version != original.Version+1 {
		t.Fatalf("endpoint change must discard the legacy key and advance the version: %#v %v", changed, err)
	}
	if changed.PGVector {
		cfg, err := svc.MemoryEmbeddingConfig(ctx)
		if err != nil || cfg.BaseURL != base || cfg.Version != changed.Version || len(cfg.APIKey) != 0 {
			t.Fatal("custom runtime inherited the legacy key", err)
		}
	}
	key := customKey
	set, err := svc.SaveMemoryEmbedding(ctx, admin, MemoryEmbeddingInput{Enabled: true, Model: model, APIKey: &key, Version: &changed.Version})
	if err != nil || !set.HasKey || set.BaseURL != base || set.Version != changed.Version+1 {
		t.Fatalf("same-provider update omitted base URL: %#v %v", set, err)
	}
	stored, _, err := memoryEmbeddingRow(db.QueryRow(`SELECT value,version FROM system_settings WHERE key=$1`, MemoryEmbeddingKey))
	if err != nil {
		t.Fatal(err)
	}
	if clear, err := vault.Open(stored.keyScope(), stored.Encrypted); err != nil || string(clear) != customKey {
		t.Fatal("custom key did not decrypt for the configured endpoint", err)
	}
	stored.BaseURL = defaultMemoryEmbeddingBaseURL
	if _, err := vault.Open(stored.keyScope(), stored.Encrypted); err == nil {
		t.Fatal("ciphertext could be opened under another endpoint")
	}
	if _, err := svc.SaveMemoryEmbedding(ctx, admin, MemoryEmbeddingInput{Enabled: true, Model: model,
		BaseURL: &stored.BaseURL, Version: &set.Version}); !errors.Is(err, ErrInvalid) {
		t.Fatal("official endpoint accepted switching back without its own key", err)
	}
}

func TestMemoryEmbeddingDimensionsAdvanceOnlyOnChanges(t *testing.T) {
	ctx := context.Background()
	db := settingsTestDB(t)
	if _, err := db.Exec(`INSERT INTO users(id,username,password_hash,role) VALUES (101,'settings-admin','unused','admin')`); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(4)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	svc := New(db, auth.NewService(db, time.Hour, 4, ids)).WithVault(vault)
	admin := &auth.User{ID: 101}
	base, key, version := "https://example.invalid/v1", "fixture-key", idgen.Long(0)
	in := MemoryEmbeddingInput{Enabled: true, BaseURL: &base, Model: "fixture/m", APIKey: &key, Version: &version}
	initial, err := svc.SaveMemoryEmbedding(ctx, admin, in)
	if err != nil || initial.Dimensions != nil {
		t.Fatalf("initial default: %#v %v", initial, err)
	}
	for _, raw := range []string{"0", "-1", "512.5", "16001", `"512"`} {
		version = initial.Version
		in.Dimensions = json.RawMessage(raw)
		if _, err := svc.SaveMemoryEmbedding(ctx, admin, in); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted invalid dimension %s: %v", raw, err)
		}
	}
	in.Dimensions = json.RawMessage("512")
	explicit, err := svc.SaveMemoryEmbedding(ctx, admin, in)
	if err != nil || explicit.Dimensions == nil || *explicit.Dimensions != 512 || explicit.Version != initial.Version+1 {
		t.Fatalf("explicit dimensions: %#v %v", explicit, err)
	}
	version = explicit.Version
	for _, raw := range []json.RawMessage{json.RawMessage("512"), nil} {
		in.Dimensions = raw
		unchanged, err := svc.SaveMemoryEmbedding(ctx, admin, in)
		if err != nil || unchanged.Version != version || unchanged.Dimensions == nil || *unchanged.Dimensions != 512 {
			t.Fatalf("no-op save reindexed or cleared dimensions: %#v %v", unchanged, err)
		}
	}
	in.Dimensions = json.RawMessage("null")
	reset, err := svc.SaveMemoryEmbedding(ctx, admin, in)
	if err != nil || reset.Version != version+1 || reset.Dimensions != nil {
		t.Fatalf("restoring provider default: %#v %v", reset, err)
	}
}
