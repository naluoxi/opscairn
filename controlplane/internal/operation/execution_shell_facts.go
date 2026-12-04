package operation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/execution"
)

// ShellExecutionFacts stays inside the encrypted operation request. Only Review
// contains model-visible facts; executable guards and creation evidence do not.
type ShellExecutionFacts struct {
	Review         ShellReviewFacts          `json:"review"`
	TargetCreation *ShellTargetCreationProof `json:"target_creation,omitempty"`
}

type ShellTargetCreationProof struct {
	Path        string `json:"path"`
	Fingerprint string `json:"fingerprint"`
}

type shellTargetCreationRecord struct {
	Path        string `json:"path"`
	Fingerprint string `json:"fingerprint"`
}

// The caller owns item.op. Preparation probes change the original sequence and
// revision, so the caller must seal item.binding only after collecting facts.
func (s *ExecutionService) collectShellExecutionFacts(ctx context.Context, actor *auth.User, token string, item *managedExecution, request ExecutionRequest) (ShellExecutionFacts, error) {
	var facts ShellExecutionFacts
	if item.binding.State != "active" || item.binding.Resource.Kind != "host" {
		return facts, nil
	}
	readTargets, err := s.collectShellReadFacts(ctx, actor, token, item, request.Command)
	if err != nil {
		return facts, err
	}
	facts.Review.Targets = readTargets
	if plan, ok := planShellCommand(request.Command); ok && len(plan.Paths) == 1 {
		if command, supported := ShellTargetCreationSnapshotCommand(request.Command, item.binding.CWD); supported {
			result, err := s.shellFactsProbe(ctx, actor, token, item, "target_absent", command)
			if err != nil {
				return facts, err
			}
			if fingerprint, absent := shellProbeFingerprint(result); absent {
				facts.TargetCreation = &ShellTargetCreationProof{Path: plan.Paths[0], Fingerprint: fingerprint}
				return facts, nil
			}
		}
		if command, supported := ShellTargetSnapshotCommand(request.Command, item.binding.CWD); supported &&
			(plan.Delete || shellPlanRisk(RequestApproval, plan, item.binding.CWD).Mandatory) {
			result, err := s.shellFactsProbe(ctx, actor, token, item, "target_identity", command)
			if err != nil {
				return facts, err
			}
			fingerprint, ok := shellProbeFingerprint(result)
			if !ok {
				return facts, executionFailure("shell_path_unresolved", "无法核实实际目标，请重新准备")
			}
			owned, err := s.shellTargetOwned(ctx, actor, token, item, fingerprint)
			if err != nil {
				return facts, err
			}
			facts.Review.Targets = []ShellTargetReviewFact{{Path: plan.Paths[0], Fingerprint: fingerprint, Owned: owned}}
			return facts, nil
		}
	}

	return facts, nil
}

func shellProbeFingerprint(result execution.Result) (string, bool) {
	fields := strings.Fields(result.Stdout)
	if !result.OutcomeKnown || result.ExitCode != 0 || result.Truncated || len(fields) != 2 || fields[1] != "-" || !shellFingerprint(fields[0]) {
		return "", false
	}
	return fields[0], true
}

const shellTargetCreationMarker = "\x1eopscairn-created-target:"

func shellTargetCreationMarkerResult(stderr string) (string, string) {
	var visible strings.Builder
	fingerprint, count := "", 0
	for _, line := range strings.SplitAfter(stderr, "\n") {
		if index := strings.Index(line, shellTargetCreationMarker); index >= 0 {
			visible.WriteString(line[:index])
			count++
			value := strings.TrimSuffix(line[index+len(shellTargetCreationMarker):], "\n")
			if shellFingerprint(value) {
				fingerprint = value
			}
			continue
		}
		if index := strings.IndexByte(line, '\x1e'); index >= 0 && strings.HasPrefix(shellTargetCreationMarker, line[index:]) {
			visible.WriteString(line[:index])
			continue
		}
		visible.WriteString(line)
	}
	if count != 1 {
		fingerprint = ""
	}
	return visible.String(), fingerprint
}

func shellTargetCreationResult(facts *ShellExecutionFacts, request ExecutionRequest, cwd string, result execution.Result) *shellTargetCreationRecord {
	if facts == nil || facts.TargetCreation == nil || !result.OutcomeKnown || result.ExitCode != 0 || result.Truncated {
		return nil
	}
	plan, ok := planShellCommand(request.Command)
	if !ok || len(plan.Paths) != 1 || plan.Paths[0] != facts.TargetCreation.Path {
		return nil
	}
	if _, valid := compileShellCreationPlan(plan, cwd, facts.TargetCreation.Fingerprint); !valid {
		return nil
	}
	_, fingerprint := shellTargetCreationMarkerResult(result.Stderr)
	if fingerprint == "" {
		return nil
	}
	return &shellTargetCreationRecord{Path: plan.Paths[0], Fingerprint: fingerprint}
}

func (s *ExecutionService) shellTargetOwned(ctx context.Context, actor *auth.User, token string, item *managedExecution, fingerprint string) (bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT o.id,o.encrypted_request,o.encrypted_result FROM execution_operations o
JOIN execution_sessions e ON e.id=o.execution_session_id
WHERE o.user_id=$1 AND o.session_hash=$2 AND o.conversation_id=$3 AND o.action='execute_shell'
AND o.decision='allowed' AND o.status='completed' AND e.user_id=$1 AND e.session_hash=$2 AND e.conversation_id=$3
AND e.resource_kind=$4 AND e.resource_id=$5 ORDER BY o.id DESC`, actor.ID, secrets.Hash(token), item.conversation, item.binding.Resource.Kind, item.binding.Resource.ID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var operation idgen.ID
		var encryptedRequest, encryptedResult []byte
		if err := rows.Scan(&operation, &encryptedRequest, &encryptedResult); err != nil {
			return false, err
		}
		plain, err := s.vault.Open("execution-result:"+fmt.Sprint(operation), encryptedResult)
		if err != nil {
			continue
		}
		var result struct {
			Creation *shellTargetCreationRecord `json:"target_creation"`
		}
		err = json.Unmarshal(plain, &result)
		clear(plain)
		if err != nil || result.Creation == nil || result.Creation.Fingerprint != fingerprint {
			continue
		}
		plain, err = s.vault.Open(operationAAD(operation), encryptedRequest)
		if err != nil {
			return false, err
		}
		var sealed sealedExecution
		err = json.Unmarshal(plain, &sealed)
		clear(plain)
		if err != nil || sealed.ShellFacts == nil || sealed.ShellFacts.TargetCreation == nil || sealed.Binding.Resource != item.binding.Resource {
			continue
		}
		plan, ok := planShellCommand(sealed.Request.Command)
		if !ok || len(plan.Paths) != 1 || plan.Paths[0] != result.Creation.Path || plan.Paths[0] != sealed.ShellFacts.TargetCreation.Path {
			continue
		}
		if _, supported := compileShellCreationPlan(plan, sealed.Binding.CWD, sealed.ShellFacts.TargetCreation.Fingerprint); supported {
			return true, nil
		}
	}
	return false, rows.Err()
}

// A probe is a fixed backend read, not an assistant operation or retry. It has
// its own remote ID, uses the existing physical session, and is audited before
// dispatch. A transport-unknown probe fences that session instead of replaying.
func (s *ExecutionService) shellFactsProbe(ctx context.Context, actor *auth.User, token string, item *managedExecution, kind, command string) (execution.Result, error) {
	var result execution.Result
	if err := s.resource(ctx, actor, token, item.binding); err != nil {
		return result, err
	}
	probe := s.ids.NewID()
	detail, _ := json.Marshal(map[string]any{"kind": kind, "session_id": item.binding.ID, "resource": item.binding.Resource,
		"sequence": item.binding.Sequence + 1, "command_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(command)))})
	if err := s.audit.Audit(ctx, actor.Username, "execution.facts.dispatched", fmt.Sprint(probe), string(detail)); err != nil {
		return result, err
	}
	item.binding.Sequence++
	item.binding.Revision++
	if err := s.saveSession(ctx, item); err != nil {
		item.binding.State = "lost"
		return result, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var err error
	if item.binding.Transport == "ssh" {
		result, err = s.ssh.RunExecution(probeCtx, actor, item.binding.SSH, item.binding.CWD, command)
		result.Sequence = item.binding.Sequence
	} else if item.binding.Transport == "agent" {
		wire := execution.Request{Action: "run", Instance: item.binding.Instance, Session: item.binding.RemoteID,
			Sequence: item.binding.Sequence, Command: command, ExecutionID: fmt.Sprint(probe), WaitMS: 1000}
		for {
			var response execution.Response
			response, err = s.hub.ExchangeExecution(probeCtx, item.binding.AgentID, wire)
			result = response.Result
			if err != nil || response.Error != "" || result.Sequence != wire.Sequence {
				err = ErrOutcomeUnknown
				break
			}
			if !response.Running {
				break
			}
			// Fetch this exact probe ID; never submit the command a second time.
			wire.Action, wire.Command = "result", ""
		}
		if !result.StatePreserved || result.CWD != "" && result.CWD != item.binding.CWD {
			err = ErrOutcomeUnknown
		}
	} else {
		err = ErrExecution
	}
	if err != nil || !result.OutcomeKnown {
		item.binding.State = "lost"
		err = ErrOutcomeUnknown
	}
	if result.Truncated || len(result.Stdout) > 16*1024 || len(result.Stderr) > 4096 {
		err = ErrExecution
	}
	item.binding.Revision++
	saveCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if saveErr := s.saveSession(saveCtx, item); saveErr != nil {
		item.binding.State = "lost"
		return execution.Result{}, saveErr
	}
	auditAction := "execution.facts.completed"
	if err != nil || result.ExitCode != 0 {
		auditAction = "execution.facts.failed"
	}
	if auditErr := s.audit.Audit(saveCtx, actor.Username, auditAction, fmt.Sprint(probe), string(detail)); auditErr != nil {
		return execution.Result{}, auditErr
	}
	return result, err
}
