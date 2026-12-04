package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// Opt-in, isolated DB/CA/identities. Only the explicitly approved SMART hosts
// run these Agents; this fixture performs no SSH/RDP regression on those hosts.
func TestSmartRealAgentFixture(t *testing.T) {
	out := os.Getenv("OPSCAIRN_SMART_FIXTURE")
	if out == "" {
		t.Skip("requires approved SMART hosts and isolated test DB")
	}
	ctx := context.Background()
	f, vault, _, api := newRDPFixture(t)
	api.WithSettings(systemsettings.New(f.db, f.auth)).WithDatabase(dbworkspace.New(f.db, f.ids, vault, f.access, f.auth))
	ca, err := pki.LoadOrCreateCA(ctx, f.db)
	if err != nil {
		t.Fatal(err)
	}
	enroll := enrollment.NewService(f.db, time.Hour, ca, f.ids)
	listenAddress := os.Getenv("OPSCAIRN_SMART_LISTEN")
	if listenAddress == "" {
		listenAddress = "127.0.0.1:39194"
	}
	listenHost, _, err := net.SplitHostPort(listenAddress)
	if err != nil {
		t.Fatal(err)
	}
	serverCertificate, err := ca.IssueServerCert([]string{"127.0.0.1", "localhost", listenHost})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", listenAddress)
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{serverCertificate}, ClientCAs: ca.CertPool(), ClientAuth: tls.VerifyClientCertIfGiven})), agentapi.StreamAuth(enroll))
	agentv1.RegisterAgentChannelServer(server, agentapi.NewServer(enroll, inventory.NewStore(f.db, f.ids), api.hub))
	go server.Serve(listener)
	defer server.Stop()
	defer listener.Close()
	admin, password, err := f.auth.CreateUserWithRole(ctx, "smart-qa-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	member, memberPassword, _ := f.auth.CreateUser(ctx, "smart-qa-member")
	denied, deniedPassword, _ := f.auth.CreateUser(ctx, "smart-qa-denied")
	receipt := map[string]any{"api": f.server.URL, "username": admin.Username, "password": password, "member_username": member.Username, "member_password": memberPassword, "denied_username": denied.Username, "denied_password": deniedPassword}
	for _, side := range []string{"pve", "dsm"} {
		host, token, _, err := enroll.AddHost(ctx, side+" SMART 只读验收")
		if err != nil {
			t.Fatal(err)
		}
		identity, err := enroll.Enroll(ctx, token, enrollment.EnrollReported{Hostname: side, OS: "linux", Arch: "amd64"})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host.ID}, true); err != nil {
			t.Fatal(err)
		}
		private, _ := json.Marshal(map[string]any{"agent_id": identity.Agent.ID, "runtime_credential": identity.Credential, "certificate": identity.ClientCert, "key": identity.ClientKey, "ca": identity.CACert})
		if os.WriteFile(out+"."+side, private, 0600) != nil {
			t.Fatal("cannot write private test identity")
		}
		clear(private)
		receipt[side+"_host_id"] = fmt.Sprint(host.ID)
	}
	body, _ := json.Marshal(receipt)
	if os.WriteFile(out, body, 0600) != nil {
		t.Fatal("cannot write private fixture receipt")
	}
	clear(body)
	t.Log("isolated SMART fixture ready")
	for i := 0; i < 1800; i++ {
		if _, err := os.Stat(out + ".stop"); err == nil {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatal("SMART fixture timed out")
}
