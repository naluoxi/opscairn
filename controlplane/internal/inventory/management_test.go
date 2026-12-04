package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func TestManagementAuditRetainsResourceNames(t *testing.T) {
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	server := stdlib.OpenDB(*config)
	t.Cleanup(func() { server.Close() })
	schema := "inventory_audit_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err := server.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Exec("DROP SCHEMA " + schema + " CASCADE") })
	config.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { db.Close() })
	source, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(source)); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(958)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "inventory-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(db, ids).WithManagement(authz.NewService(db, audit, ids), audit)
	host, err := store.SaveHost(ctx, admin, 0, HostInput{Name: "数据库主机", Address: "192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveHost(ctx, admin, host, HostInput{Name: "数据库主机（新名称）", Address: "192.0.2.11"}); err != nil {
		t.Fatal(err)
	}
	if name, err := store.HostName(ctx, host); err != nil || name != "数据库主机（新名称）" {
		t.Fatalf("current host name: %q, %v", name, err)
	}
	group, err := store.SaveGroup(ctx, admin, 0, Group{Name: "临时维护分组"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveGroup(ctx, admin, group, Group{Name: "待删除维护分组"}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteGroup(ctx, admin, group); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []struct {
		action, kind, name, previous, context string
		target                                idgen.ID
	}{
		{"asset.create", "asset", "数据库主机", "", "192.0.2.10", host},
		{"asset.update", "asset", "数据库主机（新名称）", "数据库主机", "192.0.2.11", host},
		{"asset.group.create", "asset_group", "临时维护分组", "", "", group},
		{"asset.group.update", "asset_group", "待删除维护分组", "临时维护分组", "", group},
		{"asset.group.delete", "asset_group", "待删除维护分组", "", "", group},
	} {
		var raw []byte
		if err := db.QueryRow("SELECT detail FROM audit_logs WHERE action=$1 AND target=$2", expected.action, strconv.FormatInt(int64(expected.target), 10)).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var detail auth.AuditDetail
		if err := json.Unmarshal(raw, &detail); err != nil {
			t.Fatal(err)
		}
		if detail.Outcome != "succeeded" || detail.ActorID != admin.ID || detail.ResourceType != expected.kind || detail.ResourceName != expected.name || detail.PreviousResourceName != expected.previous || detail.ResourceContext != expected.context {
			t.Fatalf("%s lost its recorded resource names: %+v", expected.action, detail)
		}
		if expected.kind == "asset" && (detail.HostID != host || detail.HostName != expected.name) {
			t.Fatalf("%s lost its asset association", expected.action)
		}
	}
	user, _, err := audit.CreateUser(ctx, "inventory-user")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveHost(ctx, user, host, HostInput{Name: "越权改名"}); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("ordinary user changed an asset")
	}
}
