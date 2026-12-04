package operation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/execution"
)

func runFactsTestCommand(t *testing.T, command string) execution.Result {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", command)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	exit := 0
	if err != nil {
		if status, ok := err.(*exec.ExitError); ok {
			exit = status.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	return execution.Result{OutcomeKnown: true, StatePreserved: true, ExitCode: exit, Stdout: stdout.String(), Stderr: stderr.String()}
}

func TestShellCreationEvidenceComesFromGuardedCall(t *testing.T) {
	for _, verb := range []string{"touch", "mkdir"} {
		t.Run(verb, func(t *testing.T) {
			cwd := t.TempDir()
			command := verb + " created"
			probe, ok := ShellTargetCreationSnapshotCommand(command, cwd)
			if !ok {
				t.Fatal("missing creation probe")
			}
			fingerprint, ok := shellProbeFingerprint(runFactsTestCommand(t, probe))
			if !ok {
				t.Fatal("could not bind absent target")
			}
			plan, _ := planShellCommand(command)
			guarded, ok := compileShellCreationPlan(plan, cwd, fingerprint)
			if !ok {
				t.Fatal("creation was not guarded")
			}
			result := runFactsTestCommand(t, guarded)
			facts := &ShellExecutionFacts{TargetCreation: &ShellTargetCreationProof{Path: "created", Fingerprint: fingerprint}}
			record := shellTargetCreationResult(facts, ExecutionRequest{Command: command}, cwd, result)
			if record == nil {
				t.Fatalf("successful guarded creation lost its same-call evidence: %+v", result)
			}
			visible, marker := shellTargetCreationMarkerResult(result.Stderr)
			if visible != "" || marker != record.Fingerprint {
				t.Fatal("private creation marker was not separated from public result")
			}
			snapshot, _ := ShellTargetSnapshotCommand("touch created", cwd)
			current, ok := shellProbeFingerprint(runFactsTestCommand(t, snapshot))
			if !ok || current != record.Fingerprint {
				t.Fatal("created inode did not match the sealed ownership record")
			}
			if duplicate := runFactsTestCommand(t, guarded); duplicate.ExitCode == 0 {
				t.Fatal("a later execution claimed an already existing object")
			}
			if verb == "touch" {
				if err := os.WriteFile(filepath.Join(cwd, "replacement"), []byte("another object"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(filepath.Join(cwd, "replacement"), filepath.Join(cwd, "created")); err != nil {
					t.Fatal(err)
				}
				changed, ok := shellProbeFingerprint(runFactsTestCommand(t, snapshot))
				if !ok || changed == record.Fingerprint {
					t.Fatal("replacement inherited task ownership")
				}
			}
		})
	}
	for _, stderr := range []string{
		"normal error\n", shellTargetCreationMarker + "invalid\n",
		shellTargetCreationMarker + strings.Repeat("a", 64) + "\n" + shellTargetCreationMarker + strings.Repeat("b", 64) + "\n",
	} {
		if _, fingerprint := shellTargetCreationMarkerResult(stderr); fingerprint != "" {
			t.Fatal("ambiguous output was accepted as creation evidence")
		}
	}
	if visible, _ := shellTargetCreationMarkerResult("before\n\x1eopscairn-cre"); visible != "before\n" {
		t.Fatal("partial private marker leaked into a live snapshot")
	}
}

// These checks use a real isolated PostgreSQL ledger. They verify provenance
// and ownership queries, not the presence of any Agent/service/model.
func shellFactsLedger(t *testing.T) (*ExecutionService, *auth.User, string, *managedExecution) {
	t.Helper()
	db := backgroundDatabase(t)
	if _, err := db.Exec(`CREATE TABLE execution_sessions(id bigint,user_id bigint,session_hash text,conversation_id bigint,resource_kind text,resource_id bigint);
CREATE TABLE execution_operations(id bigint,user_id bigint,session_hash text,conversation_id bigint,execution_session_id bigint,action text,decision text,status text,encrypted_request bytea,encrypted_result bytea);
CREATE TABLE audit_logs(actor text,action text,target text)`); err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	actor, token := &auth.User{ID: 9, Username: "facts-owner"}, "facts-test-login"
	item := &managedExecution{owner: actor.ID, login: secrets.Hash(token), conversation: 8,
		binding: executionBinding{ExecutionSessionView: ExecutionSessionView{ID: 21, CWD: "/root", Resource: ResourceRef{Kind: "host", ID: 7}}}}
	return &ExecutionService{db: db, vault: vault}, actor, token, item
}

func insertShellFactsOperation(t *testing.T, service *ExecutionService, actor *auth.User, token string, item *managedExecution, operation idgen.ID, sealed sealedExecution, result any) {
	t.Helper()
	request, err := json.Marshal(sealed)
	if err != nil {
		t.Fatal(err)
	}
	output, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.db.Exec(`INSERT INTO execution_sessions VALUES($1,$2,$3,$4,$5,$6)`, operation+1000, actor.ID, secrets.Hash(token), item.conversation, item.binding.Resource.Kind, item.binding.Resource.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.db.Exec(`INSERT INTO execution_operations VALUES($1,$2,$3,$4,$5,'execute_shell','allowed','completed',$6,$7)`,
		operation, actor.ID, secrets.Hash(token), item.conversation, operation+1000,
		service.vault.Seal(operationAAD(operation), request), service.vault.Seal("execution-result:"+fmt.Sprint(operation), output)); err != nil {
		t.Fatal(err)
	}
}

func TestShellTargetOwnershipRequiresCreationEvidenceAndScope(t *testing.T) {
	service, actor, token, item := shellFactsLedger(t)
	fingerprint := strings.Repeat("a", 64)
	sealed := sealedExecution{Action: "execute_shell", Request: ExecutionRequest{Command: "touch task-file"}, Binding: item.binding,
		ShellFacts: &ShellExecutionFacts{TargetCreation: &ShellTargetCreationProof{Path: "task-file", Fingerprint: strings.Repeat("b", 64)}}}
	insertShellFactsOperation(t, service, actor, token, item, 42, sealed, map[string]any{"target_creation": shellTargetCreationRecord{Path: "task-file", Fingerprint: fingerprint}})
	ctx := context.Background()
	if owned, err := service.shellTargetOwned(ctx, actor, token, item, fingerprint); err != nil || !owned {
		t.Fatal("sealed successful creation not found", owned, err)
	}
	for _, change := range []string{"login", "conversation", "resource", "identity"} {
		otherToken, identity := token, fingerprint
		otherItem := &managedExecution{conversation: item.conversation, binding: item.binding}
		switch change {
		case "login":
			otherToken = "another-login"
		case "conversation":
			otherItem.conversation++
		case "resource":
			otherItem.binding.Resource.ID++
		case "identity":
			identity = strings.Repeat("c", 64)
		}
		if owned, err := service.shellTargetOwned(ctx, actor, otherToken, otherItem, identity); err != nil || owned {
			t.Errorf("%s inherited task ownership: %v %v", change, owned, err)
		}
	}
	if _, err := service.db.Exec(`UPDATE execution_operations SET status='unknown' WHERE id=42`); err != nil {
		t.Fatal(err)
	}
	if owned, err := service.shellTargetOwned(ctx, actor, token, item, fingerprint); err != nil || owned {
		t.Fatal("unknown result established task ownership", owned, err)
	}
}
