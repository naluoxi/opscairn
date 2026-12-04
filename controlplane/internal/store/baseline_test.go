package store

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"testing/fstest"
)

type integrityManifestMigration struct {
	Version int    `json:"version"`
	Name    string `json:"name"`
	SHA256  string `json:"sha256"`
}

type integrityManifest struct {
	FormatVersion int                          `json:"format_version"`
	Version       int                          `json:"version"`
	SchemaSHA256  string                       `json:"schema_sha256"`
	Migrations    []integrityManifestMigration `json:"migrations"`
}

func TestCommittedBaselineManifest(t *testing.T) {
	fsys := os.DirFS("../..")
	all, err := loadMigrations(fsys, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := loadBaseline(fsys, all)
	if err != nil {
		t.Fatalf("committed schema and migration manifest are inconsistent: %v", err)
	}
	if baseline == nil {
		t.Fatal("the production filesystem must include a complete baseline")
	}
}

func integrityBaselineFS(t *testing.T) fstest.MapFS {
	t.Helper()
	base := "CREATE TABLE IF NOT EXISTS integrity_probe (id integer PRIMARY KEY, value text NOT NULL);"
	change := "INSERT INTO integrity_probe VALUES (1, 'original') ON CONFLICT DO NOTHING;"
	schema := base + "\n" + change
	fsys := fstest.MapFS{
		"migrations/000_base.sql":   {Data: []byte(base)},
		"migrations/001_change.sql": {Data: []byte(change)},
		"schema/schema.sql":         {Data: []byte(schema)},
	}
	writeIntegrityManifest(t, fsys, integrityManifest{
		FormatVersion: 1,
		Version:       1,
		SchemaSHA256:  fmt.Sprintf("%x", sha256.Sum256([]byte(schema))),
		Migrations: []integrityManifestMigration{
			{Version: 0, Name: "000_base", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(base)))},
			{Version: 1, Name: "001_change", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(change)))},
		},
	})
	return fsys
}

func readIntegrityManifest(t *testing.T, fsys fstest.MapFS) integrityManifest {
	t.Helper()
	var manifest integrityManifest
	if err := json.Unmarshal(fsys["schema/baseline.json"].Data, &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func writeIntegrityManifest(t *testing.T, fsys fstest.MapFS, manifest integrityManifest) {
	t.Helper()
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	fsys["schema/baseline.json"] = &fstest.MapFile{Data: raw}
}

func TestLoadBaselineRejectsInvalidArtifacts(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*testing.T, fstest.MapFS)
	}{
		{"schema checksum", func(_ *testing.T, fsys fstest.MapFS) {
			fsys["schema/schema.sql"].Data = append(fsys["schema/schema.sql"].Data, '\n')
		}},
		{"covered migration checksum", func(_ *testing.T, fsys fstest.MapFS) {
			fsys["migrations/000_base.sql"].Data = append(fsys["migrations/000_base.sql"].Data, '\n')
		}},
		{"missing covered migration", func(_ *testing.T, fsys fstest.MapFS) {
			delete(fsys, "migrations/000_base.sql")
		}},
		{"incomplete coverage", func(t *testing.T, fsys fstest.MapFS) {
			manifest := readIntegrityManifest(t, fsys)
			manifest.Migrations = manifest.Migrations[1:]
			writeIntegrityManifest(t, fsys, manifest)
		}},
		{"duplicate coverage", func(t *testing.T, fsys fstest.MapFS) {
			manifest := readIntegrityManifest(t, fsys)
			manifest.Migrations = append(manifest.Migrations, manifest.Migrations[0])
			writeIntegrityManifest(t, fsys, manifest)
		}},
		{"unsupported format", func(t *testing.T, fsys fstest.MapFS) {
			manifest := readIntegrityManifest(t, fsys)
			manifest.FormatVersion = 2
			writeIntegrityManifest(t, fsys, manifest)
		}},
		{"missing manifest", func(_ *testing.T, fsys fstest.MapFS) {
			delete(fsys, "schema/baseline.json")
		}},
		{"missing schema", func(_ *testing.T, fsys fstest.MapFS) {
			delete(fsys, "schema/schema.sql")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fsys := integrityBaselineFS(t)
			tc.mutate(t, fsys)
			all, err := loadMigrations(fsys, func(string, ...any) {})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := loadBaseline(fsys, all); err == nil {
				t.Fatal("invalid baseline artifacts were accepted")
			}
		})
	}
}
