package authz

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type DatabaseAccess string

const (
	DatabaseNone      DatabaseAccess = "none"
	DatabaseReadOnly  DatabaseAccess = "read_only"
	DatabaseReadWrite DatabaseAccess = "read_write"
)

const databaseAccess = `SELECT c.id, CASE WHEN u.role='admin' OR g.execute_sql THEN 'read_write'
        WHEN g.user_id IS NOT NULL AND c.engine<>'oracle' THEN 'read_only' ELSE 'none' END AS access_level
        FROM users u CROSS JOIN database_connections c
        LEFT JOIN database_grants g ON g.user_id=u.id AND g.connection_id=c.id
        WHERE u.id=$1 AND u.enabled AND NOT c.archived`

// DatabaseCapabilitiesFor is a discovery hint over the selected connections.
// Commands still require an independent check on their exact target.
func (s *Service) DatabaseCapabilitiesFor(ctx context.Context, user *auth.User, all bool, connections []idgen.ID) (DatabaseAccess, error) {
	if user == nil || user.ID <= 0 || !all && len(connections) == 0 {
		return DatabaseNone, nil
	}
	ids := make([]int64, len(connections))
	for i, id := range connections {
		ids[i] = int64(id)
	}
	var level DatabaseAccess
	err := s.db.QueryRowContext(ctx, `SELECT CASE WHEN bool_or(access_level='read_write') THEN 'read_write'
     WHEN bool_or(access_level='read_only') THEN 'read_only' ELSE 'none' END FROM (`+databaseAccess+
		` AND ($2 OR c.id=ANY($3::bigint[]))) AS available`, user.ID, all, ids).Scan(&level)
	return level, err
}

// A grant delegates use of the connection, independently of Host grants.
func (s *Service) DatabaseAccess(ctx context.Context, user *auth.User, connection idgen.ID) (DatabaseAccess, error) {
	if user == nil || user.ID <= 0 || connection <= 0 {
		return DatabaseNone, nil
	}
	var level DatabaseAccess
	err := s.db.QueryRowContext(ctx, `SELECT access_level FROM (`+databaseAccess+` AND c.id=$2) AS available`, user.ID, connection).Scan(&level)
	if errors.Is(err, sql.ErrNoRows) {
		return DatabaseNone, nil
	}
	return level, err
}

func (s *Service) CanAccessDatabase(ctx context.Context, user *auth.User, connection idgen.ID, write bool) (bool, error) {
	level, err := s.DatabaseAccess(ctx, user, connection)
	return level == DatabaseReadWrite || !write && level == DatabaseReadOnly, err
}

type DatabaseGrant struct {
	UserID idgen.ID       `json:"user_id"`
	Access DatabaseAccess `json:"access"`
}

func (s *Service) DatabaseGrants(ctx context.Context, actor *auth.User, connection idgen.ID) ([]DatabaseGrant, error) {
	if err := s.requireAdmin(ctx, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT g.user_id,CASE WHEN g.execute_sql THEN 'read_write' ELSE 'read_only' END
FROM database_grants g JOIN database_connections c ON c.id=g.connection_id JOIN users u ON u.id=g.user_id
WHERE g.connection_id=$1 AND u.removed_at IS NULL AND (g.execute_sql OR c.engine<>'oracle') ORDER BY g.user_id`, connection)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []DatabaseGrant{}
	for rows.Next() {
		var item DatabaseGrant
		if err := rows.Scan(&item.UserID, &item.Access); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Service) SetDatabaseGrants(ctx context.Context, actor *auth.User, connection idgen.ID, grants []DatabaseGrant) error {
	if len(grants) > 10000 {
		return ErrInvalid
	}
	tx, err := s.AdminTransaction(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var connectionName, engine string
	var version idgen.Long
	if err := tx.QueryRowContext(ctx, "SELECT name,version,engine FROM database_connections WHERE id=$1 FOR UPDATE", connection).Scan(&connectionName, &version, &engine); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	before := map[idgen.ID]grantAuditSnapshot{}
	rows, err := tx.QueryContext(ctx, `SELECT g.user_id,u.username,g.execute_sql
FROM database_grants g JOIN users u ON u.id=g.user_id WHERE g.connection_id=$1 AND u.removed_at IS NULL FOR SHARE OF u`, connection)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id idgen.ID
		var name string
		var execute bool
		if err := rows.Scan(&id, &name, &execute); err != nil {
			rows.Close()
			return err
		}
		before[id] = grantAuditSnapshot{name, databaseGrantPermissions(execute)}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	after := map[idgen.ID]grantAuditSnapshot{}
	if _, err := tx.ExecContext(ctx, "DELETE FROM database_grants g USING users u WHERE g.connection_id=$1 AND u.id=g.user_id AND u.removed_at IS NULL", connection); err != nil {
		return err
	}
	seen := map[idgen.ID]bool{}
	for _, grant := range grants {
		if grant.UserID <= 0 || seen[grant.UserID] ||
			(grant.Access != DatabaseReadWrite && (grant.Access != DatabaseReadOnly || engine == "oracle")) {
			return ErrInvalid
		}
		seen[grant.UserID] = true
		var userName string
		if err := tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND removed_at IS NULL AND role='user' FOR SHARE", grant.UserID).Scan(&userName); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrInvalid
			}
			return err
		}
		after[grant.UserID] = grantAuditSnapshot{userName, databaseGrantPermissions(grant.Access == DatabaseReadWrite)}
		if _, err := tx.ExecContext(ctx, "INSERT INTO database_grants(connection_id,user_id,execute_sql) VALUES($1,$2,$3)", connection, grant.UserID, grant.Access == DatabaseReadWrite); err != nil {
			return err
		}
	}
	if err := s.auditDatabaseGrantChange(ctx, tx, actor, connection, connectionName, version, grants, before, after); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) auditDatabaseGrantChange(ctx context.Context, tx *sql.Tx, actor *auth.User, connection idgen.ID, name string, version idgen.Long, change any, before, after map[idgen.ID]grantAuditSnapshot) error {
	detail, _ := json.Marshal(change)
	return s.audit.AuditEventInTx(ctx, tx, actor.Username, "database.grants.replace", strconv.FormatInt(int64(connection), 10), auth.AuditDetail{
		ActorID: actor.ID, ActorType: "user", Outcome: "succeeded", Context: string(detail),
		ResourceType: "database_connection", ResourceName: name, ConnectionName: name,
		ConnectionID: connection, ConnectionVersion: version, ResourceContext: "用户授权",
		RelatedResources: grantAuditChanges("user", before, after),
	})
}

type UserDatabaseGrant struct {
	ID     idgen.ID       `json:"id"`
	Name   string         `json:"name"`
	Engine string         `json:"engine"`
	Access DatabaseAccess `json:"access"`
}

func (s *Service) UserDatabaseGrants(ctx context.Context, actor *auth.User, user idgen.ID) ([]UserDatabaseGrant, error) {
	if err := s.requireAdmin(ctx, actor); err != nil {
		return nil, err
	}
	if _, err := databaseGrantUser(ctx, s.db, user); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,c.name,c.engine,g.execute_sql
FROM database_connections c LEFT JOIN database_grants g ON g.connection_id=c.id AND g.user_id=$1
WHERE NOT c.archived ORDER BY c.id`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grants := []UserDatabaseGrant{}
	for rows.Next() {
		var row UserDatabaseGrant
		var execute sql.NullBool
		if err := rows.Scan(&row.ID, &row.Name, &row.Engine, &execute); err != nil {
			return nil, err
		}
		row.Access = databaseGrantAccess(row.Engine, execute)
		grants = append(grants, row)
	}
	return grants, rows.Err()
}

type DatabaseGrantEdit struct {
	ID       idgen.ID       `json:"id"`
	Expected DatabaseAccess `json:"expected"`
	Access   DatabaseAccess `json:"access"`
}

func databaseGrantAccess(engine string, execute sql.NullBool) DatabaseAccess {
	switch {
	case execute.Valid && execute.Bool:
		return DatabaseReadWrite
	case execute.Valid && engine != "oracle":
		return DatabaseReadOnly
	default:
		return DatabaseNone
	}
}

func databaseGrantUser(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, user idgen.ID) (string, error) {
	var name, role string
	err := db.QueryRowContext(ctx, "SELECT username,role FROM users WHERE id=$1 AND removed_at IS NULL", user).Scan(&name, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if role != "user" {
		return "", ErrInvalid
	}
	return name, nil
}

func (s *Service) PatchUserDatabaseGrants(ctx context.Context, actor *auth.User, user idgen.ID, edits []DatabaseGrantEdit) error {
	return s.patchDatabaseGrants(ctx, actor, user, true, edits)
}

func (s *Service) PatchConnectionDatabaseGrants(ctx context.Context, actor *auth.User, connection idgen.ID, edits []DatabaseGrantEdit) error {
	return s.patchDatabaseGrants(ctx, actor, connection, false, edits)
}

// Both forms edit the same rows under the same transaction as connection
// and user management. A stale edit rolls back the complete database batch.
func (s *Service) patchDatabaseGrants(ctx context.Context, actor *auth.User, scope idgen.ID, byUser bool, edits []DatabaseGrantEdit) error {
	if scope <= 0 || len(edits) == 0 || len(edits) > 10000 {
		return ErrInvalid
	}
	tx, err := s.AdminTransaction(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	seen := make(map[idgen.ID]bool, len(edits))
	type auditChange struct {
		name          string
		version       idgen.Long
		edits         []DatabaseGrantEdit
		before, after map[idgen.ID]grantAuditSnapshot
	}
	audits := map[idgen.ID]*auditChange{}
	order := []idgen.ID{}
	for _, edit := range edits {
		if edit.ID <= 0 || seen[edit.ID] ||
			(edit.Expected != DatabaseNone && edit.Expected != DatabaseReadOnly && edit.Expected != DatabaseReadWrite) ||
			(edit.Access != DatabaseNone && edit.Access != DatabaseReadOnly && edit.Access != DatabaseReadWrite) {
			return ErrInvalid
		}
		seen[edit.ID] = true
		connection, user := scope, edit.ID
		if byUser {
			connection, user = edit.ID, scope
		}
		var name, engine string
		var version idgen.Long
		var previous sql.NullBool
		err := tx.QueryRowContext(ctx, `SELECT c.name,c.engine,c.version,g.execute_sql
FROM database_connections c LEFT JOIN database_grants g ON g.connection_id=c.id AND g.user_id=$2
WHERE c.id=$1 AND NOT c.archived`, connection, user).Scan(&name, &engine, &version, &previous)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		userName, err := databaseGrantUser(ctx, tx, user)
		if err != nil {
			return err
		}
		current := databaseGrantAccess(engine, previous)
		if engine == "oracle" && edit.Access == DatabaseReadOnly {
			return ErrInvalid
		}
		if current == edit.Access {
			continue
		}
		if current != edit.Expected {
			return ErrGrantConflict
		}
		if edit.Access == DatabaseNone {
			_, err = tx.ExecContext(ctx, "DELETE FROM database_grants WHERE connection_id=$1 AND user_id=$2", connection, user)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO database_grants(connection_id,user_id,execute_sql) VALUES($1,$2,$3)
ON CONFLICT(connection_id,user_id) DO UPDATE SET execute_sql=EXCLUDED.execute_sql`, connection, user, edit.Access == DatabaseReadWrite)
		}
		if err != nil {
			return err
		}
		audit := audits[connection]
		if audit == nil {
			audit = &auditChange{name: name, version: version, before: map[idgen.ID]grantAuditSnapshot{}, after: map[idgen.ID]grantAuditSnapshot{}}
			audits[connection] = audit
			order = append(order, connection)
		}
		if current != DatabaseNone {
			audit.before[user] = grantAuditSnapshot{userName, databaseGrantPermissions(current == DatabaseReadWrite)}
		}
		if edit.Access != DatabaseNone {
			audit.after[user] = grantAuditSnapshot{userName, databaseGrantPermissions(edit.Access == DatabaseReadWrite)}
		}
		edit.ID = user
		audit.edits = append(audit.edits, edit)
	}
	for _, connection := range order {
		change := audits[connection]
		if err := s.auditDatabaseGrantChange(ctx, tx, actor, connection, change.name, change.version, change.edits, change.before, change.after); err != nil {
			return err
		}
	}
	return tx.Commit()
}
