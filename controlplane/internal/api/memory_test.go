package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
)

func TestMemoryHTTPAuthorizationHistoryAndIdempotency(t *testing.T) {
	db := terminalTestDB(t)
	ctx := context.Background()
	ids, err := idgen.New(973)
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	tokens := make(map[string]string)
	users := make(map[string]*auth.User)
	for _, name := range []string{"memory-admin", "memory-reader", "memory-private"} {
		role := "user"
		if name == "memory-admin" {
			role = "admin"
		}
		user, password, err := audit.CreateUserWithRole(ctx, name, role)
		if err != nil {
			t.Fatal(err)
		}
		_, token, err := audit.Authenticate(ctx, name, password)
		if err != nil {
			t.Fatal(err)
		}
		users[name], tokens[name] = user, token
	}
	if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES (2001,'memory-visible'),(2002,'memory-hidden')"); err != nil {
		t.Fatal(err)
	}
	if err := access.ReplaceGrants(ctx, users["memory-admin"], users["memory-reader"].ID, []authz.Grant{{HostID: 2001}}); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).
		WithMemory(memory.New(db, ids, audit)).Register(router)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	request := func(user, method, path, payload, key, origin string, statuses ...int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if user != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tokens[user]})
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		if origin == "same" {
			origin = server.URL
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		for _, status := range statuses {
			if response.StatusCode == status {
				if response.StatusCode == 200 && response.Header.Get("Cache-Control") != "private, no-store" {
					t.Fatal("memory content permits shared caching")
				}
				return body
			}
		}
		t.Fatalf("%s %s status=%d: %s", method, path, response.StatusCode, body)
		return nil
	}
	decodeMutation := func(body []byte) memory.Mutation {
		t.Helper()
		var result memory.Mutation
		if err := json.Unmarshal(body, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	pathFor := func(id idgen.ID) string { return "/api/memories/" + strconv.FormatInt(int64(id), 10) }
	versionBody := func(version idgen.Long) string {
		return `{"version":"` + strconv.FormatInt(int64(version), 10) + `"}`
	}
	request("", "GET", "/api/memories?kind=personal", "", "", "", 401)
	create := `{"kind":"machine","host_id":"2001","content":"Service configuration path never-in-general-audit-content-20261027","fact_type":"fact"}`
	request("memory-admin", "POST", "/api/memories", `{"kind":"personal","content":"new","body":"old"}`, uuid.NewString(), "same", 400)
	request("memory-admin", "POST", "/api/memories", create, uuid.NewString(), "https://other.example", 403)
	request("memory-admin", "POST", "/api/memories", create, "", "same", 400)
	request("memory-reader", "POST", "/api/memories", create, uuid.NewString(), "same", 403)
	key := uuid.NewString()
	created := decodeMutation(request("memory-admin", "POST", "/api/memories", create, key, "same", 200))
	if created.Entry.ID <= 0 || !created.Changed {
		t.Fatal("successful create did not identify the changed memory")
	}
	replayed := decodeMutation(request("memory-admin", "POST", "/api/memories", create, key, "same", 200))
	if replayed.Entry.ID != created.Entry.ID || !replayed.Replayed {
		t.Fatal("same request created a duplicate memory")
	}
	request("memory-admin", "POST", "/api/memories", strings.Replace(create, "Service configuration path", "changed request", 1), key, "same", 409)
	var page memory.Page
	list := request("memory-reader", "GET", "/api/memories?kind=machine", "", "", "", 200)
	if err := json.Unmarshal(list, &page); err != nil || len(page.Items) != 1 || page.Items[0].Content != created.Entry.Content || created.Entry.Content == "" {
		t.Fatal("authorized list should include the memory content", err)
	}
	path := pathFor(created.Entry.ID)
	request("memory-private", "GET", path, "", "", "", 403, 404)
	request("memory-reader", "GET", path, "", "", "", 200)
	request("memory-reader", "DELETE", path, versionBody(created.Entry.Version), uuid.NewString(), "same", 403)
	update := `{"kind":"machine","host_id":"2001","content":"Updated service path new detail","fact_type":"fact","version":"` + strconv.FormatInt(int64(created.Entry.Version), 10) + `"}`
	changed := decodeMutation(request("memory-admin", "PUT", path, update, uuid.NewString(), "same", 200))
	request("memory-admin", "PUT", path, update, uuid.NewString(), "same", 409)
	history := request("memory-reader", "GET", path+"/history", "", "", "", 200)
	if !bytes.Contains(history, []byte("never-in-general-audit-content-20261027")) || !bytes.Contains(history, []byte("new detail")) {
		t.Fatal("authorized history lost prior or current content")
	}
	deleted := decodeMutation(request("memory-admin", "DELETE", path, versionBody(changed.Entry.Version), uuid.NewString(), "same", 200))
	if deleted.Entry.DeletedAt == nil {
		t.Fatal("delete did not preserve a tombstone")
	}
	request("memory-reader", "POST", path+"/restore", versionBody(deleted.Entry.Version), uuid.NewString(), "same", 403)
	restored := decodeMutation(request("memory-admin", "POST", path+"/restore", versionBody(deleted.Entry.Version), uuid.NewString(), "same", 200))
	if restored.Entry.DeletedAt != nil || restored.Entry.Content != "Updated service path new detail" {
		t.Fatal("restore changed content or left the tombstone")
	}
	if err := access.ReplaceGrants(ctx, users["memory-admin"], users["memory-reader"].ID, nil); err != nil {
		t.Fatal(err)
	}
	request("memory-reader", "GET", path, "", "", "", 403, 404)
	request("memory-reader", "GET", path+"/history", "", "", "", 403, 404)
	createEnvironment := `{"kind":"environment","content":"Cross host route environment detail","related_host_ids":["2001","2002"],"fact_type":"fact"}`
	environment := decodeMutation(request("memory-admin", "POST", "/api/memories", createEnvironment, uuid.NewString(), "same", 200))
	envPath := pathFor(environment.Entry.ID)
	request("memory-private", "GET", envPath, "", "", "", 403, 404)
	readers := `{"version":"` + strconv.FormatInt(int64(environment.Entry.Version), 10) + `","user_ids":["` + strconv.FormatInt(int64(users["memory-private"].ID), 10) + `"]}`
	body := request("memory-admin", "PUT", envPath+"/readers", readers, "", "same", 200)
	var shared memory.Entry
	if err := json.Unmarshal(body, &shared); err != nil {
		t.Fatal(err)
	}
	request("memory-private", "GET", envPath, "", "", "", 200)
	request("memory-private", "GET", envPath+"/readers", "", "", "", 403)
	request("memory-private", "PUT", envPath+"/readers", readers, "", "same", 403)
	clearReaders := `{"version":"` + strconv.FormatInt(int64(shared.Version), 10) + `","user_ids":[]}`
	request("memory-admin", "PUT", envPath+"/readers", clearReaders, "", "same", 200)
	request("memory-private", "GET", envPath, "", "", "", 403, 404)
	personal := decodeMutation(request("memory-private", "POST", "/api/memories", `{"kind":"personal","content":"Private preference private-personal-contents","fact_type":"fact"}`, uuid.NewString(), "same", 200))
	request("memory-admin", "GET", pathFor(personal.Entry.ID), "", "", "", 403, 404)
	request("memory-admin", "GET", pathFor(personal.Entry.ID)+"/history", "", "", "", 403, 404)
	request("memory-private", "POST", "/api/memories", `{"kind":"personal","content":"forged source","source":{"kind":"ai"}}`, uuid.NewString(), "same", 400)
	request("memory-private", "POST", "/api/memories", "{\"kind\":\"personal\",\"content\":\""+string([]byte{0xff})+"\"}", uuid.NewString(), "same", 400)
	var leaked bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM audit_logs WHERE action LIKE 'memory.%' AND (detail::text LIKE '%never-in-general-audit-content-20261027%' OR detail::text LIKE '%private-personal-contents%'))`).Scan(&leaked); err != nil || leaked {
		t.Fatal("ordinary audit must not expose memory content", err)
	}
}
