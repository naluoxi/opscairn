package operation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/execution"
)

// These are real PostgreSQL/auth/Operation regressions over retained Agent job
// facts. The Hub is deliberately offline; no remote shell is started or replayed.
func TestExecutionStatusRetainsCanonicalTerminalResult(t *testing.T) {
	for index, status := range []string{"completed", "failed", "cancelled", "unknown"} {
		t.Run(status, func(t *testing.T) {
			db := backgroundDatabase(t)
			schema, err := os.ReadFile("../../schema/schema.sql")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(string(schema)); err != nil {
				t.Fatal(err)
			}
			ids, err := idgen.New(979)
			if err != nil {
				t.Fatal(err)
			}
			vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
			if err != nil {
				t.Fatal(err)
			}
			audit := auth.NewService(db, time.Hour, 4, ids)
			actor, password, err := audit.CreateUser(context.Background(), "status-owner")
			if err != nil {
				t.Fatal(err)
			}
			_, token, err := audit.Authenticate(context.Background(), actor.Username, password)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO ai_models(id,name,protocol,base_url,model,system_prompt,max_output_tokens,cache_mode,encrypted_key)
VALUES(1,'test','responses','http://127.0.0.1:1/v1','test','test',1,'default','')`); err != nil {
				t.Fatal(err)
			}
			toolVersion := 3 + min(index, 2)
			if _, err := db.Exec(`INSERT INTO ai_conversations(id,user_id,model_id,model_version,title,tool_version)
VALUES(8,$1,1,1,'status compatibility',$2)`, actor.ID, toolVersion); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("INSERT INTO hosts(id,name) VALUES(7,'retained execution host')"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("INSERT INTO host_grants(host_id,user_id,agent_terminal) VALUES(7,$1,true)", actor.ID); err != nil {
				t.Fatal(err)
			}
			binding := executionBinding{
				ExecutionSessionView: ExecutionSessionView{ID: 21, Transport: "agent", Resource: ResourceRef{Kind: "host", ID: 7}, CWD: "/tmp", State: "active", Revision: 3},
				AgentID:              "offline-agent", Instance: strings.Repeat("a", 48), RemoteID: strings.Repeat("b", 32), Sequence: 1, ExecutionID: 41,
			}
			if status == "cancelled" || status == "unknown" {
				binding.State = "lost"
			}
			bindingJSON, _ := json.Marshal(binding)
			if _, err := db.Exec(`INSERT INTO execution_sessions(id,user_id,session_hash,conversation_id,transport,resource_kind,resource_id,encrypted_binding,state,revision)
VALUES(21,$1,$2,8,'agent','host',7,$3,$4,3)`, actor.ID, secrets.Hash(token), vault.Seal("execution-session:21", bindingJSON), binding.State); err != nil {
				t.Fatal(err)
			}
			original := binding
			original.Sequence, original.ExecutionID = 0, 0
			sealed, _ := json.Marshal(sealedExecution{Action: "execute_shell", Request: ExecutionRequest{SessionID: 21, Command: "original command"}, Binding: original, PolicyVersion: 1})
			result := execution.Result{Sequence: 1, ExitCode: 0, OutcomeKnown: true, StatePreserved: true, Stdout: "original result"}
			if status == "failed" {
				result.ExitCode = 7
			}
			if status == "cancelled" {
				result.ExitCode, result.OutcomeKnown, result.StatePreserved = -1, false, false
			}
			// A known process exit cannot upgrade an unknown execution ledger.
			if status == "unknown" {
				result.StatePreserved = false
			}
			payload := map[string]any{"execution_id": idgen.ID(41), "status": status, "running": false, "session": binding.ExecutionSessionView, "result": result}
			if status == "cancelled" {
				payload["cancelled"] = true
			}
			encoded, _ := json.Marshal(payload)
			if _, err := db.Exec(`INSERT INTO execution_operations(id,user_id,session_hash,conversation_id,execution_session_id,action,encrypted_request,request_sha256,mode,policy_version,requires_approval,mandatory,reason,decision,status,encrypted_result,expires_at,started_at,finished_at)
VALUES(41,$1,$2,8,21,'execute_shell',$3,'retained-test','full',1,false,false,'','allowed',$4,$5,now()+interval '1 hour',now(),now())`, actor.ID, secrets.Hash(token), vault.Seal(operationAAD(41), sealed), status, vault.Seal("execution-result:41", encoded)); err != nil {
				t.Fatal(err)
			}
			access := authz.NewService(db, audit, ids)
			service := NewExecutionService(db, ids, vault, access, audit, agentapi.NewHub(), nil, nil)
			t.Cleanup(service.Close)
			job := backgroundJob()
			t.Cleanup(job.cancel)
			job.actor, job.token, job.binding, job.status, job.active, job.payload = *actor, token, binding, status, false, encoded
			item := &managedExecution{owner: actor.ID, login: secrets.Hash(token), conversation: 8, binding: binding, touched: time.Now(), job: job}
			job.item = item
			service.mu.Lock()
			service.sessions[21] = item
			service.mu.Unlock()
			outcome, err := service.Execute(context.Background(), actor, token, 8, 0, "get_execution_status", json.RawMessage(`{"session_id":"21"}`), nil)
			if err != nil {
				t.Fatal("retained status needed a replacement Agent or session", err)
			}
			var got struct {
				ExecutionID idgen.ID         `json:"execution_id"`
				Status      string           `json:"status"`
				Running     bool             `json:"running"`
				Cancelled   bool             `json:"cancelled"`
				Result      execution.Result `json:"result"`
			}
			if err := json.Unmarshal(outcome.Data, &got); err != nil {
				t.Fatal(err)
			}
			if got.ExecutionID != 41 || got.Status != status || got.Running || got.Result.Stdout != "original result" || got.Cancelled != (status == "cancelled") {
				t.Fatalf("lost canonical terminal fact: %s", outcome.Data)
			}
			if status == "unknown" && !outcome.Stop {
				t.Fatal("unknown was silently upgraded to success")
			}
			var stored string
			var operations int
			if err := db.QueryRow("SELECT status FROM execution_operations WHERE id=41").Scan(&stored); err != nil || stored != got.Status {
				t.Fatal("status differs from the original ledger", err)
			}
			if err := db.QueryRow("SELECT count(*) FROM execution_operations").Scan(&operations); err != nil || operations != 1 {
				t.Fatal("status read created another operation", err)
			}
			var reads int
			if err := db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='execution.output.read' AND target=$1", fmt.Sprint(41)).Scan(&reads); err != nil || reads != 1 {
				t.Fatal("canonical status read was not audited", err)
			}
		})
	}
}
