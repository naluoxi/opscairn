package inventory

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

var (
	ErrInvalid  = errors.New("资产名称、分组或参数无效")
	ErrConflict = errors.New("名称重复，或分组仍包含资产／子分组")
	ErrNotFound = errors.New("资产或分组不存在")
)

type Group struct {
	ID       idgen.ID  `json:"id"`
	Name     string    `json:"name"`
	ParentID *idgen.ID `json:"parent_id"`
}

type HostInput struct {
	IconKey                 *string   `json:"icon_key"`
	SmartEnabled            *bool     `json:"smart_enabled"`
	Name                    string    `json:"name"`
	Address                 string    `json:"address"`
	Description             string    `json:"description"`
	GroupID                 *idgen.ID `json:"group_id"`
	AllowPersonalSpaceMount *bool     `json:"allow_personal_space_mount"`
}

func (s *Store) WithManagement(manager *authz.Service, audit *auth.Service) *Store {
	s.manager, s.audit = manager, audit
	return s
}

func (s *Store) adminTx(ctx context.Context, actor *auth.User) (*sql.Tx, error) {
	if s.manager == nil {
		return nil, authz.ErrDenied
	}
	return s.manager.AdminTransaction(ctx, actor)
}

func managementError(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		if pg.Code == "23505" || pg.Code == "23503" {
			return ErrConflict
		}
	}
	return err
}

// Groups only returns nodes leading to visible assets for non-administrators.
func (s *Store) Groups(ctx context.Context, actor *auth.User) ([]Group, error) {
	if s.manager == nil {
		return []Group{}, nil
	}
	admin, err := s.manager.IsAdmin(ctx, actor)
	if err != nil {
		return nil, err
	}
	if actor == nil {
		return nil, authz.ErrDenied
	}
	rows, err := s.db.QueryContext(ctx, `WITH RECURSIVE visible AS (
 SELECT g.id,g.name,g.parent_id FROM asset_groups g WHERE $1 OR EXISTS (
 SELECT 1 FROM hosts h JOIN host_grants a ON a.host_id=h.id JOIN users u ON u.id=a.user_id AND u.enabled WHERE h.group_id=g.id AND h.removed_at IS NULL AND a.user_id=$2)
 UNION SELECT p.id,p.name,p.parent_id FROM asset_groups p JOIN visible v ON v.parent_id=p.id
) SELECT id,name,parent_id FROM visible ORDER BY name,id`, admin, actor.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := []Group{}
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.ID, &g.Name, &g.ParentID); err != nil {
			return nil, err
		}
		groups = append(groups, g)
	}
	return groups, rows.Err()
}

func (s *Store) SaveHost(ctx context.Context, actor *auth.User, id idgen.ID, input HostInput) (idgen.ID, error) {
	return s.saveHost(ctx, actor, id, input, nil)
}

// RegisterHost is create-only. Recheck the tool grant and duplicates while the
// administrator transaction serializes changes to the inventory.
func (s *Store) RegisterHost(ctx context.Context, actor *auth.User, input HostInput, check func(context.Context, *sql.Tx) error) (idgen.ID, error) {
	if check == nil {
		return 0, authz.ErrDenied
	}
	return s.saveHost(ctx, actor, 0, input, check)
}

func (s *Store) saveHost(ctx context.Context, actor *auth.User, id idgen.ID, input HostInput, check func(context.Context, *sql.Tx) error) (idgen.ID, error) {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 128 || len(input.Address) > 253 || len(input.Description) > 2000 || strings.ContainsAny(input.Name+input.Address, "\x00\r\n") {
		return 0, ErrInvalid
	}
	if input.IconKey != nil {
		switch *input.IconKey {
		case "", "dsm", "proxmox", "linux", "windows", "macos", "raspberry-pi",
			"debian", "ubuntu", "arch-linux", "fedora", "rocky-linux", "almalinux",
			"alpine-linux", "red-hat", "opensuse", "truenas", "unraid", "qnap",
			"openmediavault", "vmware", "virtualbox", "docker", "kubernetes",
			"aws", "google-cloud", "azure", "cloudflare", "digitalocean", "hetzner",
			"alibaba-cloud", "tencent-cloud", "volcengine", "oracle-cloud", "linode", "ovhcloud", "vultr":
		default:
			return 0, ErrInvalid
		}
	}
	tx, err := s.adminTx(ctx, actor)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if check != nil {
		if err := check(ctx, tx); err != nil {
			return 0, err
		}
	}

	if input.GroupID != nil {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM asset_groups WHERE id=$1)", *input.GroupID).Scan(&exists); err != nil {
			return 0, err
		}
		if !exists {
			return 0, ErrNotFound
		}
	}
	action := "asset.update"
	var previousName, previousIconKey string
	var previousMountAllowed bool
	var previousSmartEnabled bool
	if id == 0 {
		id = s.ids.NewID()
		action = "asset.create"
		_, err = tx.ExecContext(ctx, "INSERT INTO hosts(id,name,address,description,group_id,allow_personal_space_mount,smart_enabled,icon_key) VALUES($1,$2,$3,$4,$5,COALESCE($6,FALSE),COALESCE($7,FALSE),COALESCE($8,''))", id, input.Name, input.Address, input.Description, input.GroupID, input.AllowPersonalSpaceMount, input.SmartEnabled, input.IconKey)
	} else {
		if err := tx.QueryRowContext(ctx, "SELECT name,allow_personal_space_mount,smart_enabled,icon_key FROM hosts WHERE id=$1 AND removed_at IS NULL FOR UPDATE", id).Scan(&previousName, &previousMountAllowed, &previousSmartEnabled, &previousIconKey); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return 0, ErrNotFound
			}
			return 0, err
		}
		var result sql.Result
		result, err = tx.ExecContext(ctx, "UPDATE hosts SET name=$2,address=$3,description=$4,group_id=$5,allow_personal_space_mount=COALESCE($6,allow_personal_space_mount),smart_enabled=COALESCE($7,smart_enabled),smart_revision=smart_revision+CASE WHEN $7::boolean IS NOT NULL AND $7<>smart_enabled THEN 1 ELSE 0 END,icon_key=COALESCE($8,icon_key) WHERE id=$1", id, input.Name, input.Address, input.Description, input.GroupID, input.AllowPersonalSpaceMount, input.SmartEnabled, input.IconKey)
		if err == nil {
			if n, _ := result.RowsAffected(); n == 0 {
				return 0, ErrNotFound
			}
		}
	}
	if err != nil {
		return 0, managementError(err)
	}
	detail := auth.AuditDetail{
		Outcome: "succeeded", ActorType: "user", ActorID: actor.ID,
		ResourceType: "asset", ResourceName: input.Name, ResourceContext: input.Address,
		HostID: id, HostName: input.Name,
	}
	if input.AllowPersonalSpaceMount != nil && *input.AllowPersonalSpaceMount != previousMountAllowed {
		detail.ChangedFields = []string{"allow_personal_space_mount"}
		detail.ChangeKind = "mount_disabled"
		if *input.AllowPersonalSpaceMount {
			detail.ChangeKind = "mount_enabled"
		}
	}
	if input.SmartEnabled != nil && *input.SmartEnabled != previousSmartEnabled {
		detail.ChangedFields = append(detail.ChangedFields, "smart_enabled")
	}
	if input.IconKey != nil && *input.IconKey != previousIconKey {
		detail.ChangedFields = append(detail.ChangedFields, "icon_key")
	}
	if previousName != input.Name {
		detail.PreviousResourceName = previousName
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, action, strconv.FormatInt(int64(id), 10), detail); err != nil {
		return 0, err
	}
	err = tx.Commit()
	if input.IconKey != nil && *input.IconKey != previousIconKey {
		s.MonitorInventoryChanged()
	}
	return id, err
}

func (s *Store) MoveHost(ctx context.Context, actor *auth.User, id idgen.ID, groupID *idgen.ID) error {
	tx, err := s.adminTx(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var name, address string
	var previousGroup *idgen.ID
	err = tx.QueryRowContext(ctx, "SELECT name,address,group_id FROM hosts WHERE id=$1 AND removed_at IS NULL FOR UPDATE", id).Scan(&name, &address, &previousGroup)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if (groupID == nil && previousGroup == nil) || (groupID != nil && previousGroup != nil && *groupID == *previousGroup) {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE hosts SET group_id=$2 WHERE id=$1", id, groupID); err != nil {
		return managementError(err)
	}
	detail := auth.AuditDetail{
		Outcome: "succeeded", ActorType: "user", ActorID: actor.ID,
		ResourceType: "asset", ResourceName: name, ResourceContext: address,
		HostID: id, HostName: name, ChangedFields: []string{"group_id"},
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "asset.update", strconv.FormatInt(int64(id), 10), detail); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SaveGroup(ctx context.Context, actor *auth.User, id idgen.ID, input Group) (idgen.ID, error) {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 128 {
		return 0, ErrInvalid
	}
	tx, err := s.adminTx(ctx, actor)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// The shared management lock serializes graph mutations and host assignment.
	action := "asset.group.update"
	var previousName string
	if id == 0 {
		id = s.ids.NewID()
		action = "asset.group.create"
		_, err = tx.ExecContext(ctx, "INSERT INTO asset_groups(id,name,parent_id) VALUES($1,$2,$3)", id, input.Name, input.ParentID)
	} else {
		if err := tx.QueryRowContext(ctx, "SELECT name FROM asset_groups WHERE id=$1 FOR UPDATE", id).Scan(&previousName); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return 0, ErrNotFound
			}
			return 0, err
		}
		var result sql.Result
		result, err = tx.ExecContext(ctx, "UPDATE asset_groups SET name=$2,parent_id=$3 WHERE id=$1", id, input.Name, input.ParentID)
		if err == nil {
			if n, _ := result.RowsAffected(); n == 0 {
				return 0, ErrNotFound
			}
		}
	}
	if err != nil {
		return 0, managementError(err)
	}
	var invalid bool
	// A rootless cycle is not reached; compare reachable node count as well.
	err = tx.QueryRowContext(ctx, `WITH RECURSIVE tree AS (
 SELECT id,1 AS depth FROM asset_groups WHERE parent_id IS NULL
 UNION ALL SELECT g.id,t.depth+1 FROM asset_groups g JOIN tree t ON g.parent_id=t.id WHERE t.depth<4
) SELECT EXISTS(SELECT 1 FROM tree WHERE depth>3) OR (SELECT count(*) FROM tree)<>(SELECT count(*) FROM asset_groups)`).Scan(&invalid)
	if err != nil {
		return 0, err
	}
	if invalid {
		return 0, ErrInvalid
	}
	detail := auth.AuditDetail{
		Outcome: "succeeded", ActorType: "user", ActorID: actor.ID,
		ResourceType: "asset_group", ResourceName: input.Name,
	}
	if previousName != input.Name {
		detail.PreviousResourceName = previousName
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, action, strconv.FormatInt(int64(id), 10), detail); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *Store) DeleteGroup(ctx context.Context, actor *auth.User, id idgen.ID) error {
	tx, err := s.adminTx(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var name string
	if err := tx.QueryRowContext(ctx, "SELECT name FROM asset_groups WHERE id=$1 FOR UPDATE", id).Scan(&name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM asset_groups WHERE id=$1", id)
	if err != nil {
		return managementError(err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "asset.group.delete", strconv.FormatInt(int64(id), 10), auth.AuditDetail{
		Outcome: "succeeded", ActorType: "user", ActorID: actor.ID,
		ResourceType: "asset_group", ResourceName: name,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// AllowsPersonalSpaceMount reports the administrator setting. The caller
// must separately authorize the user's action on the asset.
func (s *Store) AllowsPersonalSpaceMount(ctx context.Context, id idgen.ID) (bool, error) {
	var allowed bool
	err := s.db.QueryRowContext(ctx, "SELECT allow_personal_space_mount FROM hosts WHERE id=$1 AND removed_at IS NULL", id).Scan(&allowed)
	return allowed, err
}

// HostName captures the current asset label for an operation's audit snapshot.
// Callers must authorize asset access first; this read does not grant access.
func (s *Store) HostName(ctx context.Context, id idgen.ID) (string, error) {
	var name string
	err := s.db.QueryRowContext(ctx, "SELECT name FROM hosts WHERE id=$1", id).Scan(&name)
	return name, err
}
