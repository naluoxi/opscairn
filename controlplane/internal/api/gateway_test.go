package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"golang.org/x/crypto/ssh"
)

// Actual TCP and SSH direct-tcpip, with test-only SSH server authentication.
func forwardingSSHServer(t *testing.T) (int, string) {
	t.Helper()
	_, private, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(private)
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var connections []net.Conn
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			connections = append(connections, conn)
			mu.Unlock()
			go func() {
				defer conn.Close()
				server, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for request := range channels {
					var destination struct {
						Address    string
						Port       uint32
						Origin     string
						OriginPort uint32
					}
					if request.ChannelType() != "direct-tcpip" || ssh.Unmarshal(request.ExtraData(), &destination) != nil {
						request.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					target, err := net.DialTimeout("tcp", net.JoinHostPort(destination.Address, strconv.Itoa(int(destination.Port))), time.Second)
					if err != nil {
						request.Reject(ssh.ConnectionFailed, "unreachable")
						continue
					}
					channel, reqs, err := request.Accept()
					if err != nil {
						target.Close()
						continue
					}
					go ssh.DiscardRequests(reqs)
					go func() {
						defer target.Close()
						defer channel.Close()
						done := make(chan struct{})
						go func() {
							io.Copy(channel, target)
							channel.CloseWrite()
							close(done)
						}()
						io.Copy(target, channel)
						target.(*net.TCPConn).CloseWrite()
						<-done
					}()
				}
			}()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range connections {
			conn.Close()
		}
	})
	return listener.Addr().(*net.TCPAddr).Port, ssh.FingerprintSHA256(signer.PublicKey())
}

func TestGatewayTargetAuthorizationAndForwarding(t *testing.T) {
	db := terminalTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	ids, _ := idgen.New(983)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "gateway-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, _, err := audit.CreateUserWithRole(ctx, "gateway-user", "user")
	if err != nil {
		t.Fatal(err)
	}
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	svc := sshaccess.NewService(db, ids, vault, access, audit)
	paths := gateway.New(db, access, audit, agentapi.NewHub(), svc.GatewayClient)
	svc.WithGateway(paths)
	port, pin := forwardingSSHServer(t)
	gatewayHost, targetHost := ids.NewID(), ids.NewID()
	source, target, secret := ids.NewID(), ids.NewID(), ids.NewID()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err = db.Exec("INSERT INTO hosts(id,name) VALUES($1,'gateway'),($2,'target')", gatewayHost, targetHost)
	must(err)
	_, err = db.Exec("INSERT INTO credentials(id,kind,username,ciphertext) VALUES($1,'ssh_password','tester',$2)", secret, vault.Seal(strconv.FormatInt(int64(secret), 10), []byte(`{"password":"test-only"}`)))
	must(err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	defer listener.Close()
	targetPort := listener.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				io.Copy(conn, conn)
			}()
		}
	}()
	for _, item := range []struct {
		id, host idgen.ID
		port     int
	}{{source, gatewayHost, port}, {target, targetHost, targetPort}} {
		_, err = db.Exec(`INSERT INTO ssh_connections(id,host_id,name,address,port,username,credential_id,host_key_sha256,host_key_algorithm)
VALUES($1,$2,'test','127.0.0.1',$3,'tester',$4,$5,'ssh-ed25519')`, item.id, item.host, item.port, secret, pin)
		must(err)
	}
	must(access.SetHostGrant(ctx, admin, user.ID, authz.Grant{HostID: targetHost, SSHConnectionIDs: []idgen.ID{target}}, true))
	tx, err := access.AdminTransaction(ctx, admin)
	must(err)
	must(paths.Save(ctx, tx, "ssh", target, gateway.Path{SSH: source}, "127.0.0.1", targetPort))
	must(tx.Commit())
	if allowed, _ := access.CanPerformHost(ctx, user, gatewayHost, authz.SSHTerminal); allowed {
		t.Fatal("fixture accidentally grants gateway shell")
	}
	conn, err := paths.Dial(ctx, user, "ssh", target, "127.0.0.1", targetPort)
	must(err)
	defer conn.Close()
	var auditedCredential, auditedConnection string
	if err := db.QueryRow("SELECT detail->>'credential_id',detail->>'connection_id' FROM audit_logs WHERE action='gateway.open' AND target=$1 ORDER BY id DESC LIMIT 1", "ssh:"+strconv.FormatInt(int64(target), 10)).Scan(&auditedCredential, &auditedConnection); err != nil || auditedCredential != strconv.FormatInt(int64(secret), 10) || auditedConnection != strconv.FormatInt(int64(source), 10) {
		t.Fatal("gateway audit lost the actual gateway credential association")
	}
	var gatewayName, gatewayHostName string
	if err := db.QueryRow("SELECT detail->>'resource_name',detail->>'host_name' FROM audit_logs WHERE action='gateway.open' AND target=$1 ORDER BY id DESC LIMIT 1", "ssh:"+strconv.FormatInt(int64(target), 10)).Scan(&gatewayName, &gatewayHostName); err != nil || gatewayName != "test" || gatewayHostName != "gateway" {
		t.Fatal("gateway resource names were not sealed at admission")
	}
	// Admission storage failure must stop before any injected SSH connector.
	if _, err := db.Exec(`CREATE FUNCTION reject_gateway_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action='gateway.open' THEN RAISE EXCEPTION 'rejected'; END IF; RETURN NEW; END $$;
CREATE TRIGGER reject_gateway_audit BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_gateway_audit()`); err != nil {
		t.Fatal(err)
	}
	connectorCalled := false
	blocked := gateway.New(db, access, audit, agentapi.NewHub(), func(ctx context.Context, id idgen.ID) (*ssh.Client, error) {
		connectorCalled = true
		return svc.GatewayClient(ctx, id)
	})
	if _, err := blocked.Dial(ctx, user, "ssh", target, "127.0.0.1", targetPort); !errors.Is(err, auth.ErrAuditUnavailable) || connectorCalled {
		t.Fatal("audit failure did not stop gateway admission before its connector")
	}
	if _, err := db.Exec("DROP TRIGGER reject_gateway_audit ON audit_logs"); err != nil {
		t.Fatal(err)
	}
	// An injected connector which drops audit context cannot silently proceed.
	unobserved := gateway.New(db, access, audit, agentapi.NewHub(), func(_ context.Context, id idgen.ID) (*ssh.Client, error) {
		return svc.GatewayClient(context.Background(), id)
	})
	if _, err := unobserved.Dial(ctx, user, "ssh", target, "127.0.0.1", targetPort); !errors.Is(err, auth.ErrAuditInvalid) {
		t.Fatal("gateway accepted a connector without credential identity verification")
	}
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, err = conn.Write([]byte("gateway-echo"))
	must(err)
	buf := make([]byte, len("gateway-echo"))
	_, err = io.ReadFull(conn, buf)
	must(err)
	if string(buf) != "gateway-echo" {
		t.Fatal("forwarded payload changed")
	}
	if _, err := paths.Dial(ctx, user, "ssh", target, "127.0.0.1", targetPort+1); err == nil {
		t.Fatal("arbitrary destination accepted")
	}
	if _, err := paths.Dial(ctx, user, "ssh", source, "127.0.0.1", port); err == nil {
		t.Fatal("gateway shell permission bypass")
	}
	if _, err := paths.ProbeDial(ctx, user, gateway.Path{SSH: source}, "127.0.0.1", targetPort); err == nil {
		t.Fatal("ordinary user can probe arbitrary endpoints")
	}
	tx, err = access.AdminTransaction(ctx, admin)
	must(err)
	if err := paths.Save(ctx, tx, "ssh", source, gateway.Path{SSH: target}, "127.0.0.1", port); err == nil {
		t.Fatal("nested/cyclic gateway accepted")
	}
	tx.Rollback()
	tx, err = access.AdminTransaction(ctx, admin)
	must(err)
	if err := paths.Save(ctx, tx, "ssh", target, gateway.Path{SSH: source}, "untrusted.example", 22); err == nil {
		t.Fatal("unresolved destination accepted")
	}
	tx.Rollback()
	if err := conn.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if rest, err := io.ReadAll(conn); err != nil || len(rest) != 0 {
		t.Fatalf("SSH half-close failed: %v", err)
	}
	conn.Close()
	conn, err = paths.Dial(ctx, user, "ssh", target, "127.0.0.1", targetPort)
	must(err)
	defer conn.Close()
	_, err = db.Exec("UPDATE ssh_connections SET name='changed-gateway' WHERE id=$1", source)
	must(err)
	conn.SetReadDeadline(time.Now().Add(6 * time.Second))
	if _, err := conn.Read(buf); err == nil {
		t.Fatal("gateway reconfiguration did not close old flow")
	} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("gateway reconfiguration watcher timed out")
	}
	conn.Close()
	conn, err = paths.Dial(ctx, user, "ssh", target, "127.0.0.1", targetPort)
	must(err)
	defer conn.Close()
	_, err = db.Exec("DELETE FROM host_grants WHERE user_id=$1", user.ID)
	must(err)
	conn.SetReadDeadline(time.Now().Add(6 * time.Second))
	if _, err := conn.Read(buf); err == nil {
		t.Fatal("revoked tunnel stayed open")
	} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("revocation watcher failed to close connection")
	}
	// An unconfirmed dial above also wrote an open intent. Only the three
	// established channels may have a corresponding close event.
	waitTerminal(t, func() bool {
		var pairs int
		err := db.QueryRow(`SELECT count(DISTINCT opened.detail->>'operation_id') FROM audit_logs opened
            JOIN audit_logs closed ON opened.detail->>'operation_id'=closed.detail->>'operation_id'
            WHERE opened.action='gateway.open' AND closed.action='gateway.close'`).Scan(&pairs)
		return err == nil && pairs == 3
	})
	database := dbworkspace.New(db, ids, vault, access, audit).WithGateway(paths)
	password := "test-only"
	databaseID, err := database.Save(ctx, admin, 0, dbworkspace.Input{
		Name: "archived gateway reference", Engine: "postgres", Address: "127.0.0.1", Port: targetPort,
		Database: "test", Username: "test", TLSMode: "disable", Password: &password, Gateway: gateway.Path{SSH: source},
	})
	must(err)
	must(database.Archive(ctx, admin, databaseID))
	archivedPath, err := paths.Get(ctx, "database", databaseID)
	must(err)
	if !archivedPath.Direct() {
		t.Fatal("archived database keeps a live gateway reference")
	}
	// Ensure the helper retains a half-close API after all wrappers.
	if _, ok := conn.(interface{ CloseWrite() error }); !ok {
		t.Fatal("half-close API lost")
	}
}
