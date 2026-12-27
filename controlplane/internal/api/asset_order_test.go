package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func TestPersonalAssetOrderHTTP(t *testing.T) {
	f, vault, host, server := newRDPFixture(t)
	server.WithDatabase(dbworkspace.New(f.db, f.ids, vault, f.access, f.auth))
	admin, password, err := f.auth.CreateUserWithRole(t.Context(), "order-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	member, memberPassword, err := f.auth.CreateUser(t.Context(), "order-member")
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := f.login(t, admin.Username, password, 200)
	cookie := f.login(t, member.Username, memberPassword, 200)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO hosts(id,name) VALUES (1,'hidden'),(2,'second'),(3,'third');
INSERT INTO database_credentials(id,ciphertext) VALUES (1,'fixture'),(2,'fixture'),(3,'fixture');
INSERT INTO database_connections(id,name,engine,address,port,database_name,username,tls_mode,credential_id)
SELECT id, 'db-'||id, 'postgres', '127.0.0.1',5432,'fixture','fixture','require',id FROM database_credentials`)
	exec("INSERT INTO host_grants(user_id,host_id) VALUES ($1,2),($1,3)", member.ID)
	// A stale read-only grant does not authorize an Oracle connection.
	exec("UPDATE database_connections SET engine='oracle',oracle_mode='thin' WHERE id=1")
	exec("INSERT INTO database_grants(user_id,connection_id,execute_sql) VALUES ($1,1,false),($1,2,true),($1,3,false)", member.ID)

	check := func(who *http.Cookie, kind string, want ...idgen.ID) {
		t.Helper()
		response, body := f.request(t, "GET", "/api/"+kind, nil, who, "", 200)
		if response.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatal("personal order must not be cached")
		}
		var rows []struct {
			HostID idgen.ID `json:"host_id"`
			ID     idgen.ID `json:"id"`
		}
		if err := json.Unmarshal(body, &rows); err != nil {
			t.Fatal(err)
		}
		var got []idgen.ID
		for _, row := range rows {
			if kind == "hosts" {
				got = append(got, row.HostID)
			} else {
				got = append(got, row.ID)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s order %v, want %v", kind, got, want)
		}
	}
	const path = "/api/account/preferences/asset-order/"
	put := func(who *http.Cookie, kind string, account idgen.ID, before, after []idgen.ID, status int) {
		t.Helper()
		input, err := json.Marshal(map[string]any{"account_id": account, "before": before, "after": after})
		if err != nil {
			t.Fatal(err)
		}
		_, data := f.request(t, "PUT", path+kind, input, who, f.server.URL, status)
		if status == 409 && !strings.Contains(string(data), `"code":"preferences_changed"`) {
			t.Fatal("missing stable conflict code")
		}
		if status == 204 && len(data) > 0 {
			t.Fatal("unexpected response to successful sort")
		}
	}
	before, after := []idgen.ID{2, 3}, []idgen.ID{3, 2}
	check(cookie, "hosts", before...)
	put(nil, "hosts", member.ID, before, after, 401)
	put(adminCookie, "hosts", member.ID, before, after, 403)
	put(cookie, "credentials", member.ID, before, after, 400)
	f.request(t, "PUT", path+"hosts", nil, cookie, "https://untrusted.example", 403)
	for _, invalid := range []string{
		`"before":["2","3"],"after":["3","3"]`,
		`"before":["2","2"],"after":["2","3"]`,
		`"before":["2","3"],"after":["2","1"]`,
		`"before":["2","3"],"after":["3"]`,
		`"before":["2","3"],"after":["3","2"],"user_id":"1"`,
		`"before":[2,3],"after":[3,2]`,
		`"before":["0","3"],"after":["3","0"]`,
		`"before":null,"after":null`,
	} {
		input := fmt.Sprintf(`{"account_id":"%d",%s}`, member.ID, invalid)
		f.request(t, "PUT", path+"hosts", []byte(input), cookie, f.server.URL, 400)
	}
	put(cookie, "hosts", member.ID, []idgen.ID{1, 2, 3}, []idgen.ID{1, 3, 2}, 409)
	put(cookie, "hosts", member.ID, before, after, 204)
	put(cookie, "hosts", member.ID, before, after, 409)
	check(cookie, "hosts", after...)
	check(cookie, "databases", before...)
	check(adminCookie, "hosts", 1, 2, 3, host)
	put(adminCookie, "hosts", admin.ID, []idgen.ID{1, 2, 3, host}, []idgen.ID{host, 1, 2, 3}, 204)
	check(adminCookie, "hosts", host, 1, 2, 3)
	put(cookie, "databases", member.ID, before, after, 204)
	check(adminCookie, "databases", 1, 2, 3)
	cookie = f.login(t, member.Username, memberPassword, 200)
	check(cookie, "hosts", after...)
	check(cookie, "databases", after...)

	// Newly granted older IDs and new assets append. Revocation removes only
	// that entry, and neither a stale list nor a subset can overwrite the order.
	exec("INSERT INTO hosts(id,name) VALUES (4,'new')")
	exec("INSERT INTO host_grants(user_id,host_id) VALUES ($1,1),($1,4)", member.ID)
	put(cookie, "hosts", member.ID, after, before, 409)
	check(cookie, "hosts", 3, 2, 1, 4)
	exec("DELETE FROM host_grants WHERE host_id=3")
	check(cookie, "hosts", 2, 1, 4)
	put(cookie, "hosts", member.ID, []idgen.ID{3, 2, 1, 4}, []idgen.ID{4, 3, 2, 1}, 409)
	put(cookie, "hosts", member.ID, []idgen.ID{2, 1, 4}, []idgen.ID{1, 4, 2}, 204)
	check(cookie, "hosts", 1, 4, 2)
	exec("UPDATE database_connections SET archived=true WHERE id=2")
	put(cookie, "databases", member.ID, after, before, 409)
	check(cookie, "databases", 3)
	var count int
	err = f.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='user.preferences.update'
AND detail->'changed_fields' IN ('["hosts_order"]'::jsonb,'["databases_order"]'::jsonb)`).Scan(&count)
	if err != nil || count != 4 {
		t.Fatalf("expected four successful order updates, got %d (%v)", count, err)
	}
}

func TestPersonalAssetOrderConcurrentFirstSaveAndRollback(t *testing.T) {
	f := newSelfPasswordFixture(t)
	admin, password, err := f.auth.CreateUserWithRole(t.Context(), "order-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, admin.Username, password, 200)
	if _, err := f.db.Exec("INSERT INTO hosts(id,name) VALUES(1,'a'),(2,'b')"); err != nil {
		t.Fatal(err)
	}
	put := func(before, after []string) error {
		return f.access.PutAssetOrder(t.Context(), admin, cookie.Value, admin.ID, "hosts", before, after)
	}
	before, after := []string{"1", "2"}, []string{"2", "1"}
	result := make(chan error, 2)
	for range 2 {
		go func() { result <- put(before, after) }()
	}
	first, second := <-result, <-result
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, auth.ErrPreferencesConflict) {
		t.Fatalf("concurrent first saves: %v, %v", first, second)
	}
	if _, err := f.db.Exec(`ALTER TABLE audit_logs ADD CONSTRAINT reject_order
CHECK (action <> 'user.preferences.update') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	if err := put(after, before); !errors.Is(err, auth.ErrAuditUnavailable) {
		t.Fatalf("audit failure: %v", err)
	}
	ranks, err := f.access.AssetRanks(t.Context(), admin, "hosts")
	if err != nil || ranks[2] != 1 || ranks[1] != 2 {
		t.Fatalf("failed audit changed sort order: %v, %v", ranks, err)
	}
	if _, err := f.db.Exec("UPDATE sessions SET revoked_at=now() WHERE user_id=$1", admin.ID); err != nil {
		t.Fatal(err)
	}
	if err := put(after, before); !errors.Is(err, auth.ErrPreferencesDenied) {
		t.Fatalf("revoked session: %v", err)
	}
}
