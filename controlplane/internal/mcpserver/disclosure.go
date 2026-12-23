package mcpserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

const maxWebContext = 4 << 20

var errUnreadableContext = errors.New("unreadable web disclosure history")

func webCall(name string) bool {
	return name == aitools.WebSearchTool || name == aitools.WebFetchTool
}

type contextReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func contextKey(grant idgen.ID) string { return fmt.Sprintf("mcp-web-context:%d", grant) }

// All work under one grant shares the same protected terms, even across
// reconnects. An absent row means no protected results yet. A present row with
// no ciphertext blocks egress for that grant without blocking local operations.
func (s *Server) readContext(ctx context.Context, db contextReader, grant idgen.ID) (json.RawMessage, error) {
	var sealed []byte
	err := db.QueryRowContext(ctx, "SELECT encrypted_terms FROM mcp_web_contexts WHERE grant_id=$1", grant).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(sealed) == 0 {
		return nil, aitools.ErrResultTooLarge
	}
	plain, err := s.vault.Open(contextKey(grant), sealed)
	if err != nil || !json.Valid(plain) {
		clear(plain)
		return nil, errUnreadableContext
	}
	return plain, nil
}

func (s *Server) history(grant idgen.ID) func(context.Context) ([]json.RawMessage, error) {
	return func(ctx context.Context) ([]json.RawMessage, error) {
		terms, err := s.readContext(ctx, s.db, grant)
		if err != nil || len(terms) == 0 {
			return nil, err
		}
		return []json.RawMessage{terms}, nil
	}
}

// Merge before committing the call receipt and before returning the response.
// Lock the grant first so parallel tools cannot overwrite one another's terms.
func (s *Server) remember(ctx context.Context, tx *sql.Tx, c invocation, refs, data json.RawMessage) error {
	if webCall(c.name) || !c.grant.HasScope("web") || len(data) == 0 {
		return nil
	}
	id := c.grant.ID
	if _, err := tx.ExecContext(ctx, "SELECT id FROM mcp_grants WHERE id=$1 FOR UPDATE", id); err != nil {
		return err
	}
	old, err := s.readContext(ctx, tx, id)
	if errors.Is(err, errUnreadableContext) {
		// Keep recording local operation receipts. Block web access permanently
		// for this grant since its complete disclosure history cannot be recovered.
		_, err = tx.ExecContext(ctx, "UPDATE mcp_web_contexts SET encrypted_terms=NULL WHERE grant_id=$1", id)
		return err
	}
	if errors.Is(err, aitools.ErrResultTooLarge) {
		return nil
	}
	if err != nil {
		return err
	}
	defer clear(old)
	merged, err := aichat.MergeWebContext(old, refs, data)
	if err != nil {
		return err
	}
	defer clear(merged)
	if bytes.Equal(old, merged) {
		return nil
	}
	var sealed []byte
	if len(merged) <= maxWebContext {
		sealed = s.vault.Seal(contextKey(id), merged)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO mcp_web_contexts(grant_id,encrypted_terms) VALUES($1,$2)
        ON CONFLICT(grant_id) DO UPDATE SET encrypted_terms=excluded.encrypted_terms`, id, sealed)
	return err
}
