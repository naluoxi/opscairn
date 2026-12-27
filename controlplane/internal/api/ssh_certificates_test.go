package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
	"golang.org/x/crypto/ssh"
)

const certPath = "/api/ssh-gateway/certificates"

func (f *gateFixture) configureCA(t *testing.T, enabled, rotate bool) sshgate.CASettings {
	t.Helper()
	state, err := f.gate.CASettings(t.Context(), f.admin)
	if err != nil {
		t.Fatal(err)
	}
	method, path := "PUT", certPath+"/settings"
	in := map[string]any{"version": state.Version, "enabled": enabled, "default_minutes": 5, "max_minutes": 30}
	if rotate {
		method, path = "POST", certPath+"/rotate"
		in = map[string]any{"version": state.Version}
	}
	in["ticket"] = f.challenge(t, method, path, in)
	b, _ := json.Marshal(in)
	var next sshgate.CASettings
	resp := f.send(t, method, path, string(b), f.adminLogin, 200)
	if json.Unmarshal(resp.Body.Bytes(), &next) != nil || next.Version == state.Version || next.Enabled != enabled ||
		next.Fingerprint == "" || strings.Contains(resp.Body.String(), "private") {
		t.Fatal("unexpected public CA settings")
	}
	f.send(t, method, path, string(b), f.adminLogin, 409)
	return next
}

func (f *gateFixture) certificateGrant(t *testing.T, actor *auth.User, id idgen.ID) oauth.Grant {
	t.Helper()
	if _, err := f.db.Exec("UPDATE mcp_settings SET enabled=true,origin='https://example.org'"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO mcp_grants(id,user_id,security_version,client_id,client_name,scopes,all_resources,host_ids,database_ids,expires_at,issued_at)
 SELECT $1,id,security_version,'client','Client','ssh.certificates',false,'["11"]','[]',now()+interval '1 hour',now()
 FROM users WHERE id=$2`, id, actor.ID); err != nil {
		t.Fatal(err)
	}
	return oauth.Grant{ID: id, Actor: actor, Scopes: []string{sshgate.CertificateScope}, HostIDs: []idgen.ID{11}}
}

func certificateRequest(t *testing.T) (sshgate.CertificateRequest, ssh.Signer) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return sshgate.CertificateRequest{HostID: 11, Transport: "ssh", ConnectionID: 22,
		PublicKey: string(ssh.MarshalAuthorizedKey(signer.PublicKey()))}, signer
}

func (f *gateFixture) signedLogin(t *testing.T, grant oauth.Grant) (sshgate.IssuedCertificate, ssh.Signer, ssh.Signer) {
	t.Helper()
	req, key := certificateRequest(t)
	out, err := f.gate.IssueCertificate(t.Context(), grant, req)
	if err != nil {
		t.Fatal(err)
	}
	wire, _, _, _, err := ssh.ParseAuthorizedKey([]byte(out.Certificate))
	if err != nil {
		t.Fatal(err)
	}
	cert, ok := wire.(*ssh.Certificate)
	if !ok || cert.CertType != ssh.UserCert || cert.Serial != uint64(out.CertificateID) || len(cert.ValidPrincipals) != 1 ||
		cert.ValidPrincipals[0] != grant.Actor.Username+"+001+01" || out.Login != cert.ValidPrincipals[0] ||
		cert.ValidBefore != uint64(out.ExpiresAt.Unix()) || out.KeyFingerprint != ssh.FingerprintSHA256(key.PublicKey()) ||
		len(cert.Extensions) != 2 || len(cert.CriticalOptions) != 0 {
		t.Fatal("wrong credential binding")
	}
	signer, err := ssh.NewCertSigner(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	return out, signer, key
}

func TestGatewayCertificateAuthority(t *testing.T) {
	f := gateRoleFixture(t)
	cfg := f.save(t, gateConfig(t, f.gate, f.admin))
	ctx := t.Context()
	path := certPath + "/settings"
	f.send(t, "GET", path, "", f.memberLogin, 403)
	f.send(t, "PUT", path, "{}", f.memberLogin, 403)
	f.send(t, "POST", certPath+"/rotate", "{}", f.memberLogin, 403)
	f.send(t, "GET", certPath, "", "", 401)
	grant := f.certificateGrant(t, f.admin, 71)
	req, _ := certificateRequest(t)
	if _, err := f.gate.IssueCertificate(ctx, grant, req); err == nil {
		t.Fatal("CA enabled by default")
	}
	initial, err := f.gate.CASettings(ctx, f.admin)
	if err != nil || initial.Enabled || initial.DefaultMinutes != 30 || initial.MaxMinutes != 1440 || initial.PublicKey != "" {
		t.Fatal("unexpected CA defaults", err)
	}
	input := map[string]any{"version": initial.Version, "enabled": true, "default_minutes": 1, "max_minutes": 1441}
	put := func(code int) {
		b, _ := json.Marshal(input)
		f.send(t, "PUT", path, string(b), f.adminLogin, code)
	}
	put(400)
	input["max_minutes"] = 20
	input["ticket"] = f.challenge(t, "PUT", path, input)
	input["default_minutes"] = 2
	put(400)
	ca := f.configureCA(t, true, false)
	if ca.Fingerprint == cfg.Fingerprint || ca.PublicKey == cfg.HostKey {
		t.Fatal("user CA shared with host key")
	}
	key, _ := f.addKey(t)
	normal, err := gateDial(t, cfg, "gw-admin+1+1", ssh.PublicKeys(key))
	if err != nil {
		t.Fatal(err)
	}
	defer normal.Close()
	f.live(t, f.admin, 1)
	for _, rotate := range []bool{true, false} {
		out, signer, _ := f.signedLogin(t, grant)
		if !strings.HasPrefix(out.Certificate, "ssh-ed25519-cert-v01@openssh.com ") || out.Fingerprint != cfg.Fingerprint || time.Until(out.ExpiresAt) > 5*time.Minute {
			t.Fatal("incorrect returned identity or lifetime")
		}
		session, err := gateDial(t, cfg, out.Login, ssh.PublicKeys(signer))
		if err != nil {
			t.Fatal(err)
		}
		f.live(t, f.admin, 2)
		next := f.configureCA(t, rotate, rotate)
		if rotate && next.Fingerprint == ca.Fingerprint {
			t.Fatal("rotation preserved signing key")
		}
		waitClosed(t, session)
		if f.live(t, f.admin, 1)[0].Method != "publickey" {
			t.Fatal("unrelated key closed")
		}
		if !rotate {
			f.configureCA(t, true, false)
		}
		if c, err := gateDial(t, cfg, out.Login, ssh.PublicKeys(signer)); err == nil {
			c.Close()
			t.Fatal("stale certificate revived")
		}
	}
}

func TestGatewayCertificateRestrictions(t *testing.T) {
	f := gateRoleFixture(t)
	cfg := f.save(t, gateConfig(t, f.gate, f.admin))
	f.configureCA(t, true, false)
	ctx := t.Context()
	g := f.certificateGrant(t, f.admin, 71)
	other := f.certificateGrant(t, f.admin, 72)
	member := f.certificateGrant(t, f.member, 73)
	req, _ := certificateRequest(t)
	deny := func(g oauth.Grant, req sshgate.CertificateRequest) {
		t.Helper()
		if _, err := f.gate.IssueCertificate(ctx, g, req); err == nil {
			t.Fatal("unexpected issuance")
		}
	}
	deny(member, req)
	modified := g
	modified.Actor = f.member
	deny(modified, req)
	modified = g
	modified.Scopes = []string{"shell"}
	deny(modified, req)
	run := func(sql string) {
		t.Helper()
		if _, err := f.db.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{
		"UPDATE mcp_grants SET scopes='shell' WHERE id=71",
		"UPDATE mcp_grants SET host_ids='[]' WHERE id=71",
		"UPDATE mcp_grants SET issued_at=NULL WHERE id=71",
		"UPDATE mcp_grants SET revoked_at=now() WHERE id=71",
		"UPDATE mcp_grants SET security_version=security_version+1 WHERE id=71",
		"UPDATE mcp_grants SET expires_at=now() WHERE id=71",
	} {
		run(bad)
		deny(g, req)
		run(`UPDATE mcp_grants SET scopes='ssh.certificates',host_ids='["11"]',issued_at=now(),revoked_at=NULL,
 security_version=(SELECT security_version FROM users WHERE id=user_id),expires_at=now()+interval '1 hour' WHERE id=71`)
	}
	for _, v := range []int{-1, 59, 1801} {
		req.TTLSeconds = v
		deny(g, req)
	}
	req.TTLSeconds = 60
	req.Transport = "agent"
	deny(g, req)
	req.Transport = "ssh"
	req.ConnectionID = 0
	deny(g, req)
	req.ConnectionID = 23
	deny(g, req)
	req.ConnectionID = 22
	permanent, _ := f.addKey(t)
	req.PublicKey = string(ssh.MarshalAuthorizedKey(permanent.PublicKey()))
	deny(g, req)
	out, signer, key := f.signedLogin(t, g)
	req.PublicKey = string(ssh.MarshalAuthorizedKey(key.PublicKey()))
	deny(other, req)
	in := map[string]any{"name": "reused", "public_key": req.PublicKey}
	path := "/api/ssh-gateway/keys"
	in["ticket"] = f.challenge(t, "POST", path, in)
	b, _ := json.Marshal(in)
	f.send(t, "POST", path, string(b), f.adminLogin, 409)
	for _, login := range []string{"gw-admin", "gw-admin+001", "gw-admin+1+1", "gw-admin+001+02", "gw-user+001+01"} {
		if c, err := gateDial(t, cfg, login, ssh.PublicKeys(signer)); err == nil {
			c.Close()
			t.Fatal("alternate principal", login)
		}
	}
	// A matching serial, subject and principal do not establish CA trust.
	_, foreignCA := certificateRequest(t)
	copyCert := *signer.PublicKey().(*ssh.Certificate)
	if err := copyCert.SignCert(rand.Reader, foreignCA); err != nil {
		t.Fatal(err)
	}
	foreign, err := ssh.NewCertSigner(&copyCert, key)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := gateDial(t, cfg, out.Login, ssh.PublicKeys(foreign)); err == nil {
		c.Close()
		t.Fatal("accepted certificate signed by another authority")
	}
	if c, err := gateDial(t, cfg, out.Login, ssh.PublicKeys(key)); err == nil {
		c.Close()
		t.Fatal("bare key accepted")
	}
	c, err := gateDial(t, cfg, out.Login, ssh.PublicKeys(signer))
	if err != nil {
		t.Fatal(err)
	}
	if f.live(t, f.admin, 1)[0].Method != "certificate" {
		t.Fatal("method")
	}
	for _, wrong := range []oauth.Grant{other, member} {
		if items, err := f.gate.GrantCertificates(ctx, wrong, sshgate.CertificateQuery{}); err != nil || len(items.Items) != 0 {
			t.Fatal("cross-grant disclosure")
		}
		if !errors.Is(f.gate.RevokeGrantCertificate(ctx, wrong, out.CertificateID), authz.ErrDenied) {
			t.Fatal("cross-grant revocation")
		}
	}
	revoke := fmt.Sprintf("%s/%d/revoke", certPath, out.CertificateID)
	f.send(t, "POST", revoke, "{}", f.memberLogin, 403)
	f.send(t, "POST", revoke, "{}", f.adminLogin, 204)
	waitClosed(t, c)
	f.send(t, "POST", revoke, "{}", f.adminLogin, 204)
	rows, err := f.gate.GrantCertificates(ctx, g, sshgate.CertificateQuery{})
	if err != nil || len(rows.Items) != 1 || rows.Items[0].Status != "revoked" || rows.Items[0].Fingerprint != out.KeyFingerprint {
		t.Fatal("missing revocation", err)
	}
	if c, err := gateDial(t, cfg, out.Login, ssh.PublicKeys(signer)); err == nil {
		c.Close()
		t.Fatal("revoked certificate accepted")
	}
}

func TestGatewayCertificateRevalidation(t *testing.T) {
	f := gateRoleFixture(t)
	cfg := f.save(t, gateConfig(t, f.gate, f.admin))
	f.configureCA(t, true, false)
	if err := f.access.SetHostGrant(t.Context(), f.admin, f.member.ID, authz.Grant{HostID: 11, SSHTerminal: true, SSHConnectionIDs: []idgen.ID{22}}, true); err != nil {
		t.Fatal(err)
	}
	for i, change := range []string{
		"UPDATE ssh_connections SET trust_version=gen_random_uuid()",
		"UPDATE mcp_grants SET revoked_at=now()",
		"UPDATE mcp_settings SET enabled=false",
		"",
		"DELETE FROM ssh_connection_grants",
	} {
		g := f.certificateGrant(t, f.member, idgen.ID(i+80))
		if change == "" {
			if _, err := f.db.Exec("UPDATE mcp_grants SET expires_at=now()+interval '4 seconds' WHERE id=$1", g.ID); err != nil {
				t.Fatal(err)
			}
		}
		out, signer, _ := f.signedLogin(t, g)
		if change == "" && time.Until(out.ExpiresAt) > 4*time.Second {
			t.Fatal("outlived grant")
		}
		c, err := gateDial(t, cfg, out.Login, ssh.PublicKeys(signer))
		if err != nil {
			t.Fatal(err)
		}
		f.live(t, f.member, 1)
		if change != "" {
			if _, err := f.db.Exec(change); err != nil {
				t.Fatal(err)
			}
		}
		waitClosed(t, c)
		if after, err := gateDial(t, cfg, out.Login, ssh.PublicKeys(signer)); err == nil {
			after.Close()
			t.Fatal("reused a stale certificate", i)
		}
	}
}

func TestGatewayCertificatePagesAndGrantRevocation(t *testing.T) {
	f := gateRoleFixture(t)
	ctx := t.Context()
	cfg := f.save(t, gateConfig(t, f.gate, f.admin))
	f.configureCA(t, true, false)
	grant := f.certificateGrant(t, f.admin, 75)
	other := f.certificateGrant(t, f.admin, 76)
	ids, err := idgen.New(405)
	if err != nil {
		t.Fatal(err)
	}
	var notified idgen.ID
	service := oauth.New(f.db, ids, f.accounts, f.access).WithGrantRevocation(func(id idgen.ID) {
		var revoked bool
		if err := f.db.QueryRow("SELECT revoked_at IS NOT NULL FROM mcp_grants WHERE id=$1", id).Scan(&revoked); err != nil || !revoked {
			t.Fatal("notified before commit", err)
		}
		notified = id
		f.gate.GrantRevoked(id)
	})
	open := func(g oauth.Grant) *ssh.Client {
		t.Helper()
		out, signer, _ := f.signedLogin(t, g)
		c, err := gateDial(t, cfg, out.Login, ssh.PublicKeys(signer))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	primary, unrelated := open(grant), open(other)
	defer unrelated.Close()
	f.live(t, f.admin, 2)
	if err := service.RevokeGrant(ctx, f.member, grant.ID); err == nil || notified != 0 {
		t.Fatal("uncommitted revocation was published")
	}
	if err := service.RevokeGrant(ctx, f.admin, grant.ID); err != nil || notified != grant.ID {
		t.Fatal("grant revocation", err)
	}
	waitClosed(t, primary)
	f.live(t, f.admin, 1)
	for range 25 {
		f.signedLogin(t, other)
	}
	for _, value := range []string{"", "-1", "0", "oops", "01", "9223372036854775808", "1&cursor=2"} {
		f.send(t, "GET", certPath+"?cursor="+value, "", f.adminLogin, 400)
	}
	// Ties are common because OpenSSH certificates use whole seconds.
	if _, err := f.db.Exec("UPDATE ssh_gateway_certificates SET issued_at=date_trunc('second', now())-interval '1 minute' WHERE user_id=$1", f.admin.ID); err != nil {
		t.Fatal(err)
	}
	read := func(cursor idgen.ID) sshgate.CertificatePage {
		t.Helper()
		path := certPath
		if cursor != 0 {
			path += fmt.Sprintf("?cursor=%d", cursor)
		}
		r := f.send(t, "GET", path, "", f.adminLogin, 200)
		var page sshgate.CertificatePage
		if json.Unmarshal(r.Body.Bytes(), &page) != nil || strings.Contains(r.Body.String(), "ssh-ed25519-cert") {
			t.Fatal("invalid certificate metadata")
		}
		return page
	}
	page := read(0)
	if len(page.Items) != 25 || page.NextCursor == nil || *page.NextCursor != page.Items[24].ID {
		t.Fatal("first certificate page")
	}
	// A new issue and a revocation between requests must not move the boundary.
	f.signedLogin(t, other)
	if err := f.gate.RevokeCertificate(ctx, f.admin, *page.NextCursor); err != nil {
		t.Fatal(err)
	}
	last := read(*page.NextCursor)
	if len(last.Items) != 2 || last.NextCursor != nil || last.Items[1].Status != "revoked" ||
		last.Items[0].ID >= *page.NextCursor || last.Items[1].ID >= last.Items[0].ID {
		t.Fatal("last certificate page")
	}
	if foreign, err := f.gate.GrantCertificates(ctx, grant, sshgate.CertificateQuery{Cursor: *page.NextCursor}); err != nil || len(foreign.Items) != 0 {
		t.Fatal("cross-grant cursor", err)
	}
	if tail := read(last.Items[1].ID); len(tail.Items) != 0 || tail.NextCursor != nil {
		t.Fatal("cursor past end")
	}
	match, err := f.gate.GrantCertificates(ctx, other, sshgate.CertificateQuery{Fingerprint: last.Items[0].Fingerprint})
	if err != nil || len(match.Items) != 1 || match.Items[0].ID != last.Items[0].ID {
		t.Fatal("certificate lookup by client key", err)
	}
}

func TestGatewayCertificateGrantNarrowing(t *testing.T) {
	f := gateRoleFixture(t)
	cfg := f.save(t, gateConfig(t, f.gate, f.admin))
	f.configureCA(t, true, false)
	ids, err := idgen.New(405)
	if err != nil {
		t.Fatal(err)
	}
	service := oauth.New(f.db, ids, f.accounts, f.access).WithGrantRevocation(f.gate.GrantRevoked)
	grant := f.certificateGrant(t, f.admin, 77)
	other := f.certificateGrant(t, f.admin, 78)
	if _, err := f.db.Exec(`UPDATE mcp_grants SET scopes='ssh.certificates memory',all_resources=true,host_ids='[]' WHERE id=$1`, grant.ID); err != nil {
		t.Fatal(err)
	}
	grant, err = service.Check(t.Context(), grant.ID)
	if err != nil {
		t.Fatal(err)
	}
	out, signer, _ := f.signedLogin(t, grant)
	c, err := gateDial(t, cfg, out.Login, ssh.PublicKeys(signer))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	second, key, _ := f.signedLogin(t, other)
	unrelated, err := gateDial(t, cfg, second.Login, ssh.PublicKeys(key))
	if err != nil {
		t.Fatal(err)
	}
	defer unrelated.Close()
	f.live(t, f.admin, 2)
	// A second host has a historical certificate under the same grant.
	if _, err := f.db.Exec(`INSERT INTO ssh_gateway_certificates
 (id,user_id,grant_id,host_id,host_name,connection_number,remote_user,binding,login,fingerprint,certificate_hash,issued_at,expires_at)
 SELECT 79,user_id,grant_id,12,'other',connection_number,remote_user,binding,login,'other',certificate_hash,issued_at,expires_at
 FROM ssh_gateway_certificates WHERE id=$1`, out.CertificateID); err != nil {
		t.Fatal(err)
	}
	// Narrow to the certificate's host. It must stay connected.
	kept := oauth.GrantPermissions{Scopes: grant.Scopes, HostIDs: []idgen.ID{11}}
	if _, err := service.UpdateGrantPermissions(t.Context(), f.admin, grant.ID, grant.Permissions(), kept); err != nil {
		t.Fatal(err)
	}
	page, err := f.gate.GrantCertificates(t.Context(), grant, sshgate.CertificateQuery{})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != out.CertificateID {
		t.Fatal("certificate history did not follow the new host selection", err)
	}
	if err := f.gate.RevokeGrantCertificate(t.Context(), grant, 79); !errors.Is(err, authz.ErrDenied) {
		t.Fatal("certificate on a removed host still manageable", err)
	}
	if _, _, err := c.SendRequest("keepalive@openssh.com", true, nil); err != nil {
		t.Fatal("disconnected a retained host", err)
	}
	memoryOnly := oauth.GrantPermissions{Scopes: []string{"memory"}}
	if _, err := service.UpdateGrantPermissions(t.Context(), f.admin, grant.ID, kept, memoryOnly); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, c)
	f.live(t, f.admin, 1)
	// Re-adding access must allow fresh issuance without reviving old keys.
	restored, err := service.UpdateGrantPermissions(t.Context(), f.admin, grant.ID, memoryOnly, grant.Permissions())
	if err != nil {
		t.Fatal(err)
	}
	page, err = f.gate.GrantCertificates(t.Context(), restored.Grant, sshgate.CertificateQuery{})
	if err != nil || len(page.Items) != 2 || page.Items[0].Status != "revoked" || page.Items[1].Status != "revoked" {
		t.Fatal("restoring access revived revoked credentials", err)
	}
	f.signedLogin(t, restored.Grant)
	if after, err := gateDial(t, cfg, out.Login, ssh.PublicKeys(signer)); err == nil {
		after.Close()
		t.Fatal("stale certificate accepted")
	}
	if _, _, err := unrelated.SendRequest("keepalive@openssh.com", true, nil); err != nil {
		t.Fatal("disconnected another grant", err)
	}
	unrelated.Close()
	f.live(t, f.admin, 0)
}
