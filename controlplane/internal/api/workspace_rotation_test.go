package api

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	"github.com/naluoxi/opscairn/controlplane/internal/sandboxapi"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
	"github.com/naluoxi/opscairn/proto/workspace"
)

func TestWorkspaceOfflineRotationHTTP(t *testing.T) {
	f := newRetirementFixture(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ids, err := idgen.New(986)
	must(err)
	audit := auth.NewService(f.db, time.Hour, 4, ids)
	_, admin, err := audit.Authenticate(ctx, f.admin.Username, f.adminPassword)
	must(err)
	_, member, err := audit.Authenticate(ctx, f.member.Username, f.memberPassword)
	must(err)
	node := sandboxapi.New(f.db, audit, f.service.Authorities(), systemsettings.New(f.db, audit))
	router := gin.New()
	must(NewServer(f.metrics, time.Minute, agentapi.NewHub(), audit, authz.NewService(f.db, audit, ids), false, time.Hour, false).
		WithAgentEnrollment(f.service, nil, config.Enrollment{}).WithSandbox(node, ":9091").Register(router))
	request := func(token, action string, body any, expected int) []byte {
		t.Helper()
		method, url := http.MethodGet, "/api/agent/ca"
		if action != "" {
			method, url = http.MethodPost, url+"/"+action
		}
		data, err := json.Marshal(body)
		must(err)
		req := httptest.NewRequest(method, url, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://"+req.Host)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != expected {
			t.Fatalf("%s status %d, want %d: %s", url, rec.Code, expected, rec.Body)
		}
		return rec.Body.Bytes()
	}
	state := func() pki.AuthorityStatus {
		t.Helper()
		var s pki.AuthorityStatus
		must(json.Unmarshal(request(admin, "", nil, 200), &s))
		return s
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	must(err)
	token, _, err := node.Registration(ctx, f.admin)
	must(err)
	_, err = node.Enroll(ctx, workspace.Enrollment{Token: token, PublicKey: pub})
	must(err)
	const volume = "0123456789abcdef0123456789abcdef"
	_, err = f.db.Exec("INSERT INTO ai_workspace_volumes(workspace_id) VALUES($1)", volume)
	must(err)
	var identity, hash string
	must(f.db.QueryRow("SELECT identity,key_hash FROM ai_workspace_node").Scan(&identity, &hash))
	s := state()
	if s.Workspace == nil || s.Workspace.CanSkip || s.Workspace.Identity != identity {
		t.Fatal("unexpected registration state", s.Workspace)
	}
	confirm := func(revision idgen.Long) gin.H {
		return gin.H{"revision": revision, "skip_offline_workspace": identity}
	}
	request(admin, "prepare", confirm(s.Revision), 409)
	request(admin, "prepare", gin.H{"revision": s.Revision}, 204)
	s = state()
	if s.Workspace.CanSkip {
		t.Fatal("an unconfirmed Agent must still block cutover")
	}
	request(admin, "cutover", confirm(s.Revision), 409)
	_, err = f.service.RetireAgent(ctx, f.admin, f.host.ID, f.identity.Agent.ID)
	must(err)
	request(member, "cutover", confirm(s.Revision), 403)
	request(admin, "cutover", gin.H{"revision": s.Revision, "skip_offline_workspace": "wrong-node"}, 409)
	_, err = f.db.Exec("UPDATE ai_workspace_node SET last_seen_at=now()")
	must(err)
	if node := state().Workspace; !node.Online || node.CanSkip {
		t.Fatal("recently connected node marked skippable")
	}
	request(admin, "cutover", confirm(s.Revision), 409)
	_, err = f.db.Exec("UPDATE ai_workspace_node SET last_seen_at=now()-interval '2 minutes'")
	must(err)
	_, err = f.db.Exec("ALTER TABLE audit_logs ADD CONSTRAINT reject_cutover CHECK (action <> 'pki.ca.cutover') NOT VALID")
	must(err)
	request(admin, "cutover", confirm(s.Revision), 503)
	if next := state(); next.Revision != s.Revision || next.Phase != s.Phase {
		t.Fatal("skip committed without a successful audit")
	}
	_, err = f.db.Exec("ALTER TABLE audit_logs DROP CONSTRAINT reject_cutover")
	must(err)
	for _, action := range []string{"cutover", "retire", "finalize"} {
		s = state()
		if s.Workspace.Online || !s.Workspace.CanSkip {
			t.Fatal("expected explicit confirmation", action, s.Workspace)
		}
		request(admin, action, gin.H{"revision": s.Revision}, 409)
		request(admin, action, confirm(s.Revision), 204)
		request(admin, action, confirm(s.Revision), 409)
		var count int
		must(f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE actor=$1 AND action=$2 AND detail->>'workspace_identity'=$3
 AND (detail->>'revision')::bigint=$4 AND detail->>'outcome'='succeeded' AND detail->>'change_kind'='offline_workspace_skipped'`,
			f.admin.Username, "pki.ca."+action, identity, s.Revision).Scan(&count))
		if count != 1 {
			t.Fatal("missing or duplicate successful skip audit", action, count)
		}
	}
	var failures, incorrect int
	must(f.db.QueryRow(`SELECT count(*) FILTER (WHERE detail->>'workspace_skip_requested'='true'),
 count(*) FILTER (WHERE detail->>'change_kind'='offline_workspace_skipped' OR detail::text LIKE '%wrong-node%')
 FROM audit_logs WHERE action='pki.ca.failed'`).Scan(&failures, &incorrect))
	if failures != 8 || incorrect != 0 {
		t.Fatal("incorrect skip failure audit", failures, incorrect)
	}
	var preserved bool
	must(f.db.QueryRow(`SELECT identity=$1 AND key_hash=$2 AND EXISTS(SELECT 1 FROM ai_workspace_volumes WHERE workspace_id=$3)
 FROM ai_workspace_node`, identity, hash, volume).Scan(&preserved))
	if !preserved || state().Phase != "stable" {
		t.Fatal("rotation changed the enrollment or volume")
	}
}
