package personalspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/spaceowner"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

func capacityTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		if os.Getenv("OPSCAIRN_CI") == "1" {
			t.Fatal("CI capacity validation requires OPSCAIRN_TEST_DSN")
		}
		t.Skip("no temporary PostgreSQL configured")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || (cfg.Host != "127.0.0.1" && cfg.Host != "localhost") || cfg.Database != "opscairn_ci" {
		t.Fatal("capacity tests require the isolated loopback opscairn_ci database")
	}
	admin := stdlib.OpenDB(*cfg)
	name := "opscairn_capacity_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec("CREATE DATABASE " + name + " TEMPLATE template0"); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	cfg.Database = name
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() {
		db.Close()
		if _, err := admin.Exec("DROP DATABASE " + name); err != nil {
			t.Error(err)
		}
		admin.Close()
	})
	schema, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	return db
}

// Exercise Panel’s in-process storage API with a deterministic capacity backend.
type capacityOwnerBackend struct {
	mu     sync.Mutex
	spaces map[string]spaceowner.Space
}

func (b *capacityOwnerBackend) EnsureSpace(_ context.Context, key string, capacity int64) (spaceowner.Space, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	space := b.spaces[key]
	space.UserKey = key
	space.CapacityBytes = capacity
	space.FilesystemAvailableBytes = 32 << 40
	space.UsageUpdatedAt = time.Now().UTC()
	b.spaces[key] = space
	return space, nil
}

func (b *capacityOwnerBackend) Stats(_ context.Context, key string) (spaceowner.Space, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	space, found := b.spaces[key]
	if !found {
		return spaceowner.Space{}, spaceowner.ErrNotFound
	}
	return space, nil
}

func (*capacityOwnerBackend) CreateLease(context.Context, spaceowner.Lease) error { return nil }
func (*capacityOwnerBackend) RemoveLease(context.Context, spaceowner.Lease) error { return nil }

func TestCapacityDefaultsOverridesAndAuthorization(t *testing.T) {
	db := capacityTestDB(t)
	ctx := context.Background()
	if _, err := db.Exec(`
INSERT INTO users (id,username,password_hash,role) VALUES
    (101,'capacity-admin','unused','admin'),
    (102,'capacity-user','unused','user'),
    (103,'capacity-legacy','unused','user');
INSERT INTO personal_spaces(user_id,capacity_bytes) VALUES (103,3221225472)`); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(4)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	store := inventory.NewStore(db, ids)
	backend := &capacityOwnerBackend{spaces: make(map[string]spaceowner.Space)}
	owner, err := spaceowner.NewService(backend, "127.0.0.1:1445")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.PersonalSpace{Enabled: true, DefaultCapacityBytes: 2 << 30}
	first := New(db, owner, nil, audit, access, store, cfg, 4)
	second := New(db, owner, nil, audit, access, store, cfg, 5)
	t.Cleanup(first.Close)
	t.Cleanup(second.Close)
	settings := systemsettings.New(db, audit).WithPersonalSpaceDefault(cfg.DefaultCapacityBytes)
	admin := &auth.User{ID: 101, Username: "capacity-admin", Enabled: true}
	user := &auth.User{ID: 102, Username: "capacity-user", Role: "admin", Enabled: true}
	checkView := func(service *Service, actor *auth.User, target idgen.ID, expectedDefault, expectedCapacity int64, source string) View {
		t.Helper()
		view, err := service.View(ctx, actor, target)
		if err != nil {
			t.Fatal(err)
		}
		if view.DefaultCapacityBytes != idgen.Long(expectedDefault) || view.ConfiguredCapacityBytes != idgen.Long(expectedCapacity) || view.CapacitySource != source || view.QuotaEnforced {
			t.Fatalf("unexpected capacity view: %+v", view)
		}
		if source == "default" && view.CapacityOverrideBytes != nil {
			t.Fatal("inherited capacity exposes an override")
		}
		if source == "override" && (view.CapacityOverrideBytes == nil || *view.CapacityOverrideBytes != idgen.Long(expectedCapacity)) {
			t.Fatal("explicit capacity lost its override")
		}
		space, err := owner.Stats(ctx, userKey(target))
		if err != nil || space.CapacityBytes != expectedCapacity {
			t.Fatalf("effective capacity not synchronized to local storage: %+v %v", space, err)
		}
		return view
	}
	checkNull := func() {
		t.Helper()
		var override sql.NullInt64
		if err := db.QueryRow("SELECT capacity_bytes FROM personal_spaces WHERE user_id=102").Scan(&override); err != nil || override.Valid {
			t.Fatalf("inherited capacity was persisted as an override: %+v %v", override, err)
		}
	}
	if view := checkView(first, user, 102, 2<<30, 2<<30, "default"); view.CanManageCapacity {
		t.Fatal("ordinary user's forged role enabled capacity management")
	}
	checkNull()
	checkView(first, admin, 103, 2<<30, 3<<30, "override")
	if _, err := settings.Put(ctx, admin, systemsettings.PersonalSpaceDefaultCapacityBytes, json.RawMessage(`"4294967296"`), 0); err != nil {
		t.Fatal(err)
	}
	if space, err := second.Ensure(ctx, user, 102); err != nil || space.CapacityBytes != 4<<30 {
		t.Fatalf("another service did not apply updated default on access: %+v %v", space, err)
	}
	checkView(second, user, 102, 4<<30, 4<<30, "default")
	if _, err := first.SetCapacity(ctx, admin, 102, 6<<30); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Put(ctx, admin, systemsettings.PersonalSpaceDefaultCapacityBytes, json.RawMessage(`"8589934592"`), 1); err != nil {
		t.Fatal(err)
	}
	checkView(second, user, 102, 8<<30, 6<<30, "override")
	checkView(second, admin, 103, 8<<30, 3<<30, "override")
	if _, err := first.ClearCapacity(ctx, admin, 102); err != nil {
		t.Fatal(err)
	}
	checkView(second, user, 102, 8<<30, 8<<30, "default")
	checkNull()
	if _, err := settings.Put(ctx, admin, systemsettings.PersonalSpaceDefaultCapacityBytes, json.RawMessage(`"9663676416"`), 2); err != nil {
		t.Fatal(err)
	}
	checkView(first, user, 102, 9<<30, 9<<30, "default")
	for _, capacity := range []int64{0, (256 << 20) - 1, (16 << 40) + 1} {
		if _, err := first.SetCapacity(ctx, admin, 102, capacity); !errors.Is(err, authz.ErrInvalid) {
			t.Fatalf("invalid capacity accepted: %d %v", capacity, err)
		}
	}
	if _, err := first.SetCapacity(ctx, user, 102, 1<<30); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("ordinary user set own override: %v", err)
	}
	if _, err := first.ClearCapacity(ctx, user, 102); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("ordinary user cleared own override: %v", err)
	}
	if _, err := first.View(ctx, user, 103); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("ordinary user viewed another user's capacity: %v", err)
	}
	checkNull()
	backend.mu.Lock()
	space := backend.spaces[userKey(102)]
	space.UsedBytes = 768 << 20
	backend.spaces[userKey(102)] = space
	backend.mu.Unlock()
	view, err := first.SetCapacity(ctx, admin, 102, 256<<20)
	if err != nil || view.State != "over_capacity" || view.UsedBytes != 768<<20 || view.AvailableBytes != 0 {
		t.Fatalf("decreasing soft allowance changed usage or hid over-capacity: %+v %v", view, err)
	}
	view, err = first.SetCapacity(ctx, admin, 102, 16<<40)
	if err != nil || view.State != "ready" || view.UsedBytes != 768<<20 {
		t.Fatalf("maximum override rejected or changed usage: %+v %v", view, err)
	}
	if _, err := first.ClearCapacity(ctx, admin, 102); err != nil {
		t.Fatal(err)
	}
	checkNull()
	for _, action := range []string{"create.requested", "create.result", "capacity.requested", "capacity.result"} {
		var count int
		if err := db.QueryRow("SELECT count(*) FROM audit_logs WHERE action=$1 AND target='102'", "personal_space."+action).Scan(&count); err != nil || count == 0 {
			t.Fatalf("missing %s audit: %d %v", action, count, err)
		}
	}
	var invalid int
	if err := db.QueryRow(`SELECT count(*) FROM (SELECT detail->>'operation_id' FROM audit_logs
        WHERE action LIKE 'personal_space.capacity.%' AND target='102'
        GROUP BY detail->>'operation_id' HAVING detail->>'operation_id' IS NULL OR count(*)<>2 OR count(DISTINCT action)<>2) unmatched`).Scan(&invalid); err != nil || invalid != 0 {
		t.Fatalf("capacity changes were not paired per request: %d %v", invalid, err)
	}
	if _, err := db.Exec("UPDATE users SET enabled=false WHERE id IN (101,102)"); err != nil {
		t.Fatal(err)
	}
	if _, err := first.View(ctx, user, 102); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("disabled user retained own space access: %v", err)
	}
	if _, err := first.ClearCapacity(ctx, admin, 102); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("disabled administrator cleared override: %v", err)
	}
}

func TestOwnUsageReadsOnlyCurrentSpace(t *testing.T) {
	db := capacityTestDB(t)
	ctx := t.Context()
	if _, err := db.Exec(`
INSERT INTO users (id,username,password_hash,role) VALUES
  (101,'usage-admin','unused','admin'), (102,'usage-user','unused','user'), (103,'usage-empty','unused','user');
INSERT INTO personal_spaces(user_id,capacity_bytes) VALUES(101,3221225472), (102,536870912)`); err != nil {
		t.Fatal(err)
	}
	backend := &capacityOwnerBackend{spaces: map[string]spaceowner.Space{
		"u101": {UsedBytes: 8128},
		"u102": {UsedBytes: 4096},
	}}
	owner, err := spaceowner.NewService(backend, "127.0.0.1:1445")
	if err != nil {
		t.Fatal(err)
	}
	service := New(db, owner, nil, nil, authz.NewService(db, nil, nil), nil,
		config.PersonalSpace{Enabled: true, DefaultCapacityBytes: 1 << 30}, 1)
	t.Cleanup(service.Close)
	for _, tc := range []struct {
		user     idgen.ID
		used     idgen.Long
		capacity idgen.Long
	}{
		{101, 8128, 3 << 30},
		{102, 4096, 512 << 20},
		{103, 0, 1 << 30},
	} {
		got, err := service.OwnUsage(ctx, &auth.User{ID: tc.user})
		if err != nil || got != (Usage{UsedBytes: tc.used, CapacityBytes: tc.capacity}) {
			t.Fatalf("user %d: usage %+v (%v)", tc.user, got, err)
		}
	}
	var provisioned bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM personal_spaces WHERE user_id=103)").Scan(&provisioned); err != nil || provisioned {
		t.Fatalf("dashboard provisioned a space: %v (%v)", provisioned, err)
	}
	if _, err := owner.Stats(ctx, "u103"); spaceowner.Code(err) != "not_found" {
		t.Fatalf("dashboard created a directory: %v", err)
	}
	if _, err := service.OwnUsage(ctx, &auth.User{ID: 999}); err == nil {
		t.Fatal("a missing user received storage statistics")
	}
}
