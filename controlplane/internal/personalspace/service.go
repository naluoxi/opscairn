// Package personalspace owns personal file access and temporary asset mounts.
// Ordinary SMB sharing semantics apply; there is no whole-space writer lease.
package personalspace

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/spaceowner"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

var ErrDisabled = errors.New("个人空间未启用")

type sessionAuditor interface {
	ResolveSession(context.Context, string) (*auth.User, error)
	AuditEvent(context.Context, string, string, string, auth.AuditDetail) error
}
type mountInventory interface {
	HostIDByAgent(context.Context, string) (idgen.ID, error)
	HostName(context.Context, idgen.ID) (string, error)
}

type storage interface {
	EnsureSpace(context.Context, string, int64) (spaceowner.Space, error)
	Stats(context.Context, string) (spaceowner.Space, error)
	List(context.Context, string, string) ([]spaceowner.Entry, error)
	Mkdir(context.Context, string, string) error
	Remove(context.Context, string, string) error
	UploadFromAsset(context.Context, string, string, bool, int64, io.Reader, int64) (spaceowner.Entry, error)
	DownloadVersion(context.Context, string, string, string) (io.ReadCloser, spaceowner.Entry, error)
	Acquire(context.Context, string, string, time.Time) (spaceowner.Lease, error)
	Renew(context.Context, string, string, time.Time) (spaceowner.Lease, error)
	Release(context.Context, string, string) error
	DialLease(context.Context, string, string) (net.Conn, error)
}

type Service struct {
	db        *sql.DB
	owner     storage
	hub       *agentapi.Hub
	auth      sessionAuditor
	access    authz.Authorizer
	inventory mountInventory
	config    config.PersonalSpace
	settings  *systemsettings.Service
	node      int
	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.Mutex
	mounts    map[string]*mountEntry
	wg        sync.WaitGroup
	closing   bool
	started   bool
}

type View struct {
	Enabled                 bool        `json:"enabled"`
	State                   string      `json:"state"`
	ConfiguredCapacityBytes idgen.Long  `json:"configured_capacity_bytes"`
	DefaultCapacityBytes    idgen.Long  `json:"default_capacity_bytes"`
	CapacityOverrideBytes   *idgen.Long `json:"capacity_override_bytes"`
	CapacitySource          string      `json:"capacity_source"`
	TotalBytes              idgen.Long  `json:"total_bytes"`
	AvailableBytes          idgen.Long  `json:"available_bytes"`
	UsedBytes               idgen.Long  `json:"used_bytes"`
	CanManageCapacity       bool        `json:"can_manage_capacity"`
	QuotaEnforced           bool        `json:"quota_enforced"`
	UsageUpdatedAt          time.Time   `json:"usage_updated_at"`
}

type Entry struct {
	Version    string     `json:"version,omitempty"`
	OriginHost idgen.ID   `json:"origin_host,omitempty"`
	Name       string     `json:"name"`
	Directory  bool       `json:"directory"`
	Size       idgen.Long `json:"size"`
	Modified   time.Time  `json:"modified"`
}

func New(db *sql.DB, owner storage, hub *agentapi.Hub, audit *auth.Service, access authz.Authorizer, inventory *inventory.Store, cfg config.PersonalSpace, node int) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	settings := systemsettings.New(db, audit).WithPersonalSpaceDefault(cfg.DefaultCapacityBytes)
	return &Service{db: db, owner: owner, hub: hub, auth: audit, access: access, inventory: inventory, config: cfg, settings: settings, node: node, ctx: ctx, cancel: cancel, mounts: make(map[string]*mountEntry)}
}

func (s *Service) Enabled() bool { return s != nil && s.config.Enabled }

func (s *Service) IsAdmin(ctx context.Context, actor *auth.User) (bool, error) {
	if actor == nil || actor.ID <= 0 {
		return false, authz.ErrDenied
	}
	manager, ok := s.access.(*authz.Service)
	if !ok {
		return false, authz.ErrDenied
	}
	return manager.IsAdmin(ctx, actor)
}

func (s *Service) Authorize(ctx context.Context, actor *auth.User, target idgen.ID) error {
	if !s.Enabled() {
		return ErrDisabled
	}
	if actor == nil || actor.ID <= 0 || target <= 0 {
		return authz.ErrDenied
	}
	var enabled bool
	if err := s.db.QueryRowContext(ctx, "SELECT enabled FROM users WHERE id=$1", actor.ID).Scan(&enabled); err != nil {
		return err
	}
	if !enabled {
		return authz.ErrDenied
	}
	if actor.ID != target {
		allowed, err := s.IsAdmin(ctx, actor)
		if err != nil {
			return err
		}
		if !allowed {
			return authz.ErrDenied
		}
	}
	var exists bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND removed_at IS NULL)", target).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return authz.ErrNotFound
	}
	return nil
}

func userKey(user idgen.ID) string { return "u" + strconv.FormatInt(int64(user), 10) }

type capacityConfig struct {
	defaultBytes int64
	override     *idgen.Long
}

func (c capacityConfig) effective() int64 {
	if c.override != nil {
		return int64(*c.override)
	}
	return c.defaultBytes
}

func (s *Service) capacityConfig(ctx context.Context, user idgen.ID) (capacityConfig, error) {
	settings := s.settings
	if settings == nil {
		settings = systemsettings.New(s.db, nil).WithPersonalSpaceDefault(s.config.DefaultCapacityBytes)
	}
	defaultBytes, err := settings.PersonalSpaceDefault(ctx)
	if err != nil {
		return capacityConfig{}, err
	}
	var override sql.NullInt64
	err = s.db.QueryRowContext(ctx, `INSERT INTO personal_spaces(user_id,capacity_bytes) VALUES($1,NULL)
ON CONFLICT(user_id) DO UPDATE SET user_id=EXCLUDED.user_id RETURNING capacity_bytes`, user).Scan(&override)
	if err != nil {
		return capacityConfig{}, err
	}
	result := capacityConfig{defaultBytes: defaultBytes}
	if override.Valid {
		value := idgen.Long(override.Int64)
		result.override = &value
	}
	return result, nil
}

func (s *Service) Capacity(ctx context.Context, user idgen.ID) (int64, error) {
	capacity, err := s.capacityConfig(ctx, user)
	return capacity.effective(), err
}

type Usage struct {
	UsedBytes     idgen.Long `json:"used_bytes"`
	CapacityBytes idgen.Long `json:"capacity_bytes"`
}

// OwnUsage reads the authenticated user's quota and usage without provisioning
// an empty personal space or touching another user's storage.
func (s *Service) OwnUsage(ctx context.Context, actor *auth.User) (Usage, error) {
	if actor == nil {
		return Usage{}, authz.ErrDenied
	}
	if err := s.Authorize(ctx, actor, actor.ID); err != nil {
		return Usage{}, err
	}
	defaultBytes, err := s.settings.PersonalSpaceDefault(ctx)
	if err != nil {
		return Usage{}, err
	}
	var usage Usage
	if err := s.db.QueryRowContext(ctx, `SELECT coalesce(
		(SELECT capacity_bytes FROM personal_spaces WHERE user_id=$1),$2)`, actor.ID, defaultBytes).Scan(&usage.CapacityBytes); err != nil {
		return Usage{}, err
	}
	space, err := s.owner.Stats(ctx, userKey(actor.ID))
	if err != nil && spaceowner.Code(err) != "not_found" {
		return Usage{}, err
	}
	usage.UsedBytes = idgen.Long(space.UsedBytes)
	return usage, nil
}

func (s *Service) Record(ctx context.Context, actor *auth.User, operationID, action, target, path, outcome string) error {
	if actor == nil || actor.ID <= 0 {
		return authz.ErrDenied
	}
	name := actor.Username
	if target != strconv.FormatInt(int64(actor.ID), 10) {
		if err := s.db.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1", target).Scan(&name); err != nil {
			return err
		}
	}
	return s.auth.AuditEvent(ctx, actor.Username, "personal_space."+action, target, auth.AuditDetail{
		OperationID: operationID, ActorID: actor.ID, ActorType: "user", ResourceType: "user", ResourceName: name, UserName: name,
		ResourceContext: "个人空间", Path: path, Outcome: outcome,
	})
}

func (s *Service) recordMount(ctx context.Context, actor *auth.User, mountID, action string, host idgen.ID, agent, path, outcome, code string) error {
	name, err := s.inventory.HostName(ctx, host)
	if err != nil {
		return err
	}
	detail := auth.AuditDetail{
		ActorID: actor.ID, ActorType: "user", ResourceType: "asset", ResourceName: name, HostName: name, AgentName: name,
		HostID: host, AgentID: agent, Path: path, Outcome: outcome,
	}
	if action != "unmount.result" {
		detail.OperationID = "personal_space:" + mountID
	}
	if outcome == "busy" {
		detail.Outcome = "failed"
		detail.ReasonCode = "conflict"
	} else if code == "agent_updating" {
		detail.ReasonCode = code
	}
	return s.auth.AuditEvent(ctx, actor.Username, "personal_space."+action, agent, detail)
}

func (s *Service) Ensure(ctx context.Context, actor *auth.User, target idgen.ID) (spaceowner.Space, error) {
	if err := s.Authorize(ctx, actor, target); err != nil {
		return spaceowner.Space{}, err
	}
	capacity, err := s.Capacity(ctx, target)
	if err != nil {
		return spaceowner.Space{}, err
	}
	space, err := s.owner.Stats(ctx, userKey(target))
	if err == nil {
		if space.CapacityBytes != capacity {
			return s.owner.EnsureSpace(ctx, userKey(target), capacity)
		}
		return space, nil
	}
	if spaceowner.Code(err) != "not_found" {
		return spaceowner.Space{}, err
	}
	operationID := auth.NewAuditOperation("personal_space")
	if err := s.Record(ctx, actor, operationID, "create.requested", strconv.FormatInt(int64(target), 10), "", "requested"); err != nil {
		return spaceowner.Space{}, err
	}
	space, err = s.owner.EnsureSpace(ctx, userKey(target), capacity)
	outcome := "succeeded"
	if err != nil {
		outcome = "unknown"
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if auditErr := s.Record(auditCtx, actor, operationID, "create.result", strconv.FormatInt(int64(target), 10), "", outcome); auditErr != nil {
		return spaceowner.Space{}, auditErr
	}
	return space, err
}

func (s *Service) View(ctx context.Context, actor *auth.User, target idgen.ID) (View, error) {
	if !s.Enabled() {
		return View{Enabled: false, State: "disabled"}, nil
	}
	space, err := s.Ensure(ctx, actor, target)
	if err != nil {
		return View{}, err
	}
	admin, err := s.IsAdmin(ctx, actor)
	if err != nil {
		return View{}, err
	}
	configured, err := s.capacityConfig(ctx, target)
	if err != nil {
		return View{}, err
	}
	capacity := configured.effective()
	state := "ready"
	if space.UsedBytes > capacity {
		state = "over_capacity"
	}
	available := max(int64(0), capacity-space.UsedBytes)
	available = min(available, space.FilesystemAvailableBytes)
	source := "default"
	if configured.override != nil {
		source = "override"
	}
	return View{
		Enabled:                 true,
		State:                   state,
		ConfiguredCapacityBytes: idgen.Long(capacity),
		DefaultCapacityBytes:    idgen.Long(configured.defaultBytes),
		CapacityOverrideBytes:   configured.override,
		CapacitySource:          source,
		TotalBytes:              idgen.Long(capacity),
		AvailableBytes:          idgen.Long(available),
		UsedBytes:               idgen.Long(space.UsedBytes),
		CanManageCapacity:       admin,
		QuotaEnforced:           false,
		UsageUpdatedAt:          space.UsageUpdatedAt,
	}, nil
}

func (s *Service) SetCapacity(ctx context.Context, actor *auth.User, target idgen.ID, capacity int64) (View, error) {
	return s.setCapacity(ctx, actor, target, &capacity)
}

func (s *Service) ClearCapacity(ctx context.Context, actor *auth.User, target idgen.ID) (View, error) {
	return s.setCapacity(ctx, actor, target, nil)
}

func (s *Service) setCapacity(ctx context.Context, actor *auth.User, target idgen.ID, override *int64) (result View, err error) {
	if err := s.Authorize(ctx, actor, target); err != nil {
		return View{}, err
	}
	admin, err := s.IsAdmin(ctx, actor)
	if err != nil {
		return View{}, err
	}
	if !admin {
		return View{}, authz.ErrDenied
	}
	if override != nil && (*override < 256<<20 || *override > 16<<40) {
		return View{}, authz.ErrInvalid
	}
	operationID := auth.NewAuditOperation("personal_space")
	if err := s.Record(ctx, actor, operationID, "capacity.requested", strconv.FormatInt(int64(target), 10), "", "requested"); err != nil {
		return View{}, err
	}
	defer func() {
		outcome := "succeeded"
		if err != nil {
			outcome = "unknown"
		}
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if auditErr := s.Record(auditCtx, actor, operationID, "capacity.result", strconv.FormatInt(int64(target), 10), "", outcome); auditErr != nil {
			err = errors.Join(err, auditErr)
		}
	}()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO personal_spaces(user_id,capacity_bytes) VALUES($1,$2)
ON CONFLICT(user_id) DO UPDATE SET capacity_bytes=EXCLUDED.capacity_bytes,updated_at=now()`, target, override); err != nil {
		return View{}, err
	}
	capacity, err := s.Capacity(ctx, target)
	if err != nil {
		return View{}, err
	}
	if _, err := s.owner.EnsureSpace(ctx, userKey(target), capacity); err != nil {
		return View{}, err
	}
	return s.View(ctx, actor, target)
}

func entryView(e spaceowner.Entry) Entry {
	return Entry{Version: e.Version, OriginHost: idgen.ID(e.OriginHost), Name: e.Name, Directory: e.Directory, Size: idgen.Long(e.Size), Modified: e.Modified}
}

func (s *Service) List(ctx context.Context, actor *auth.User, path string) ([]Entry, error) {
	if _, err := s.Ensure(ctx, actor, actor.ID); err != nil {
		return nil, err
	}
	entries, err := s.owner.List(ctx, userKey(actor.ID), path)
	if err != nil {
		return nil, err
	}
	result := make([]Entry, 0, len(entries))
	for _, entry := range entries {
		result = append(result, entryView(entry))
	}
	return result, nil
}

func (s *Service) Upload(ctx context.Context, actor *auth.User, path string, overwrite bool, size int64, body io.Reader) (Entry, error) {
	return s.UploadFromAsset(ctx, actor, path, overwrite, size, body, 0)
}

func (s *Service) UploadFromAsset(ctx context.Context, actor *auth.User, path string, overwrite bool, size int64, body io.Reader, origin idgen.ID) (Entry, error) {
	if _, err := s.Ensure(ctx, actor, actor.ID); err != nil {
		return Entry{}, err
	}
	entry, err := s.owner.UploadFromAsset(ctx, userKey(actor.ID), path, overwrite, size, body, int64(origin))
	return entryView(entry), err
}

func (s *Service) Download(ctx context.Context, actor *auth.User, path string) (io.ReadCloser, Entry, error) {
	return s.DownloadVersion(ctx, actor, path, "")
}

func (s *Service) DownloadVersion(ctx context.Context, actor *auth.User, path, version string) (io.ReadCloser, Entry, error) {
	if _, err := s.Ensure(ctx, actor, actor.ID); err != nil {
		return nil, Entry{}, err
	}
	body, entry, err := s.owner.DownloadVersion(ctx, userKey(actor.ID), path, version)
	return body, entryView(entry), err
}

func (s *Service) Mkdir(ctx context.Context, actor *auth.User, path string) error {
	if _, err := s.Ensure(ctx, actor, actor.ID); err != nil {
		return err
	}
	return s.owner.Mkdir(ctx, userKey(actor.ID), path)
}

func (s *Service) Remove(ctx context.Context, actor *auth.User, path string) error {
	if _, err := s.Ensure(ctx, actor, actor.ID); err != nil {
		return err
	}
	return s.owner.Remove(ctx, userKey(actor.ID), path)
}
