package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func latestGrantAudit(t *testing.T, db *sql.DB, action string, target idgen.ID) auth.AuditDetail {
	t.Helper()
	var raw []byte
	if err := db.QueryRow("SELECT detail FROM audit_logs WHERE action=$1 AND target=$2 ORDER BY id DESC LIMIT 1", action, fmt.Sprint(target)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var detail auth.AuditDetail
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatal(err)
	}
	return detail
}

func TestBulkAssetGrantNamesAndPermissionChanges(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(976)
	service := auth.NewService(db, time.Hour, 4, ids)
	admin, _, err := service.CreateUserWithRole(ctx, "grant-audit-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, _, err := service.CreateUserWithRole(ctx, "grant-audit-user", "user")
	if err != nil {
		t.Fatal(err)
	}
	manager := authz.NewService(db, service, ids)
	hostID := ids.NewID()
	const originalName = "批量授权资产"
	if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES($1,$2)", hostID, originalName); err != nil {
		t.Fatal(err)
	}
	connection := insertGrantTestSSH(t, db, ids, hostID, "audit")
	grant := authz.Grant{HostID: hostID, SSHConnectionIDs: []idgen.ID{connection}}
	if err := manager.ReplaceGrants(ctx, admin, user.ID, []authz.Grant{grant}); err != nil {
		t.Fatal(err)
	}
	initial := latestGrantAudit(t, db, "user.grants.replace", user.ID)
	if len(initial.RelatedResources) != 2 {
		t.Fatal("new grant omitted actual asset or SSH connection")
	}
	item := initial.RelatedResources[0]
	if item.ResourceType != "asset" || item.ResourceName != originalName || item.ChangeKind != "granted" || !slices.Equal(item.Permissions, []string{"visible", "ssh_terminal"}) {
		t.Fatalf("incorrect granted asset snapshot: %+v", item)
	}
	if ssh := initial.RelatedResources[1]; ssh.ResourceType != "ssh_connection" || ssh.ResourceID != connection || ssh.ResourceName != "audit" || ssh.ChangeKind != "granted" {
		t.Fatalf("incorrect granted SSH snapshot: %+v", ssh)
	}
	if err := manager.ReplaceGrants(ctx, admin, user.ID, []authz.Grant{grant}); err != nil {
		t.Fatal(err)
	}
	if len(latestGrantAudit(t, db, "user.grants.replace", user.ID).RelatedResources) != 0 {
		t.Fatal("unchanged grant invented a permission change")
	}
	grant.AgentTerminal, grant.SSHConnectionIDs = true, []idgen.ID{}
	if err := manager.ReplaceGrants(ctx, admin, user.ID, []authz.Grant{grant}); err != nil {
		t.Fatal(err)
	}
	updated := latestGrantAudit(t, db, "user.grants.replace", user.ID)
	if len(updated.RelatedResources) != 2 || updated.RelatedResources[1].ChangeKind != "revoked" || updated.RelatedResources[1].ResourceID != connection || updated.RelatedResources[0].ChangeKind != "updated" || !slices.Equal(updated.RelatedResources[0].PreviousPermissions, []string{"visible", "ssh_terminal"}) || !slices.Equal(updated.RelatedResources[0].Permissions, []string{"visible", "agent_terminal"}) {
		t.Fatal("changed grant lost previous or new permissions")
	}
	if err := manager.ReplaceGrants(ctx, admin, user.ID, nil); err != nil {
		t.Fatal(err)
	}
	revoked := latestGrantAudit(t, db, "user.grants.replace", user.ID)
	if len(revoked.RelatedResources) != 1 || revoked.RelatedResources[0].ChangeKind != "revoked" || revoked.RelatedResources[0].ResourceName != originalName || !slices.Equal(revoked.RelatedResources[0].PreviousPermissions, []string{"visible", "agent_terminal"}) {
		t.Fatal("clearing grants lost revoked asset name or permissions")
	}
	if _, err := db.Exec("UPDATE hosts SET name='更名后的资产' WHERE id=$1", hostID); err != nil {
		t.Fatal(err)
	}
	if latestGrantAudit(t, db, "user.grants.replace", user.ID).RelatedResources[0].ResourceName != originalName {
		t.Fatal("source rename rewrote historical revoked asset name")
	}
	if allowed, err := manager.CanAccessHost(ctx, user, hostID); err != nil || allowed {
		t.Fatal("audit snapshot changed revocation semantics")
	}
}

func TestBulkDatabaseGrantNamesAndRevocation(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(977)
	service := auth.NewService(db, time.Hour, 4, ids)
	admin, _, err := service.CreateUserWithRole(ctx, "db-grant-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, _, err := service.CreateUserWithRole(ctx, "db-grant-user", "user")
	if err != nil {
		t.Fatal(err)
	}
	manager := authz.NewService(db, service, ids)
	connection, credential := ids.NewID(), ids.NewID()
	// This integration checks platform ACL metadata; it never opens a target DB.
	if _, err := db.Exec("INSERT INTO database_credentials(id,ciphertext) VALUES($1,'acl-test-envelope'::bytea)", credential); err != nil {
		t.Fatal(err)
	}
	const connectionName = "批量数据库授权目标"
	if _, err := db.Exec(`INSERT INTO database_connections(id,name,engine,address,port,database_name,username,tls_mode,credential_id)
VALUES($1,$2,'postgres','127.0.0.1',5432,'opscairn_workspace','opscairn_ci','require',$3)`, connection, connectionName, credential); err != nil {
		t.Fatal(err)
	}
	grant := authz.DatabaseGrant{UserID: user.ID, Access: authz.DatabaseReadOnly}
	if err := manager.SetDatabaseGrants(ctx, admin, connection, []authz.DatabaseGrant{grant}); err != nil {
		t.Fatal(err)
	}
	initial := latestGrantAudit(t, db, "database.grants.replace", connection)
	if initial.ResourceType != "database_connection" || initial.ResourceName != connectionName || initial.ConnectionName != connectionName || len(initial.RelatedResources) != 1 {
		t.Fatal("database grant lost named primary target")
	}
	item := initial.RelatedResources[0]
	if item.ResourceType != "user" || item.ResourceName != user.Username || item.ChangeKind != "granted" || !slices.Equal(item.Permissions, []string{"visible"}) {
		t.Fatalf("incorrect granted user snapshot: %+v", item)
	}
	if err := manager.SetDatabaseGrants(ctx, admin, connection, []authz.DatabaseGrant{grant}); err != nil {
		t.Fatal(err)
	}
	if len(latestGrantAudit(t, db, "database.grants.replace", connection).RelatedResources) != 0 {
		t.Fatal("unchanged database grant invented a change")
	}
	grant.Access = authz.DatabaseReadWrite
	if err := manager.SetDatabaseGrants(ctx, admin, connection, []authz.DatabaseGrant{grant}); err != nil {
		t.Fatal(err)
	}
	updated := latestGrantAudit(t, db, "database.grants.replace", connection)
	if len(updated.RelatedResources) != 1 || updated.RelatedResources[0].ChangeKind != "updated" || !slices.Equal(updated.RelatedResources[0].PreviousPermissions, []string{"visible"}) || !slices.Equal(updated.RelatedResources[0].Permissions, []string{"visible", "execute_sql"}) {
		t.Fatal("database grant lost execute permission change")
	}
	if err := manager.SetDatabaseGrants(ctx, admin, connection, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE users SET username='db-user-renamed' WHERE id=$1", user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE database_connections SET name='改名后的数据库' WHERE id=$1", connection); err != nil {
		t.Fatal(err)
	}
	revoked := latestGrantAudit(t, db, "database.grants.replace", connection)
	if revoked.ResourceName != connectionName || len(revoked.RelatedResources) != 1 || revoked.RelatedResources[0].ResourceName != user.Username || revoked.RelatedResources[0].ChangeKind != "revoked" || !slices.Equal(revoked.RelatedResources[0].PreviousPermissions, []string{"visible", "execute_sql"}) {
		t.Fatal("cleared grants lost original database or user snapshot")
	}
	if allowed, err := manager.CanAccessDatabase(ctx, user, connection, false); err != nil || allowed {
		t.Fatal("audit snapshot changed database revocation semantics")
	}
}

func TestDatabaseGrantEditsPreserveOtherRows(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, _ := idgen.New(977)
	account := auth.NewService(db, time.Hour, 4, ids)
	create := func(name, role string) *auth.User {
		t.Helper()
		user, _, err := account.CreateUserWithRole(ctx, name, role)
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	admin := create("edit-admin", "admin")
	user := create("edit-user", "user")
	other := create("edit-other", "user")
	connection := func(engine string) idgen.ID {
		t.Helper()
		credential, id := ids.NewID(), ids.NewID()
		if _, err := db.Exec("INSERT INTO database_credentials(id,ciphertext) VALUES($1,'fixture'::bytea)", credential); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO database_connections(id,name,engine,address,port,database_name,username,tls_mode,credential_id,oracle_mode)
VALUES($1,$2,$2,'127.0.0.1',15432,'fixture','fixture','require',$3,CASE WHEN $2='oracle' THEN 'thin' ELSE '' END)`, id, engine, credential); err != nil {
			t.Fatal(err)
		}
		return id
	}
	postgres, mysql, oracle := connection("postgres"), connection("mysql"), connection("oracle")
	manager := authz.NewService(db, account, ids)
	edit := func(id idgen.ID, expected, access authz.DatabaseAccess) authz.DatabaseGrantEdit {
		return authz.DatabaseGrantEdit{ID: id, Expected: expected, Access: access}
	}
	expect := func(subject *auth.User, connection idgen.ID, want authz.DatabaseAccess) {
		t.Helper()
		if access, err := manager.DatabaseAccess(ctx, subject, connection); access != want || err != nil {
			t.Fatalf("access: got %v want %v err=%v", access, want, err)
		}
	}

	none, read, write := authz.DatabaseNone, authz.DatabaseReadOnly, authz.DatabaseReadWrite
	if err := manager.PatchConnectionDatabaseGrants(ctx, admin, postgres, []authz.DatabaseGrantEdit{
		edit(other.ID, none, write),
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.PatchUserDatabaseGrants(ctx, admin, user.ID, []authz.DatabaseGrantEdit{
		edit(postgres, none, read), edit(mysql, none, write),
	}); err != nil {
		t.Fatal(err)
	}
	expect(user, postgres, read)
	expect(user, mysql, write)
	expect(other, postgres, write)
	items, err := manager.UserDatabaseGrants(ctx, admin, user.ID)
	if err != nil || len(items) != 3 || items[2].ID != oracle || items[2].Access != none {
		t.Fatalf("unexpected connection list: %+v %v", items, err)
	}
	for _, tc := range []struct {
		edit authz.DatabaseGrantEdit
		want error
	}{
		{edit(mysql, none, read), authz.ErrGrantConflict},
		{edit(oracle, none, read), authz.ErrInvalid},
	} {
		err := manager.PatchUserDatabaseGrants(ctx, admin, user.ID, []authz.DatabaseGrantEdit{
			edit(postgres, read, none), tc.edit,
		})
		if !errors.Is(err, tc.want) {
			t.Fatalf("batch rejection: got %v want %v", err, tc.want)
		}
		expect(user, postgres, read)
	}
	if err := manager.PatchConnectionDatabaseGrants(ctx, admin, postgres, []authz.DatabaseGrantEdit{
		edit(user.ID, read, none),
	}); err != nil {
		t.Fatal(err)
	}
	expect(user, postgres, none)
	expect(other, postgres, write)
	expect(user, mysql, write)
	audit := latestGrantAudit(t, db, "database.grants.replace", postgres)
	if len(audit.RelatedResources) != 1 || audit.RelatedResources[0].ResourceName != user.Username || audit.RelatedResources[0].ChangeKind != "revoked" {
		t.Fatalf("unexpected audit: %+v", audit.RelatedResources)
	}
}
