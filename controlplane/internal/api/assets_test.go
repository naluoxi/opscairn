package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

func TestAssetManagement(t *testing.T) {
	db := terminalTestDB(t)
	ids, _ := idgen.New(990)
	audit := auth.NewService(db, time.Hour, 4, ids)
	manager := authz.NewService(db, audit, ids)
	admin, password, err := audit.CreateUserWithRole(context.Background(), "asset-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	operator, operatorPassword, err := audit.CreateUserWithRole(context.Background(), "asset-user", "user")
	if err != nil {
		t.Fatal(err)
	}
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	svc := sshaccess.NewService(db, ids, vault, manager, audit)
	r := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, manager, false, time.Hour, false).WithSSH(svc).Register(r)
	server := httptest.NewServer(r)
	defer server.Close()
	request := func(cookie, method, path string, input any, status int) []byte {
		t.Helper()
		body, _ := json.Marshal(input)
		req, _ := http.NewRequest(method, server.URL+path, bytes.NewReader(body))
		req.Header.Set("Cookie", cookie)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != status {
			t.Fatalf("%s %s: got %d want %d (body withheld)", method, path, resp.StatusCode, status)
		}
		return data
	}
	login := func(name, password string) string {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"username": name, "password": password})
		response, err := http.Post(server.URL+"/api/auth/login", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != 200 || len(response.Cookies()) == 0 {
			t.Fatal("login failed")
		}
		return response.Cookies()[0].String()
	}
	adminCookie := login(admin.Username, password)
	userCookie := login(operator.Username, operatorPassword)
	request(userCookie, "POST", "/api/hosts", map[string]string{"name": "forbidden"}, 403)
	request(userCookie, "GET", "/api/credentials", nil, 403)
	request("", "GET", "/api/credentials", nil, 401)
	group := func(name, parent string) string {
		input := map[string]any{"name": name, "parent_id": nil}
		if parent != "" {
			input["parent_id"] = parent
		}
		data := request(adminCookie, "POST", "/api/asset-groups", input, 200)
		var result struct {
			ID string `json:"id"`
		}
		json.Unmarshal(data, &result)
		return result.ID
	}
	root := group("production", "")
	child := group("services", root)
	leaf := group("database", child)
	request(adminCookie, "POST", "/api/asset-groups", map[string]string{"name": "too-deep", "parent_id": leaf}, 400)
	request(adminCookie, "PUT", "/api/asset-groups/"+root, map[string]string{"name": "production", "parent_id": leaf}, 400)
	hidden := group("secret-empty", "")
	_ = hidden
	if string(request(userCookie, "GET", "/api/asset-groups", nil, 200)) != "[]" {
		t.Fatal("ungranted user sees groups")
	}
	data := request(adminCookie, "POST", "/api/hosts", map[string]string{"name": "ssh-only", "group_id": leaf, "address": "localhost"}, 200)
	var host struct {
		ID string `json:"host_id"`
	}
	json.Unmarshal(data, &host)
	request(adminCookie, "DELETE", "/api/asset-groups/"+leaf, nil, 409)
	hostID, _ := strconv.ParseInt(host.ID, 10, 64)
	if err := manager.SetHostGrant(context.Background(), admin, operator.ID, authz.Grant{HostID: idgen.ID(hostID), SSHTerminal: true}, true); err != nil {
		t.Fatal(err)
	}
	visible := string(request(userCookie, "GET", "/api/asset-groups", nil, 200))
	if !strings.Contains(visible, "production") || !strings.Contains(visible, "database") || strings.Contains(visible, "secret-empty") {
		t.Fatal("group ancestors or isolation incorrect")
	}
	movePath := "/api/hosts/" + host.ID + "/group"
	request(userCookie, "PATCH", movePath, map[string]string{"group_id": child}, 403)
	request(adminCookie, "PATCH", movePath, map[string]string{}, 400)
	request(adminCookie, "PATCH", movePath, map[string]string{"group_id": "999"}, 409)
	request(adminCookie, "PATCH", "/api/hosts/999/group", map[string]any{"group_id": nil}, 404)
	request(adminCookie, "PATCH", movePath, map[string]string{"group_id": child, "name": "must-not-rename"}, 204)
	var name, address, groupID string
	if err := db.QueryRow("SELECT name,address,group_id FROM hosts WHERE id=$1", hostID).Scan(&name, &address, &groupID); err != nil ||
		name != "ssh-only" || address != "localhost" || groupID != child {
		t.Fatal("move did not update only the group", err)
	}
	visible = string(request(userCookie, "GET", "/api/asset-groups", nil, 200))
	if !strings.Contains(visible, "services") || strings.Contains(visible, "database") {
		t.Fatal("visible groups did not follow the assigned host")
	}
	request(adminCookie, "PATCH", movePath, map[string]any{"group_id": nil}, 204)
	request(adminCookie, "PATCH", movePath, map[string]any{"group_id": nil}, 204)
	if string(request(userCookie, "GET", "/api/asset-groups", nil, 200)) != "[]" {
		t.Fatal("ungrouping did not remove empty groups from the user's view")
	}
	var moves int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='asset.update' AND detail::jsonb->'changed_fields' = '["group_id"]'::jsonb`).Scan(&moves); err != nil || moves != 2 {
		t.Fatalf("group move audit count = %d, err = %v", moves, err)
	}
	credentialData := request(adminCookie, "POST", "/api/credentials", map[string]string{"name": "shared-login", "username": "root", "kind": "ssh_password", "password": "test-secret-do-not-return"}, 201)
	if bytes.Contains(credentialData, []byte("test-secret")) {
		t.Fatal("credential response leaked secret")
	}
	var key struct {
		ID string `json:"id"`
	}
	json.Unmarshal(credentialData, &key)
	port, _ := sshIdentityServer(t)
	connection := map[string]any{"name": "one", "address": "127.0.0.1", "port": port, "credential_id": key.ID}
	var first, second sshaccess.Connection
	json.Unmarshal(request(adminCookie, "POST", "/api/hosts/"+host.ID+"/ssh-connections", connection, 201), &first)
	connection["name"] = "two"
	json.Unmarshal(request(adminCookie, "POST", "/api/hosts/"+host.ID+"/ssh-connections", connection, 201), &second)
	request(adminCookie, "DELETE", "/api/credentials/"+key.ID, nil, 400)
	list := request(userCookie, "GET", "/api/hosts/"+host.ID+"/ssh-connections", nil, 200)
	if bytes.Contains(list, []byte("credential_id")) || bytes.Contains(list, []byte("test-secret")) {
		t.Fatal("ordinary asset view leaked credential")
	}
	firstPath := "/api/hosts/" + host.ID + "/ssh-connections/" + strconv.FormatInt(int64(first.ID), 10)
	request(userCookie, "PUT", firstPath, connection, 403)
	request(adminCookie, "PUT", firstPath, connection, 200)
	request(adminCookie, "DELETE", firstPath, nil, 204)
	if !bytes.Contains(request(adminCookie, "GET", "/api/credentials", nil, 200), []byte(key.ID)) {
		t.Fatal("connection deletion removed shared credential")
	}
	request(adminCookie, "DELETE", "/api/hosts/"+host.ID+"/ssh-connections/"+strconv.FormatInt(int64(second.ID), 10), nil, 204)
	request(adminCookie, "DELETE", "/api/credentials/"+key.ID, nil, 204)
	request(userCookie, "GET", "/api/hosts/"+host.ID+"/metrics", nil, 200)
	request(userCookie, "GET", "/api/hosts/999/metrics", nil, 403)
	request(adminCookie, "GET", "/api/hosts/"+host.ID+"/metrics?start=bad-time", nil, 400)
	// Restarting the migration runner preserves existing ciphertext and SSH pins.
	inline, err := svc.Create(context.Background(), admin, idgen.ID(hostID), sshaccess.CreateRequest{Name: "inline", Address: "127.0.0.1", Port: port, Username: "inline-user", AuthType: "ssh_password", Password: "fixture-password"})
	if err != nil {
		t.Fatal(err)
	}
	var before []byte
	if err := db.QueryRow("SELECT k.ciphertext FROM credentials k JOIN ssh_connections c ON c.credential_id=k.id WHERE c.id=$1", inline.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	assertSchemaUpToDate(t, db)
	var after []byte
	var pin, username string
	var shared bool
	if err := db.QueryRow("SELECT k.ciphertext,k.shared,c.username,c.host_key_sha256 FROM credentials k JOIN ssh_connections c ON c.credential_id=k.id WHERE c.id=$1", inline.ID).Scan(&after, &shared, &username, &pin); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || shared || username != "inline-user" || pin != inline.HostKeySHA256 {
		t.Fatal("restart changed the inline credential, account, or SSH pin")
	}
	// Audit failure must roll back inventory writes as well.
	if _, err := db.Exec("ALTER TABLE audit_logs RENAME TO unavailable_audit"); err != nil {
		t.Fatal(err)
	}
	request(adminCookie, "POST", "/api/hosts", map[string]string{"name": "must-rollback"}, 503)
	request(adminCookie, "PATCH", movePath, map[string]string{"group_id": root}, 503)
	request(adminCookie, "DELETE", "/api/hosts/"+host.ID, nil, 503)
	var assigned bool
	if err := db.QueryRow("SELECT group_id IS NOT NULL FROM hosts WHERE id=$1", hostID).Scan(&assigned); err != nil || assigned {
		t.Fatal("asset move bypassed audit", err)
	}
	var exists bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM hosts WHERE name='must-rollback')").Scan(&exists); err != nil || exists {
		t.Fatal("asset write bypassed audit")
	}
	if _, err := db.Exec("ALTER TABLE unavailable_audit RENAME TO audit_logs"); err != nil {
		t.Fatal(err)
	}
	gatewayHost := idgen.ID(hostID)
	dependent := ids.NewID()
	if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES($1,'vnc-dependent')", dependent); err != nil {
		t.Fatal(err)
	}
	gatewayURL := "/api/hosts/" + host.ID
	dependentURL := fmt.Sprintf("/api/hosts/%d", dependent)
	request(adminCookie, "PUT", dependentURL+"/vnc", map[string]any{
		"address": "127.0.0.1", "port": 5901, "ssh_connection_id": inline.ID,
	}, 204)
	request(userCookie, "DELETE", gatewayURL, nil, 403)
	rejected := request(adminCookie, "DELETE", gatewayURL, nil, 409)
	var conflict struct {
		Code         string                        `json:"code"`
		Dependencies []inventory.GatewayDependency `json:"dependencies"`
	}
	if err := json.Unmarshal(rejected, &conflict); err != nil || conflict.Code != "asset_gateway_in_use" ||
		len(conflict.Dependencies) != 1 || conflict.Dependencies[0].Kind != "vnc" || conflict.Dependencies[0].Name != "vnc-dependent" {
		t.Fatalf("incorrect active dependency: %s", rejected)
	}
	if err := manager.SetHostGrant(context.Background(), admin, operator.ID,
		authz.Grant{HostID: gatewayHost, SSHConnectionIDs: []idgen.ID{inline.ID}}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO agents (id,host_id,credential_hash) VALUES ('asset-removal-agent',$1,'asset-removal-agent-hash')", gatewayHost); err != nil {
		t.Fatal(err)
	}
	enrollment := ids.NewID()
	if _, err := db.Exec("INSERT INTO enrollment_tokens (id,host_id,token_hash,expires_at) VALUES ($1,$2,'asset-removal-token',now()+interval '1 hour')", enrollment, gatewayHost); err != nil {
		t.Fatal(err)
	}
	_, token, _ := strings.Cut(strings.SplitN(userCookie, ";", 2)[0], "=")
	lease, release, err := manager.BeginSSHSession(context.Background(), operator, gatewayHost, inline.ID, token, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	request(adminCookie, "DELETE", dependentURL, nil, 204)
	request(adminCookie, "DELETE", gatewayURL, nil, 204)
	request(adminCookie, "DELETE", gatewayURL, nil, 204)
	if lease.Err() == nil {
		t.Fatal("removed host retained an active SSH lease")
	}
	var revoked bool
	if err := db.QueryRow(`SELECT a.revoked_at IS NOT NULL AND e.revoked_at IS NOT NULL
FROM agents a JOIN enrollment_tokens e ON e.host_id=a.host_id WHERE a.id='asset-removal-agent' AND e.id=$1`, enrollment).Scan(&revoked); err != nil || !revoked {
		t.Fatalf("removal did not revoke agent identity and unused token: %t, %v", revoked, err)
	}
	request(adminCookie, "PUT", gatewayURL, map[string]string{"name": "ssh-only"}, 404)
	request(adminCookie, "GET", gatewayURL+"/ssh-connections", nil, 403)
	request(userCookie, "GET", gatewayURL+"/metrics", nil, 403)
	if got := request(adminCookie, "GET", "/api/hosts", nil, 200); string(got) != "[]" {
		t.Fatalf("removed assets remained visible: %s", got)
	}
	var retained int
	if err := db.QueryRow(`SELECT count(*) FROM vnc_desktops v JOIN ssh_connections c ON c.id=v.ssh_gateway_id
JOIN hosts h ON h.id=c.host_id WHERE v.host_id=$1 AND h.removed_at IS NOT NULL`, dependent).Scan(&retained); err != nil || retained != 1 {
		t.Fatalf("removed dependency/configuration was lost: %d, %v", retained, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='asset.remove'").Scan(&retained); err != nil || retained != 2 {
		t.Fatalf("removal audit count: %d, %v", retained, err)
	}
	request(adminCookie, "POST", "/api/hosts", map[string]string{"name": "ssh-only"}, 200)

}
