package api

import (
	"context"
	"encoding/base64"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

func TestSSHManagementTransactionAuthority(t *testing.T) {
	db := terminalTestDB(t)
	ids, _ := idgen.New(993)
	audit := auth.NewService(db, time.Hour, 4, ids)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, _, err := audit.CreateUserWithRole(ctx, "ssh-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := audit.CreateUserWithRole(ctx, "other-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	host := ids.NewID()
	if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES($1,'ssh-authority')", host); err != nil {
		t.Fatal(err)
	}
	manager := authz.NewService(db, audit, ids)
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	service := sshaccess.NewService(db, ids, vault, manager, audit)
	port, _ := sshIdentityServer(t)
	req := sshaccess.CreateRequest{Name: "authority", Address: "127.0.0.1", Port: port, Username: "test", AuthType: "ssh_password", Password: "test-only-password"}
	connection, err := service.Create(ctx, admin, host, req)
	if err != nil {
		t.Fatal("authorized config creation failed", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if ok, err := manager.CanManageSSHInTx(ctx, tx, admin, host); err != nil || !ok {
		t.Fatal("transaction authorization failed", err)
	}
	changed := make(chan error, 1)
	go func() { changed <- manager.UpdateUser(ctx, other, admin.ID, "user", true, nil) }()
	select {
	case err := <-changed:
		t.Fatal("role change overtook locked config write", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-changed; err != nil {
		t.Fatal(err)
	}
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if ok, err := manager.CanManageSSHInTx(ctx, tx, admin, host); err != nil || ok {
		t.Fatal("stale administrator retained config authority", err)
	}
	tx.Rollback()
	if err := service.Delete(ctx, admin, host, connection.ID); err != sshaccess.ErrDenied {
		t.Fatal("demoted admin deleted connection", err)
	}
	if err := service.Delete(ctx, other, host, connection.ID); err != nil {
		t.Fatal("current admin could not delete connection", err)
	}
}
