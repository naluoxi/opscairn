package authz

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

const savedAssetRanks = `
SELECT item.id, item.position
FROM user_asset_orders o, unnest(o.asset_ids) WITH ORDINALITY AS item(id,position)
WHERE o.user_id=$1 AND o.kind=$2`

// AssetRanks only supplies sort keys for already authorized Web results. A
// stored ID may have been revoked or removed and never confers access.
func (s *Service) AssetRanks(ctx context.Context, user *auth.User, kind string) (map[idgen.ID]int, error) {
	if user == nil || user.ID <= 0 {
		return nil, auth.ErrPreferencesDenied
	}
	rows, err := s.db.QueryContext(ctx, savedAssetRanks, user.ID, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ranks := make(map[idgen.ID]int)
	for rows.Next() {
		var id idgen.ID
		var position int
		if err := rows.Scan(&id, &position); err != nil {
			return nil, err
		}
		ranks[id] = position
	}
	return ranks, rows.Err()
}

// Parse both permutations before checking visibility so a bad request cannot
// distinguish an inaccessible ID from a nonexistent one.
func assetPermutation(before, after []string) ([]int64, []int64, error) {
	if before == nil || len(before) != len(after) || after == nil {
		return nil, nil, auth.ErrPreferencesInvalid
	}
	oldIDs, newIDs := make([]int64, len(before)), make([]int64, len(after))
	remaining := make(map[string]int64, len(before))
	for i, value := range before {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != value || remaining[value] != 0 {
			return nil, nil, auth.ErrPreferencesInvalid
		}
		remaining[value] = id
		oldIDs[i] = id
	}
	for i, value := range after {
		if remaining[value] == 0 {
			return nil, nil, auth.ErrPreferencesInvalid
		}
		newIDs[i] = remaining[value]
		delete(remaining, value)
	}
	return oldIDs, newIDs, nil
}

func (s *Service) PutAssetOrder(ctx context.Context, actor *auth.User, token string, expected idgen.ID, kind string, before, after []string) error {
	if actor == nil || actor.ID <= 0 || actor.ID != expected || token == "" {
		return auth.ErrPreferencesDenied
	}
	var visible string
	switch kind {
	case "hosts":
		visible = visibleHostQuery
	case "databases":
		visible = "SELECT id FROM (" + databaseAccess + ") AS available WHERE access_level <> 'none'"
	default:
		return auth.ErrPreferencesInvalid
	}
	oldIDs, newIDs, err := assetPermutation(before, after)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Share managementTx's lock with other users' sorts, excluding concurrent
	// grant/asset edits. Serialize the same user's writes even on first save.
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock_shared(140017055)"); err != nil {
		return err
	}
	var username string
	err = tx.QueryRowContext(ctx, `SELECT u.username FROM users u JOIN sessions s ON s.user_id=u.id
WHERE u.id=$1 AND u.enabled AND s.id=$2 AND s.revoked_at IS NULL AND s.expires_at>clock_timestamp()
FOR UPDATE OF u FOR SHARE OF s`, actor.ID, secrets.Hash(token)).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		return auth.ErrPreferencesDenied
	}
	if err != nil {
		return err
	}
	var matches bool
	err = tx.QueryRowContext(ctx, `SELECT ARRAY(
 SELECT v.id FROM (`+visible+`) v LEFT JOIN (`+savedAssetRanks+`) r ON r.id=v.id
 ORDER BY r.position NULLS LAST, v.id
) = $3::bigint[]`, actor.ID, kind, oldIDs).Scan(&matches)
	if err != nil {
		return err
	}
	if !matches {
		return auth.ErrPreferencesConflict
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO user_asset_orders (user_id,kind,asset_ids)
VALUES ($1,$2,$3) ON CONFLICT (user_id,kind) DO UPDATE SET asset_ids=EXCLUDED.asset_ids`, actor.ID, kind, newIDs); err != nil {
		return err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, username, "user.preferences.update", fmt.Sprint(actor.ID), auth.AuditDetail{
		ActorType: "user", ActorID: actor.ID, Outcome: "succeeded",
		ResourceType: "user", ResourceName: username, UserName: username,
		ChangedFields: []string{kind + "_order"},
	}); err != nil {
		return err
	}
	return tx.Commit()
}
