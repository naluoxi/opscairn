package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/gateterm"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
	"golang.org/x/crypto/ssh"
)

func (f *mcpFixture) startGateway(t *testing.T) sshgate.Settings {
	t.Helper()
	g := *f.gateway
	accounts := *g.oauthFixture
	g.oauthFixture = &accounts
	ctx := t.Context()
	var err error
	g.admin, g.password, err = g.accounts.CreateUserWithRole(ctx, "gateway-operator", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, g.adminLogin, err = g.accounts.Authenticate(ctx, g.admin.Username, g.password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE users SET ssh_access_enabled=true WHERE id IN ($1,$2)", f.admin.ID, f.member.ID); err != nil {
		t.Fatal(err)
	}
	hub := agentapi.NewHub()
	g.gate.Start(ctx, gateVault(t, g.accounts), hub, gateterm.New(f.db, g.access, hub, nil, g.accounts))
	t.Cleanup(g.gate.Close)
	settings := g.save(t, gateConfig(t, g.gate, g.admin))
	g.configureCA(t, true, false)
	if _, err := f.db.Exec(`INSERT INTO credentials(id,kind,ciphertext) VALUES (1,'ssh_password','fixture');
 INSERT INTO ssh_connections(id,host_id,name,address,port,username,credential_id,host_key_sha256,host_key_algorithm)
 VALUES (321,101,'only','127.0.0.1',22,'operator',1,'pin','ssh-ed25519'),
 (322,101,'other','127.0.0.1',22,'another',1,'pin','ssh-ed25519'),
 (323,102,'excluded','127.0.0.1',22,'excluded',1,'pin','ssh-ed25519')`); err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestMCPCertificateCatalog(t *testing.T) {
	f := newMCPFixture(t)
	f.configureWeb(t)
	db := f.addDatabase(t, "ssh-catalog")
	legacy := "monitor shell files.read files.write database.read database.write memory alerts web"
	token := func(scope string) string {
		return f.issueWithDatabases(t, f.admin, scope, `["101"]`, fmt.Sprintf(`["%s"]`, db))
	}
	names := func(token string) []string {
		t.Helper()
		var tools []string
		for _, tool := range f.rpc(t, token, "", nil).Result.Tools {
			tools = append(tools, tool.Name)
		}
		slices.Sort(tools)
		return tools
	}
	previous := token(legacy)
	cert := token(oauth.SSHCertificateScope)
	if slices.Contains(names(cert), "ssh_issue_certificate") {
		t.Fatal("disabled issuer advertised")
	}
	f.startGateway(t)
	if got := names(previous); len(got) != 30 || slices.Contains(got, "ssh_issue_certificate") {
		t.Fatal("legacy grant changed", got)
	}
	if got := names(token(legacy + " " + oauth.SSHCertificateScope)); len(got) != 33 {
		t.Fatal("incomplete catalog", got)
	}
	want := []string{"asset_list", "asset_list_execution_targets", "ssh_issue_certificate", "ssh_list_certificates", "ssh_revoke_certificate"}
	if got := names(cert); !slices.Equal(got, want) {
		t.Fatal("certificate grant requires unrelated permissions", got)
	}
	for _, name := range want[2:] {
		f.reject(t, previous, name, map[string]any{})
	}
	f.reject(t, cert, "asset_execute_shell", map[string]any{"host_id": "101", "transport": "agent", "cwd": "/", "command": "true"})
	mixed := token("shell ssh.certificates")
	data, _ := f.invoke(t, mixed, "asset_list_execution_targets", map[string]any{"host_id": "101"})
	for _, field := range []string{`"agent_id"`, `"ssh_connections"`, `"ssh_gateway"`, `"default_seconds":300`, `"max_seconds":1800`} {
		if !bytes.Contains(data, []byte(field)) {
			t.Fatalf("missing %s on mixed grant", field)
		}
	}
	if err := f.gateway.access.UpdateUser(t.Context(), f.admin, f.admin.ID, "admin", true, new(false)); err != nil {
		t.Fatal(err)
	}
	if got := names(cert); !slices.Equal(got, []string{"asset_list", "ssh_list_certificates", "ssh_revoke_certificate"}) {
		t.Fatal("disabled account still advertises SSH access", got)
	}
	if got := names(previous); len(got) != 30 {
		t.Fatal("SSH access switch changed the original MCP catalog", got)
	}
	data, _ = f.invoke(t, mixed, "asset_list_execution_targets", map[string]any{"host_id": "101"})
	if !bytes.Contains(data, []byte(`"ssh_connections"`)) || bytes.Contains(data, []byte(f.admin.Username+"+001+")) {
		t.Fatal("SSH access switch leaked gateway routes or removed MCP Shell targets")
	}
}

func TestMCPCertificateLifecycle(t *testing.T) {
	f := newMCPFixture(t)
	settings := f.startGateway(t)
	ctx := t.Context()
	if err := f.gateway.access.SetHostGrant(ctx, f.admin, f.member.ID, authz.Grant{HostID: 101, SSHTerminal: true, SSHConnectionIDs: []idgen.ID{321}}, true); err != nil {
		t.Fatal(err)
	}
	if err := f.gateway.access.SetHostGrant(ctx, f.admin, f.member.ID, authz.Grant{HostID: 102}, true); err != nil {
		t.Fatal(err)
	}
	issue := func() string { return f.issue(t, f.member, oauth.SSHCertificateScope, `["101","102"]`) }
	grant := issue()
	assets, work := f.invoke(t, grant, "asset_list", map[string]any{})
	for _, extra := range []string{"fixture-b", "smart", "docker", "agent_id"} {
		if bytes.Contains(assets, []byte(extra)) {
			t.Fatal("unexpected inventory", extra)
		}
	}
	if !bytes.Contains(assets, []byte(`"host_number":"001"`)) {
		t.Fatal("missing host number")
	}
	route := map[string]any{"host_id": "101", "work_id": work}
	data, _ := f.invoke(t, grant, "asset_list_execution_targets", route)
	if bytes.Contains(data, []byte("another")) || bytes.Contains(data, []byte("agent_id")) {
		t.Fatal("unrelated connection")
	}
	var list struct {
		Gateway struct {
			sshgate.CertificateAccess
			Items []sshgate.Target `json:"items"`
		} `json:"ssh_gateway"`
	}
	if err := json.Unmarshal(data, &list); err != nil || !list.Gateway.IssuanceEnabled || len(list.Gateway.Items) != 1 ||
		list.Gateway.Items[0].ConnectionID != 321 || list.Gateway.Items[0].Login != "mcp-user+001+02" || list.Gateway.HostKey != settings.HostKey {
		t.Fatal("unexpected routes for certificate-only client", err)
	}
	req, key := certificateRequest(t)
	args := map[string]any{"host_id": "101", "work_id": work, "transport": "ssh", "connection_id": "321", "public_key": req.PublicKey, "ttl_seconds": 120}
	for field, value := range map[string]any{
		"host_id": "102", "connection_id": "322", "private_key": "forbidden", "reason": "ignored", "permissions": []string{"forward"},
		"transport": "agent", "ttl_seconds": 1801, "grant_id": "1", "public_key": "invalid", "login": "admin+001+02",
	} {
		bad := maps.Clone(args)
		bad[field] = value
		f.reject(t, grant, "ssh_issue_certificate", bad)
	}
	excluded := f.issue(t, f.admin, oauth.SSHCertificateScope, `["102"]`)
	withoutWork := maps.Clone(args)
	delete(withoutWork, "work_id")
	f.reject(t, excluded, "ssh_issue_certificate", withoutWork)
	f.reject(t, excluded, "asset_list_execution_targets", map[string]any{"host_id": "101"})
	raw, _ := f.invoke(t, grant, "ssh_issue_certificate", args)
	var cert sshgate.IssuedCertificate
	if err := json.Unmarshal(raw, &cert); err != nil || cert.Login != "mcp-user+001+02" || cert.HostKey != settings.HostKey ||
		cert.KeyFingerprint != ssh.FingerprintSHA256(key.PublicKey()) || cert.CertificateID <= 0 {
		t.Fatal("wrong issuance response", err)
	}
	f.reject(t, grant, "ssh_issue_certificate", args)
	wire, _, _, _, err := ssh.ParseAuthorizedKey([]byte(cert.Certificate))
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewCertSigner(wire.(*ssh.Certificate), key)
	if err != nil {
		t.Fatal(err)
	}
	client, err := gateDial(t, settings, cert.Login, ssh.PublicKeys(signer))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	f.gateway.live(t, f.member, 1)
	revoke := map[string]any{"certificate_id": cert.CertificateID}
	for _, other := range []string{issue(), excluded} {
		f.reject(t, other, "ssh_revoke_certificate", revoke)
		f.reject(t, other, "ssh_list_certificates", map[string]any{"work_id": work})
		rows, _ := f.invoke(t, other, "ssh_list_certificates", map[string]any{})
		if !bytes.Contains(rows, []byte(`"items":[]`)) {
			t.Fatal("cross-grant disclosure")
		}
	}
	rows, _ := f.invoke(t, grant, "ssh_list_certificates", map[string]any{"work_id": work, "fingerprint": cert.KeyFingerprint})
	if !bytes.Contains(rows, []byte(cert.KeyFingerprint)) || bytes.Contains(rows, []byte("ssh-ed25519-cert")) {
		t.Fatal("expected only certificate metadata")
	}
	tail, _ := f.invoke(t, grant, "ssh_list_certificates", map[string]any{"work_id": work, "cursor": cert.CertificateID})
	if !bytes.Contains(tail, []byte(`"items":[]`)) || !bytes.Contains(tail, []byte(`"next_cursor":null`)) {
		t.Fatal("expected end of certificate history")
	}
	for _, bad := range []any{0, 1.5, "0", "01", "-1", "9223372036854775808"} {
		f.reject(t, grant, "ssh_list_certificates", map[string]any{"work_id": work, "cursor": bad})
	}
	revoke["work_id"] = work
	for range 2 {
		f.invoke(t, grant, "ssh_revoke_certificate", revoke)
	}
	waitClosed(t, client)
	if after, err := gateDial(t, settings, cert.Login, ssh.PublicKeys(signer)); err == nil {
		after.Close()
		t.Fatal("reused revoked certificate")
	}
}

// Exercise three-digit connection numbers without overflowing the MCP result
// limit or widening the original Shell-only contract.
func TestMCPCertificateTargetPages(t *testing.T) {
	f := newMCPFixture(t)
	f.startGateway(t)
	if _, err := f.db.Exec(`INSERT INTO ssh_connections(id,host_id,name,address,port,username,credential_id,host_key_sha256,host_key_algorithm)
 SELECT 9000+i,101,repeat('&',55)||repeat('n',60)||i,'127.0.0.1',22,repeat('u',115)||i,1,'pin','ssh-ed25519'
 FROM generate_series(1,110) i`); err != nil {
		t.Fatal(err)
	}
	legacy := f.issue(t, f.admin, "shell", `["101"]`)
	f.reject(t, legacy, "asset_list_execution_targets", map[string]any{"host_id": "101", "offset": 1})
	for _, scope := range []string{oauth.SSHCertificateScope, "shell ssh.certificates"} {
		token := f.issue(t, f.admin, scope, `["101"]`)
		args := map[string]any{"host_id": "101"}
		seen := map[string]bool{}
		for {
			data, work := f.invoke(t, token, "asset_list_execution_targets", args)
			var result struct {
				Gateway struct {
					Items []sshgate.Target `json:"items"`
					Next  *int             `json:"next_offset"`
				} `json:"ssh_gateway"`
			}
			if err := json.Unmarshal(data, &result); err != nil || len(result.Gateway.Items) == 0 {
				t.Fatal("missing page", scope, err)
			}
			for _, item := range result.Gateway.Items {
				if item.HostID != 101 || seen[item.Login] {
					t.Fatal("unexpected or repeated route", item.Login)
				}
				seen[item.Login] = true
			}
			next := result.Gateway.Next
			if next == nil {
				break
			}
			if *next != len(seen) {
				t.Fatal("bad next offset", *next, len(seen))
			}
			args["work_id"], args["offset"] = work, *next
		}
		if len(seen) != 113 || !seen[f.admin.Username+"+001+113"] {
			t.Fatal("missing routes", len(seen))
		}
		args["offset"] = 2147483647
		data, _ := f.invoke(t, token, "asset_list_execution_targets", args)
		if !bytes.Contains(data, []byte(`"items":[]`)) || !bytes.Contains(data, []byte(`"next_offset":null`)) {
			t.Fatal("expected empty final page")
		}
		for _, invalid := range []any{-1, 0.5, "1", 2147483648} {
			args["offset"] = invalid
			f.reject(t, token, "asset_list_execution_targets", args)
		}
	}
}
