package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
)

type schemaBaseline struct {
	sql string
}

type baselineManifest struct {
	FormatVersion int                      `json:"format_version"`
	Version       int                      `json:"version"`
	SchemaSHA256  string                   `json:"schema_sha256"`
	Migrations    []baselineMigrationEntry `json:"migrations"`
}

type baselineMigrationEntry struct {
	Version int    `json:"version"`
	Name    string `json:"name"`
	SHA256  string `json:"sha256"`
}

func checksumSQL(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// A filesystem containing only migrations remains useful for replay tests.
// Product binaries embed both baseline files, whose manifest must cover the
// complete migration list. A missing half or stale manifest is always an error.
func loadBaseline(fsys fs.FS, all []migration) (*schemaBaseline, error) {
	raw, manifestErr := fs.ReadFile(fsys, "schema/baseline.json")
	schema, schemaErr := fs.ReadFile(fsys, "schema/schema.sql")
	if errors.Is(manifestErr, fs.ErrNotExist) && errors.Is(schemaErr, fs.ErrNotExist) {
		return nil, nil
	}
	if manifestErr != nil {
		return nil, fmt.Errorf("read baseline manifest: %w", manifestErr)
	}
	if schemaErr != nil {
		return nil, fmt.Errorf("read complete schema: %w", schemaErr)
	}
	var manifest baselineManifest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return nil, fmt.Errorf("parse baseline manifest: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("baseline manifest must contain exactly one JSON object")
	}
	if manifest.FormatVersion != 1 || len(all) == 0 || len(manifest.Migrations) != len(all) || manifest.Version != all[len(all)-1].version {
		return nil, fmt.Errorf("baseline manifest format or covered version does not match the migration list")
	}
	if manifest.SchemaSHA256 != checksumSQL(schema) || len(bytes.TrimSpace(schema)) == 0 {
		return nil, fmt.Errorf("the complete schema SHA-256 does not match the baseline manifest")
	}
	for i, m := range all {
		entry := manifest.Migrations[i]
		if entry.Version != m.version || entry.Name != m.name || entry.SHA256 != m.checksum {
			return nil, fmt.Errorf("version, name or SHA-256 mismatch for migration %s in the baseline manifest", m.name)
		}
	}
	return &schemaBaseline{sql: string(schema)}, nil
}
