package authz

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type UserView struct {
	ID               idgen.ID `json:"id"`
	Username         string   `json:"username"`
	Role             string   `json:"role"`
	Enabled          bool     `json:"enabled"`
	SSHAccessEnabled bool     `json:"ssh_access_enabled"`
}

type Grant struct {
	HostID           idgen.ID   `json:"host_id"`
	AgentTerminal    bool       `json:"agent_terminal"`
	SSHTerminal      bool       `json:"ssh_terminal"`
	SSHConnectionIDs []idgen.ID `json:"ssh_connection_ids"`
	VNCDesktop       bool       `json:"vnc_desktop"`
	RDPDesktop       bool       `json:"rdp_desktop"`
	DockerView       bool       `json:"docker_view"`
	DockerLogs       bool       `json:"docker_logs"`
	DockerControl    bool       `json:"docker_control"`
	VNCConnectionIDs []idgen.ID `json:"vnc_connection_ids"`
	RDPConnectionIDs []idgen.ID `json:"rdp_connection_ids"`
}

func (s *Service) requireAdmin(ctx context.Context, actor *auth.User) error {
	ok, err := s.IsAdmin(ctx, actor)
	if err != nil {
		return err
	}
	if !ok {
		return ErrDenied
	}
	return nil
}

// managementTx also serializes administrators across processes. Locks protect
// the last enabled administrator and prevent concurrent stale admin mutations.
func (s *Service) managementTx(ctx context.Context, actor *auth.User) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(140017055)"); err != nil {
		tx.Rollback()
		return nil, err
	}
	var ok bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE id=$1 AND enabled AND role='admin')", actor.ID).Scan(&ok)
	if err != nil || !ok {
		tx.Rollback()
		if err != nil {
			return nil, err
		}
		return nil, ErrDenied
	}
	return tx, nil
}

func (s *Service) Users(ctx context.Context, actor *auth.User) ([]UserView, error) {
	if err := s.requireAdmin(ctx, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id,username,role,enabled,ssh_access_enabled FROM users WHERE removed_at IS NULL ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []UserView{}
	for rows.Next() {
		var u UserView
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.Enabled, &u.SSHAccessEnabled); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

func (s *Service) CreateUser(ctx context.Context, actor *auth.User, name, role, password string) (*UserView, error) {
	if err := s.requireAdmin(ctx, actor); err != nil {
		return nil, err
	}
	if !auth.ValidUsername(name) || (role != "admin" && role != "user") || len(password) < 12 || len(password) > 72 {
		return nil, ErrInvalid
	}
	hash, err := s.audit.HashPassword(password)
	if err != nil {
		return nil, err
	}
	s.access.Lock()
	defer s.access.Unlock()
	tx, err := s.managementTx(ctx, actor)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	u := UserView{ID: s.ids.NewID(), Username: name, Role: role, Enabled: true}
	if _, err := tx.ExecContext(ctx, "INSERT INTO users(id,username,password_hash,role) VALUES($1,$2,$3,$4)", u.ID, name, string(hash), role); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" {
			return nil, ErrConflict
		}
		return nil, err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "user.create", strconv.FormatInt(int64(u.ID), 10), auth.AuditDetail{
		ActorID: actor.ID, ActorType: "user", Outcome: "succeeded", Context: role,
		ResourceType: "user", ResourceName: u.Username, UserName: u.Username,
	}); err != nil {
		return nil, err
	}
	return &u, tx.Commit()
}

func (s *Service) UpdateUser(ctx context.Context, actor *auth.User, user idgen.ID, role string, enabled bool, sshAccess *bool) error {
	if err := s.requireAdmin(ctx, actor); err != nil {
		return err
	}
	if role != "admin" && role != "user" {
		return ErrInvalid
	}
	s.access.Lock()
	defer s.access.Unlock()
	tx, err := s.managementTx(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var previous, targetName string
	var wasEnabled, allowSSH bool
	if err := tx.QueryRowContext(ctx, "SELECT username,role,enabled,ssh_access_enabled FROM users WHERE id=$1 AND removed_at IS NULL FOR UPDATE", user).Scan(&targetName, &previous, &wasEnabled, &allowSSH); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if previous == "admin" && wasEnabled && (role != "admin" || !enabled) {
		if err := protectLastAdmin(ctx, tx); err != nil {
			return err
		}
	}
	// Older clients omit this field. Preserve the current value under the
	// same user row lock used by SSH admission and certificate issuance.
	if sshAccess != nil {
		allowSSH = *sshAccess
	}
	if _, err := tx.ExecContext(ctx, "UPDATE users SET role=$2,enabled=$3,ssh_access_enabled=$4,updated_at=now() WHERE id=$1", user, role, enabled, allowSSH); err != nil {
		return err
	}
	if !allowSSH || !enabled {
		// Dropping leases also removes listener records. Re-enabling the
		// account before the next peer check cannot revive these sessions.
		if _, err := tx.ExecContext(ctx, "DELETE FROM ssh_gateway_sessions WHERE user_id=$1", user); err != nil {
			return err
		}
	}
	if !enabled {
		if _, err := tx.ExecContext(ctx, "UPDATE sessions SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL", user); err != nil {
			return err
		}
	}
	detail, _ := json.Marshal(struct {
		Role             string `json:"role"`
		Enabled          bool   `json:"enabled"`
		SSHAccessEnabled bool   `json:"ssh_access_enabled"`
	}{role, enabled, allowSSH})
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "user.update", strconv.FormatInt(int64(user), 10), auth.AuditDetail{
		ActorID: actor.ID, ActorType: "user", Outcome: "succeeded", Context: string(detail),
		ResourceType: "user", ResourceName: targetName, UserName: targetName,
	}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.recheck(user)
	return nil
}

func protectLastAdmin(ctx context.Context, tx *sql.Tx) error {
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE enabled AND removed_at IS NULL AND role='admin'").Scan(&count); err != nil {
		return err
	}
	if count <= 1 {
		return ErrConflict
	}
	return nil
}

func (s *Service) RemoveUser(ctx context.Context, actor *auth.User, user idgen.ID) error {
	if err := s.requireAdmin(ctx, actor); err != nil {
		return err
	}
	s.access.Lock()
	defer s.access.Unlock()
	tx, err := s.managementTx(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if actor.ID == user {
		return ErrRemoveSelf
	}
	var name, role string
	var enabled bool
	err = tx.QueryRowContext(ctx, "SELECT username,role,enabled FROM users WHERE id=$1 AND removed_at IS NULL FOR UPDATE", user).Scan(&name, &role, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if role == "admin" && enabled {
		if err := protectLastAdmin(ctx, tx); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE users SET removed_at=now(),enabled=false,updated_at=now() WHERE id=$1", user); err != nil {
		return err
	}
	if err := s.audit.RevokeAccountAuthenticationInTx(ctx, tx, user); err != nil {
		return err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "user.remove", strconv.FormatInt(int64(user), 10), auth.AuditDetail{
		ActorID: actor.ID, ActorType: "user", Outcome: "succeeded", ChangeKind: "user_removal",
		ResourceType: "user", ResourceName: name, UserName: name,
	}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.recheck(user)
	return nil
}

func (s *Service) ResetPassword(ctx context.Context, actor *auth.User, session string, user idgen.ID, password, ticket string) (err error) {
	commitAttempted := false
	var targetName string
	// Registered before business transaction cleanup, so failure audit runs only
	// after rollback and after releasing the access-change lock.
	defer func() {
		if err != nil && !errors.Is(err, auth.ErrStepUpRequired) {
			err = s.recordPasswordResetFailure(ctx, actor, user, err, commitAttempted, targetName)
		}
	}()
	if err := s.requireAdmin(ctx, actor); err != nil {
		return err
	}
	if actor.ID == user || session == "" {
		return ErrDenied
	}
	// Capture the target's name only after checking administrative access.
	if err := s.db.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND removed_at IS NULL", user).Scan(&targetName); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if len(password) < 12 || len(password) > 72 {
		return ErrInvalid
	}
	scope := auth.PasswordResetScope(session, user, password)
	if ticket == "" {
		return scope
	}
	hash, err := s.audit.HashPassword(password)
	if err != nil {
		return err
	}
	s.access.Lock()
	defer s.access.Unlock()
	tx, err := s.managementTx(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A target login or credential change may hold this row. Recheck the
	// administrator's session and receipt after that wait, before writing.
	if err := tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND removed_at IS NULL FOR UPDATE", user).Scan(&targetName); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if err := s.audit.VerifySessionTicket(ctx, tx, actor.ID, session, scope, ticket); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE users SET password_hash=$2,updated_at=now() WHERE id=$1", user, string(hash)); err != nil {
		return err
	}
	if err := s.audit.RevokeAccountAuthenticationInTx(ctx, tx, user); err != nil {
		return err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "user.password.reset", strconv.FormatInt(int64(user), 10), auth.AuditDetail{
		ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ChangeKind: "password_reset",
		ChangedFields: []string{"password", "sessions_revoked"},
		ResourceType:  "user", ResourceName: targetName, UserName: targetName,
	}); err != nil {
		return err
	}
	commitAttempted = true
	if err := tx.Commit(); err != nil {
		return err
	}
	s.recheck(user)
	return nil
}

func (s *Service) Grants(ctx context.Context, actor *auth.User, user idgen.ID) ([]Grant, error) {
	if err := s.requireAdmin(ctx, actor); err != nil {
		return nil, err
	}
	var exists bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE id=$1 AND removed_at IS NULL)", user).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	return readAssetGrants(ctx, s.db, user)
}

func readAssetGrants(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, user idgen.ID) ([]Grant, error) {
	rows, err := db.QueryContext(ctx, `SELECT g.host_id,g.agent_terminal,g.vnc_desktop,g.rdp_desktop,g.docker_view,g.docker_logs,g.docker_control,
`+sshGrantIDs+`,`+desktopGrantIDs("vnc")+`,`+desktopGrantIDs("rdp")+` FROM host_grants g JOIN hosts h ON h.id=g.host_id JOIN users u ON u.id=g.user_id
WHERE g.user_id=$1 AND h.removed_at IS NULL AND u.removed_at IS NULL ORDER BY g.host_id`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grants := []Grant{}
	for rows.Next() {
		var g Grant
		var sshIDs, vncIDs, rdpIDs []byte
		if err := rows.Scan(&g.HostID, &g.AgentTerminal, &g.VNCDesktop, &g.RDPDesktop, &g.DockerView, &g.DockerLogs, &g.DockerControl, &sshIDs, &vncIDs, &rdpIDs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(sshIDs, &g.SSHConnectionIDs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(vncIDs, &g.VNCConnectionIDs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(rdpIDs, &g.RDPConnectionIDs); err != nil {
			return nil, err
		}
		g.VNCDesktop = g.VNCDesktop || slices.Contains(g.VNCConnectionIDs, g.HostID)
		g.RDPDesktop = g.RDPDesktop || slices.Contains(g.RDPConnectionIDs, g.HostID)
		g.SSHTerminal = len(g.SSHConnectionIDs) > 0
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

// ReplaceGrants atomically replaces the explicit allowlist. A row grants view;
// terminal booleans never imply configuration management or structured execution.
func (s *Service) ReplaceGrants(ctx context.Context, actor *auth.User, user idgen.ID, grants []Grant) error {
	return s.ReplaceGrantsIfCurrent(ctx, actor, user, grants, nil)
}

// A dialog can supply the grants it opened with to detect intervening edits
// under the same management lock as the replacement.
func (s *Service) ReplaceGrantsIfCurrent(ctx context.Context, actor *auth.User, user idgen.ID, grants, expected []Grant) error {
	if err := s.requireAdmin(ctx, actor); err != nil {
		return err
	}
	if len(grants) > 10000 || len(expected) > 10000 {
		return ErrInvalid
	}
	seen := map[idgen.ID]bool{}
	for _, g := range grants {
		if g.HostID <= 0 || seen[g.HostID] {
			return ErrInvalid
		}
		seen[g.HostID] = true
	}
	s.access.Lock()
	defer s.access.Unlock()
	tx, err := s.managementTx(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var role, targetName string
	if err := tx.QueryRowContext(ctx, "SELECT username,role FROM users WHERE id=$1 AND removed_at IS NULL FOR UPDATE", user).Scan(&targetName, &role); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if role == "admin" {
		return ErrInvalid
	}
	if expected != nil {
		current, err := readAssetGrants(ctx, tx, user)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, expected) {
			return ErrGrantConflict
		}
	}
	beforeDesktop, err := desktopGrantAuditSnapshots(ctx, tx, user, 0)
	if err != nil {
		return err
	}
	beforeSSH, err := sshGrantAuditSnapshots(ctx, tx, user, 0)
	if err != nil {
		return err
	}
	before := map[idgen.ID]grantAuditSnapshot{}
	previousSSH := map[idgen.ID][]idgen.ID{}
	rows, err := tx.QueryContext(ctx, `SELECT g.host_id,h.name,g.agent_terminal,g.vnc_desktop,g.rdp_desktop,g.docker_view,g.docker_logs,g.docker_control,`+sshGrantIDs+`
FROM host_grants g JOIN hosts h ON h.id=g.host_id WHERE g.user_id=$1 AND h.removed_at IS NULL FOR SHARE OF h`, user)
	if err != nil {
		return err
	}
	for rows.Next() {
		var grant Grant
		var name string
		var sshIDs []byte
		if err := rows.Scan(&grant.HostID, &name, &grant.AgentTerminal, &grant.VNCDesktop, &grant.RDPDesktop, &grant.DockerView, &grant.DockerLogs, &grant.DockerControl, &sshIDs); err != nil {
			rows.Close()
			return err
		}
		if err := json.Unmarshal(sshIDs, &grant.SSHConnectionIDs); err != nil {
			rows.Close()
			return err
		}
		previousSSH[grant.HostID] = grant.SSHConnectionIDs
		grant.SSHTerminal = len(grant.SSHConnectionIDs) > 0
		before[grant.HostID] = grantAuditSnapshot{name, hostGrantPermissions(grant)}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	grants = slices.Clone(grants)
	for i := range grants {
		if err := resolveDesktopGrants(ctx, tx, user, &grants[i]); err != nil {
			return err
		}
	}
	after := map[idgen.ID]grantAuditSnapshot{}
	if _, err := tx.ExecContext(ctx, "DELETE FROM host_grants g USING hosts h WHERE g.host_id=h.id AND h.removed_at IS NULL AND g.user_id=$1", user); err != nil {
		return err
	}
	for i := range grants {
		g := &grants[i]
		if g.SSHConnectionIDs == nil {
			g.SSHConnectionIDs = previousSSH[g.HostID]
		}
		g.SSHTerminal = len(g.SSHConnectionIDs) > 0
		name := before[g.HostID].name
		if name == "" {
			if err := tx.QueryRowContext(ctx, "SELECT name FROM hosts WHERE id=$1 AND removed_at IS NULL FOR SHARE", g.HostID).Scan(&name); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return ErrNotFound
				}
				return err
			}
		}
		after[g.HostID] = grantAuditSnapshot{name, hostGrantPermissions(*g)}
		if _, err := tx.ExecContext(ctx, "INSERT INTO host_grants(user_id,host_id,agent_terminal,vnc_desktop,rdp_desktop,docker_view,docker_logs,docker_control) VALUES($1,$2,$3,$4,$5,$6,$7,$8)", user, g.HostID, g.AgentTerminal, g.VNCDesktop, g.RDPDesktop, g.DockerView, g.DockerLogs, g.DockerControl); err != nil {
			var pg *pgconn.PgError
			if errors.As(err, &pg) && pg.Code == "23503" {
				return ErrNotFound
			}
			return err
		}
		if err := insertSSHGrants(ctx, tx, user, g.HostID, g.SSHConnectionIDs); err != nil {
			return err
		}
		if err := writeDesktopGrants(ctx, tx, user, *g); err != nil {
			return err
		}
	}
	afterSSH, err := sshGrantAuditSnapshots(ctx, tx, user, 0)
	if err != nil {
		return err
	}
	desktopChanges, err := desktopGrantAuditChanges(ctx, tx, user, 0, beforeDesktop)
	if err != nil {
		return err
	}
	detail, _ := json.Marshal(grants)
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "user.grants.replace", strconv.FormatInt(int64(user), 10), auth.AuditDetail{
		ActorID: actor.ID, ActorType: "user", Outcome: "succeeded", Context: string(detail),
		ResourceType: "user", ResourceName: targetName, UserName: targetName, ResourceContext: "资产授权",
		RelatedResources: append(append(grantAuditChanges("asset", before, after), grantAuditChanges("ssh_connection", beforeSSH, afterSSH)...), desktopChanges...),
	}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.recheck(user)
	return nil
}

// AdminTransaction shares the existing management lock and current-role check
// with asset/credential mutations. Callers must commit or roll back the result.
func (s *Service) AdminTransaction(ctx context.Context, actor *auth.User) (*sql.Tx, error) {
	if actor == nil || actor.ID <= 0 {
		return nil, ErrDenied
	}
	return s.managementTx(ctx, actor)
}

// SetHostGrant changes one asset only, preserving the user's other grants.
func (s *Service) SetHostGrant(ctx context.Context, actor *auth.User, user idgen.ID, grant Grant, visible bool) error {
	if err := s.requireAdmin(ctx, actor); err != nil {
		return err
	}
	if user <= 0 || grant.HostID <= 0 {
		return ErrInvalid
	}
	s.access.Lock()
	defer s.access.Unlock()
	tx, err := s.managementTx(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var role, targetName string
	if err := tx.QueryRowContext(ctx, "SELECT username,role FROM users WHERE id=$1 AND removed_at IS NULL FOR UPDATE", user).Scan(&targetName, &role); err != nil {
		return ErrNotFound
	}
	if role != "user" {
		return ErrInvalid
	}
	var hostName string
	if err := tx.QueryRowContext(ctx, "SELECT name FROM hosts WHERE id=$1 AND removed_at IS NULL FOR SHARE", grant.HostID).Scan(&hostName); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	beforeDesktop, err := desktopGrantAuditSnapshots(ctx, tx, user, grant.HostID)
	if err != nil {
		return err
	}
	beforeSSH, err := sshGrantAuditSnapshots(ctx, tx, user, grant.HostID)
	if err != nil {
		return err
	}
	if visible {
		if err := resolveDesktopGrants(ctx, tx, user, &grant); err != nil {
			return err
		}
	}
	if visible {
		_, err = tx.ExecContext(ctx, `INSERT INTO host_grants(user_id,host_id,agent_terminal,vnc_desktop,rdp_desktop,docker_view,docker_logs,docker_control) VALUES($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT(user_id,host_id) DO UPDATE SET agent_terminal=EXCLUDED.agent_terminal,vnc_desktop=EXCLUDED.vnc_desktop,rdp_desktop=EXCLUDED.rdp_desktop,docker_view=EXCLUDED.docker_view,docker_logs=EXCLUDED.docker_logs,docker_control=EXCLUDED.docker_control`, user, grant.HostID, grant.AgentTerminal, grant.VNCDesktop, grant.RDPDesktop, grant.DockerView, grant.DockerLogs, grant.DockerControl)
	} else {
		_, err = tx.ExecContext(ctx, "DELETE FROM host_grants WHERE user_id=$1 AND host_id=$2", user, grant.HostID)
	}
	if err != nil {
		return err
	}
	if visible {
		if err := writeDesktopGrants(ctx, tx, user, grant); err != nil {
			return err
		}
	}
	if visible && grant.SSHConnectionIDs != nil {
		if _, err := tx.ExecContext(ctx, "DELETE FROM ssh_connection_grants WHERE user_id=$1 AND host_id=$2", user, grant.HostID); err != nil {
			return err
		}
		if err := insertSSHGrants(ctx, tx, user, grant.HostID, grant.SSHConnectionIDs); err != nil {
			return err
		}
	} else if visible {
		var ids []byte
		err := tx.QueryRowContext(ctx, `SELECT `+sshGrantIDs+` FROM host_grants g WHERE g.user_id=$1 AND g.host_id=$2`, user, grant.HostID).Scan(&ids)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(ids, &grant.SSHConnectionIDs); err != nil {
			return err
		}
	}
	if !visible {
		grant.SSHConnectionIDs = nil
	}
	grant.SSHTerminal = len(grant.SSHConnectionIDs) > 0
	afterSSH, err := sshGrantAuditSnapshots(ctx, tx, user, grant.HostID)
	if err != nil {
		return err
	}
	desktopChanges, err := desktopGrantAuditChanges(ctx, tx, user, grant.HostID, beforeDesktop)
	if err != nil {
		return err
	}
	detail, _ := json.Marshal(struct {
		Grant
		Visible bool `json:"visible"`
	}{grant, visible})
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "user.host_grant.update", strconv.FormatInt(int64(user), 10), auth.AuditDetail{
		ActorID: actor.ID, ActorType: "user", Outcome: "succeeded", Context: string(detail),
		ResourceType: "user", ResourceName: targetName, UserName: targetName,
		ResourceContext: "资产授权", HostID: grant.HostID, HostName: hostName,
		RelatedResources: append(grantAuditChanges("ssh_connection", beforeSSH, afterSSH), desktopChanges...),
	}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.recheck(user)
	return nil
}

const sshGrantIDs = `COALESCE((SELECT json_agg(sg.connection_id ORDER BY sg.connection_id)
FROM ssh_connection_grants sg WHERE sg.user_id=g.user_id AND sg.host_id=g.host_id), '[]'::json)`

func insertSSHGrants(ctx context.Context, tx *sql.Tx, user, host idgen.ID, ids []idgen.ID) error {
	return insertConnectionGrants(ctx, tx, user, host, "ssh", ids)
}

func insertConnectionGrants(ctx context.Context, tx *sql.Tx, user, host idgen.ID, protocol string, ids []idgen.ID) error {
	if len(ids) == 0 {
		return nil
	}
	if len(ids) > 10000 {
		return ErrInvalid
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+protocol+`_connection_grants (user_id, host_id, connection_id)
SELECT $1, $2, id::bigint FROM jsonb_array_elements_text($3::jsonb) AS connections(id)`, user, host, string(encoded))
	var pg *pgconn.PgError
	if errors.As(err, &pg) && (pg.Code == "23503" || pg.Code == "23505") {
		return ErrInvalid
	}
	return err
}
