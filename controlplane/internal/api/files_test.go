package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Real SSH/SFTP protocol over loopback, isolated temporary filesystem.
func workspaceSFTPServer(t *testing.T, directory string) int {
	t.Helper()
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(key)
	config := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) { return nil, nil }}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer raw.Close()
				conn, channels, requests, err := ssh.NewServerConn(raw, config)
				if err != nil {
					return
				}
				defer conn.Close()
				go ssh.DiscardRequests(requests)
				for channel := range channels {
					if channel.ChannelType() != "session" {
						channel.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					stream, requests, err := channel.Accept()
					if err != nil {
						return
					}
					go func() {
						defer stream.Close()
						for request := range requests {
							if request.Type != "subsystem" {
								request.Reply(false, nil)
								continue
							}
							request.Reply(true, nil)
							server, err := sftp.NewServer(stream, sftp.WithServerWorkingDirectory(directory))
							if err != nil {
								return
							}
							defer server.Close()
							server.Serve()
							return
						}
					}()
				}
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func TestWorkspaceFileAuthorizationAndTransfers(t *testing.T) {
	db := terminalTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	ids, _ := idgen.New(981)
	audit := auth.NewService(db, time.Hour, 4, ids)
	access := authz.NewService(db, audit, ids)
	admin, _, err := audit.CreateUserWithRole(ctx, "files-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	user, password, err := audit.CreateUser(ctx, "files-user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := audit.Authenticate(ctx, user.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	host := ids.NewID()
	if _, err := db.ExecContext(ctx, "INSERT INTO hosts(id,name) VALUES($1,'file-test-host')", host); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	rand.Read(key)
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(key))
	service := sshaccess.NewService(db, ids, vault, access, audit)
	root := t.TempDir()
	connection, err := service.Create(ctx, admin, host, sshaccess.CreateRequest{Name: "files", Address: "127.0.0.1", Port: workspaceSFTPServer(t, root), Username: "tester", AuthType: "ssh_password", Password: "test-only"})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	NewServer(inventory.NewStore(db, ids), time.Minute, agentapi.NewHub(), audit, access, false, time.Hour, false).WithSSH(service).Register(router)
	server := httptest.NewServer(router)
	defer server.Close()
	base := "/api/hosts/" + strconv.FormatInt(int64(host), 10) + "/files"
	query := "?connection_id=" + strconv.FormatInt(int64(connection.ID), 10)
	request := func(method, path, payload, origin string, expected int) []byte {
		t.Helper()
		req, _ := http.NewRequest(method, server.URL+path, strings.NewReader(payload))
		req.Header.Set("Cookie", sessionCookie+"="+token)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != expected {
			t.Fatalf("%s: expected %d got %d %s", path, expected, resp.StatusCode, body)
		}
		return body
	}

	endpointPayload := func(sourceHost idgen.ID, sourcePath string, destinationHost idgen.ID, destinationPath string) string {
		payload, err := json.Marshal(endpointCopy{
			Source:      fileEndpoint{Kind: "asset", Path: sourcePath, Target: fileaccess.Target{Host: sourceHost, Connection: connection.ID}},
			Destination: fileEndpoint{Kind: "asset", Path: destinationPath, Target: fileaccess.Target{Host: destinationHost, Connection: connection.ID}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(payload)
	}
	request("POST", "/api/files/transfer", endpointPayload(host, "/source", host, "/destination"), server.URL, 403)
	deniedDelete, _ := json.Marshal(fileEndpoint{Kind: "asset", Path: filepath.Join(root, "protected"), Target: fileaccess.Target{Host: host, Connection: connection.ID}})
	request("POST", "/api/files/delete", string(deniedDelete), server.URL, 403)
	request("GET", base+query, "", "", 403)
	request("POST", base+"/probe"+query, "", server.URL, 403)
	if err := access.ReplaceGrants(ctx, admin, user.ID, []authz.Grant{{HostID: host, AgentTerminal: true}}); err != nil {
		t.Fatal(err)
	}
	request("GET", base+query, "", "", 403)
	if err := access.ReplaceGrants(ctx, admin, user.ID, []authz.Grant{{HostID: host, SSHConnectionIDs: []idgen.ID{connection.ID}}}); err != nil {
		t.Fatal(err)
	}
	// Change the selected SSH configuration after preparation, as another Panel
	// could. An approved copy must never open the changed configuration.
	pinned, err := service.ExecutionTarget(ctx, user, host, connection.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE ssh_connections SET name=name || '-changed' WHERE id=$1", connection.ID); err != nil {
		t.Fatal(err)
	}
	if _, closer, err := service.OpenFilesWithAudit(ctx, user, host, connection.ID, false, pinned.Fingerprint, nil); !errors.Is(err, sshaccess.ErrTargetChanged) {
		if closer != nil {
			closer.Close()
		}
		t.Fatalf("changed SSH configuration: %v", err)
	}
	if _, err := db.Exec("UPDATE ssh_connections SET name=$1 WHERE id=$2", pinned.Name, connection.ID); err != nil {
		t.Fatal(err)
	}
	request("GET", base+query+"&agent_id=forged", "", "", 400)
	request("GET", base+"?agent_id=forged", "", "", 403)
	request("POST", base+"/probe"+query, "", "https://untrusted.invalid", 403)
	request("POST", base+"/probe"+query+"&agent_id=forged", "", server.URL, 400)
	request("POST", base+"/probe"+query, "", server.URL, 204)
	var probes int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action IN ('files.probe.requested','files.probe.completed')
        AND detail->>'connection_id'=$1 AND detail ? 'operation_id' GROUP BY detail->>'operation_id'`, strconv.FormatInt(int64(connection.ID), 10)).Scan(&probes); err != nil || probes != 2 {
		t.Fatalf("expected request and result audit for the probe, got %d: %v", probes, err)
	}
	body := request("GET", base+query, "", "", 200)
	var listing struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(body, &listing); err != nil || listing.Path != filepath.ToSlash(root) {
		t.Fatal("wrong initial directory", err)
	}
	filename := filepath.ToSlash(filepath.Join(root, "payload.txt"))
	t.Run("lost save receipt", func(t *testing.T) {
		files := fileaccess.Service{SSH: service, Authz: access, Audit: audit}
		session, err := files.Open(ctx, user, fileaccess.Target{Host: host, Connection: connection.ID}, "save_text", filename)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		err = session.Finish("save_text", filename, fileaccess.ErrUnconfirmed)
		if _, _, code := fileErrorDetail(err); code != "outcome_unknown" {
			t.Fatalf("unsafe retry signal: %s", code)
		}
		var outcome, reason string
		if err := db.QueryRowContext(ctx, `SELECT detail->>'outcome',detail->>'reason_code' FROM audit_logs
WHERE action='files.save_text.failed_or_interrupted' AND target=$1 AND detail->>'path'=$2`, strconv.FormatInt(int64(host), 10), filename).Scan(&outcome, &reason); err != nil || outcome != "failed" || reason != "save_unconfirmed" {
			t.Fatalf("save audit %q %q: %v", outcome, reason, err)
		}
	})
	fileQuery := query + "&path=" + url.QueryEscape(filename)
	request("POST", base+"/upload"+fileQuery, "file contents", "https://untrusted.invalid", 403)
	request("POST", base+"/upload"+fileQuery, "file contents", server.URL, 200)
	var actualCredential, auditedCredential string
	if err := db.QueryRow("SELECT credential_id::text FROM ssh_connections WHERE id=$1", connection.ID).Scan(&actualCredential); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT detail->>'credential_id' FROM audit_logs WHERE action='files.upload.completed' AND target=$1 ORDER BY id DESC LIMIT 1", strconv.FormatInt(int64(host), 10)).Scan(&auditedCredential); err != nil || auditedCredential != actualCredential {
		t.Fatal("file transfer audit lost its actual SSH credential association")
	}
	var resourceName, hostName string
	if err := db.QueryRow("SELECT detail->>'resource_name',detail->>'host_name' FROM audit_logs WHERE action='files.upload.completed' AND target=$1 ORDER BY id DESC LIMIT 1", strconv.FormatInt(int64(host), 10)).Scan(&resourceName, &hostName); err != nil || resourceName != "files" || hostName != "file-test-host" {
		t.Fatal("file operation did not preserve connection and asset name snapshots")
	}

	// Destination authorization must be checked independently of the source.
	request("POST", "/api/files/transfer", endpointPayload(host, filename, ids.NewID(), "/forbidden"), server.URL, 403)
	request("POST", "/api/files/transfer", endpointPayload(host, filename, host, filename+".copy"), "https://untrusted.invalid", 403)
	copyBody := request("POST", "/api/files/transfer", endpointPayload(host, filename, host, filename+".copy"), server.URL, 200)
	if !bytes.Contains(copyBody, []byte(`"state":"completed"`)) {
		t.Fatalf("copy did not complete: %s", copyBody)
	}
	if copied, err := os.ReadFile(filename + ".copy"); err != nil || string(copied) != "file contents" {
		t.Fatalf("copy contents: %q, %v", copied, err)
	}
	var correlated int
	if err := db.QueryRow(`SELECT count(DISTINCT action) FROM audit_logs
        WHERE action IN ('files.transfer.requested','files.asset_copy_read.completed','files.asset_copy_write.completed','files.transfer.result')
        AND detail->>'path'=$1 AND detail->>'destination_path'=$2 AND detail->>'operation_id'='transfer:'||(detail->>'session_id')
        GROUP BY detail->>'session_id'`, filename, filename+".copy").Scan(&correlated); err != nil || correlated != 4 {
		t.Fatalf("copy endpoint audits lost shared paths or transfer ID: %d %v", correlated, err)
	}
	// Two changes to the same path must remain distinct. The previous mode
	// only appears in the result, after the SFTP handle has been verified.
	copyQuery := fileQuery + ".copy"
	var attrs fileaccess.Attributes
	for range 2 {
		if err := json.Unmarshal(request("GET", base+"/attributes"+copyQuery, "", "", 200), &attrs); err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(gin.H{"version": attrs.Version, "permissions": attrs.Permissions ^ 0040})
		request("POST", base+"/chmod"+copyQuery, string(payload), server.URL, 200)
	}
	changes, err := audit.AuditOperations(ctx, admin, auth.AuditFilter{Action: "files.chmod"}, 1, "")
	if err != nil || len(changes.Items) != 2 {
		t.Fatalf("expected two permission changes, got %d: %v", len(changes.Items), err)
	}
	for _, change := range changes.Items {
		var detail auth.AuditDetail
		if json.Unmarshal(change.Detail, &detail) != nil || change.EventCount != 2 || change.Status != "succeeded" ||
			detail.Path != filename+".copy" || detail.ConnectionID != connection.ID || detail.Mode == "" || detail.PreviousMode == "" || detail.Mode == detail.PreviousMode {
			t.Fatalf("permission change lost result or target: %+v", change)
		}
	}
	directory := filepath.Join(root, "tree")
	if err := os.MkdirAll(filepath.Join(directory, "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "zero"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	copyBody = request("POST", "/api/files/transfer", endpointPayload(host, directory, host, directory+".copy"), server.URL, 200)
	if !bytes.Contains(copyBody, []byte(`"state":"completed"`)) {
		t.Fatalf("recursive copy: %s", copyBody)
	}
	if info, err := os.Stat(filepath.Join(directory+".copy", "empty")); err != nil || !info.IsDir() {
		t.Fatalf("empty directory missing: %v", err)
	}
	copyBody = request("POST", "/api/files/transfer", endpointPayload(host, directory, host, directory+".copy"), server.URL, 200)
	if !bytes.Contains(copyBody, []byte(`"state":"failed"`)) {
		t.Fatalf("collision was not refused: %s", copyBody)
	}
	// A failure after publishing the root directory must not be shown as a
	// complete failure or as a successful read of the source directory.
	if _, err := db.ExecContext(ctx, `CREATE FUNCTION reject_copy_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action = 'files.asset_copy_write.requested' THEN RAISE EXCEPTION 'audit offline'; END IF; RETURN NEW; END $$;
CREATE TRIGGER reject_copy_write BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_copy_write()`); err != nil {
		t.Fatal(err)
	}
	request("POST", "/api/files/transfer", endpointPayload(host, directory, host, directory+".partial"), server.URL, 200)
	var partial int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='files.transfer.result' AND detail->>'destination_path'=$1
        AND detail->>'outcome'='failed' AND detail->>'change_kind'='partial'`, directory+".partial").Scan(&partial); err != nil || partial != 1 {
		t.Fatal("missing partial transfer result", err)
	}
	if _, err := db.ExecContext(ctx, "DROP TRIGGER reject_copy_write ON audit_logs"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filename, filepath.Join(directory, "link")); err != nil {
		t.Fatal(err)
	}
	copyBody = request("POST", "/api/files/transfer", endpointPayload(host, directory, host, directory+".links"), server.URL, 200)
	if !bytes.Contains(copyBody, []byte(`"state":"completed"`)) || !bytes.Contains(copyBody, []byte(`"skipped":[`)) || !bytes.Contains(copyBody, []byte(filepath.Join(directory, "link"))) {
		t.Fatalf("symlink skip was not reported: %s", copyBody)
	}
	if _, err := os.Lstat(filepath.Join(directory+".links", "link")); !os.IsNotExist(err) {
		t.Fatal("symlink was copied")
	}
	if _, err := os.Stat(filepath.Join(directory+".links", "empty")); err != nil {
		t.Fatal("regular directory was not copied", err)
	}
	deletePayload := func(host idgen.ID, filename string) string {
		body, _ := json.Marshal(fileEndpoint{Kind: "asset", Path: filename, Target: fileaccess.Target{Host: host, Connection: connection.ID}})
		return string(body)
	}
	request("POST", "/api/files/delete", deletePayload(host, directory+".links"), "https://untrusted.invalid", 403)
	request("POST", "/api/files/delete", deletePayload(host, "/"), server.URL, 400)
	request("POST", "/api/files/delete", deletePayload(host, "/C:"), server.URL, 400)
	request("POST", "/api/files/delete", strings.Replace(deletePayload(host, filename), `"kind":"asset"`, `"kind":"personal"`, 1), server.URL, 400)
	request("POST", "/api/files/delete", deletePayload(host, directory+".links"), server.URL, 204)
	if _, err := os.Stat(directory + ".links"); !os.IsNotExist(err) {
		t.Fatal("recursive delete failed", err)
	}
	request("POST", "/api/files/delete", deletePayload(host, filepath.Join(directory, "link")), server.URL, 204)
	if _, err := os.Stat(filename); err != nil {
		t.Fatal("delete followed symlink", err)
	}
	var deleteAudits int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='files.remove.completed'`).Scan(&deleteAudits); err != nil || deleteAudits != 2 {
		t.Fatal("missing deletion result audits", deleteAudits, err)
	}

	uncertain := filepath.Join(root, "delete-unknown")
	if err := os.WriteFile(uncertain, []byte("delete"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE FUNCTION reject_remove_result() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action = 'files.remove.completed' THEN RAISE EXCEPTION 'audit offline'; END IF; RETURN NEW; END $$;
CREATE TRIGGER reject_remove_result BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_remove_result()`); err != nil {
		t.Fatal(err)
	}
	body = request("POST", "/api/files/delete", deletePayload(host, uncertain), server.URL, 400)
	if !bytes.Contains(body, []byte(`"code":"outcome_unknown"`)) || !bytes.Contains(body, []byte(fileaccess.ErrResultAudit.Error())) {
		t.Fatal("lost delete audit uncertainty", string(body))
	}
	if _, err := os.Lstat(uncertain); !os.IsNotExist(err) {
		t.Fatal("real deletion did not happen", err)
	}
	if _, err := db.ExecContext(ctx, "DROP TRIGGER reject_remove_result ON audit_logs"); err != nil {
		t.Fatal(err)
	}
	request("POST", base+"/upload"+fileQuery, "changed", server.URL, 409)
	request("POST", base+"/upload"+fileQuery+"&overwrite=true", "changed", server.URL, 200)
	if result := request("GET", base+"/download"+fileQuery, "", "", 200); !bytes.Equal(result, []byte("changed")) {
		t.Fatal("download corrupted")
	}

	// A completed write with failed result audit must remain unknown.
	if _, err := db.ExecContext(ctx, `CREATE FUNCTION reject_copy_result() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action = 'files.asset_copy_write.completed' THEN RAISE EXCEPTION 'audit offline'; END IF; RETURN NEW; END $$;
CREATE TRIGGER reject_copy_result BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_copy_result()`); err != nil {
		t.Fatal(err)
	}
	copyBody = request("POST", "/api/files/transfer", endpointPayload(host, filename, host, filename+".unknown"), server.URL, 200)
	if !bytes.Contains(copyBody, []byte(`"state":"unknown"`)) {
		t.Fatalf("result audit failure lost unknown state: %s", copyBody)
	}
	var uncertainTransfers int
	if err := db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='files.transfer.result' AND detail->>'destination_path'=$1
        AND detail->>'outcome'='unknown'`, filename+".unknown").Scan(&uncertainTransfers); err != nil || uncertainTransfers != 1 {
		t.Fatal("missing unknown transfer result", err)
	}
	if copied, err := os.ReadFile(filename + ".unknown"); err != nil || string(copied) != "changed" {
		t.Fatalf("unconfirmed write missing: %q, %v", copied, err)
	}
	if _, err := db.ExecContext(ctx, "DROP TRIGGER reject_copy_result ON audit_logs"); err != nil {
		t.Fatal(err)
	}
	transfers, err := audit.AuditOperations(ctx, admin, auth.AuditFilter{Action: "files.transfer"}, 1, "")
	if err != nil || len(transfers.Items) != 6 {
		t.Fatalf("expected six independent transfers, got %d: %v", len(transfers.Items), err)
	}
	for i, expected := range []string{"unknown", "partial", "partial", "failed", "succeeded", "succeeded"} {
		row := transfers.Items[i]
		var detail auth.AuditDetail
		if json.Unmarshal(row.Detail, &detail) != nil || row.Status != expected || row.EventCount < 3 || detail.HostID != host ||
			detail.Path == "" || detail.DestinationPath == "" || !strings.HasPrefix(detail.Context, "completed=") {
			t.Fatalf("expected %s transfer summary, got %+v", expected, row)
		}
	}
	// Audit admission failure must not create a file.
	if _, err := db.ExecContext(ctx, `CREATE FUNCTION reject_file_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action LIKE 'files.%' THEN RAISE EXCEPTION 'audit offline'; END IF; RETURN NEW; END $$;
CREATE TRIGGER reject_file_audit BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_file_audit()`); err != nil {
		t.Fatal(err)
	}
	deniedFile := filepath.ToSlash(filepath.Join(root, "audit-denied.txt"))
	request("POST", base+"/upload"+query+"&path="+url.QueryEscape(deniedFile), "must not write", server.URL, 503)
	request("POST", base+"/probe"+query, "", server.URL, 503)
	if _, err := os.Stat(deniedFile); !os.IsNotExist(err) {
		t.Fatal("audit failure dispatched write")
	}
	if _, err := db.ExecContext(ctx, "DROP TRIGGER reject_file_audit ON audit_logs"); err != nil {
		t.Fatal(err)
	}
	// Revocation cancels a slow transfer without granting another route.
	reader, writer := io.Pipe()
	req, _ := http.NewRequestWithContext(ctx, "POST", server.URL+base+"/upload"+query+"&path="+url.QueryEscape(filepath.ToSlash(filepath.Join(root, "slow.txt"))), reader)
	req.ContentLength = 1024
	req.Header.Set("Cookie", sessionCookie+"="+token)
	done := make(chan error, 1)
	go func() {
		response, err := http.DefaultClient.Do(req)
		if response != nil {
			response.Body.Close()
		}
		done <- err
	}()
	writer.Write([]byte("partial"))
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(root, "slow.txt")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			writer.Close()
			t.Fatal("slow upload did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := access.ReplaceGrants(ctx, admin, user.ID, nil); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("revocation did not close transfer")
	}
	request("GET", base+query, "", "", 403)
}
