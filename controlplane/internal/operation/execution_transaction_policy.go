package operation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// The summary covers the original transaction, including risk outside the
// reviewer's bounded text window. Incomplete material can never auto-commit.
type ReviewTransactionSummary struct {
	Epoch                   idgen.ID `json:"epoch"`
	Calls                   int      `json:"calls"`
	Complete                bool     `json:"complete"`
	Risk                    string   `json:"risk"`
	Fingerprint             string   `json:"fingerprint"`
	RequiresHuman           bool     `json:"requires_human,omitempty"`
	UnavailableCapabilities []string `json:"unavailable_capabilities,omitempty"`
}

func ordinaryExecutionRisk(mode Mode) Risk {
	switch mode {
	case RequestApproval:
		return Risk{Approval: true, Level: "medium", Code: "approval_required"}
	case ApproveForMe:
		return Risk{Approval: true, Review: true, Level: "medium", Code: "approval_required"}
	default:
		return Risk{Level: "medium"}
	}
}

func transactionLifecycleRisk(mode Mode, action, state string, summary *ReviewTransactionSummary) Risk {
	if state != "transaction" && state != "failed" {
		if action == "close_execution_session" {
			return Risk{}
		}
		return Risk{Denied: true, Code: "transaction_not_active"}
	}
	if action == "commit_transaction" && state == "failed" {
		return Risk{Denied: true, Code: "transaction_failed"}
	}
	if mode == FullAccess {
		return Risk{}
	}
	if summary == nil || !summary.Complete {
		return Risk{Approval: true, Mandatory: true, Review: true, Level: "unknown", Code: "transaction_history_incomplete"}
	}
	if action == "commit_transaction" {
		if summary.Risk == "high" {
			return Risk{Approval: true, Mandatory: true, Review: true, Level: "high", Code: "transaction_high_risk"}
		}
	}
	if summary.RequiresHuman {
		return Risk{Approval: true, Mandatory: true, Review: true, Level: "unknown", Code: "transaction_capability_unavailable"}
	}
	if summary.Risk == "unknown" {
		return Risk{Approval: true, Review: mode != RequestApproval, Level: "unknown", Code: "transaction_risk_unknown"}
	}
	// Discarding known pending work is assessed independently from committing
	// it. A previously approved destructive statement does not make rollback high.
	return ordinaryExecutionRisk(mode)
}

func (s *ExecutionService) transactionSummary(ctx context.Context, actor *auth.User, conversation, session idgen.ID) (*ReviewTransactionSummary, error) {
	var epoch idgen.ID
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(max(id),0) FROM execution_operations
WHERE user_id=$1 AND conversation_id=$2 AND execution_session_id=$3
AND action='begin_transaction' AND status='completed'`, actor.ID, conversation, session).Scan(&epoch); err != nil {
		return nil, err
	}
	summary := &ReviewTransactionSummary{Epoch: epoch, Complete: epoch != 0, Risk: "low"}
	rows, err := s.db.QueryContext(ctx, `SELECT o.id,o.request_sha256,o.encrypted_request,o.status,COALESCE(r.status,''),COALESCE(r.risk,'')
FROM execution_operations o LEFT JOIN execution_reviews r ON r.operation_id=o.id
WHERE o.user_id=$1 AND o.conversation_id=$2 AND o.execution_session_id=$3 AND o.id>=$4
AND o.status IN ('completed','failed','unknown','running') ORDER BY o.id`, actor.ID, conversation, session, epoch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hash := sha256.New()
	size := 0
	capabilities := map[string]bool{}
	for rows.Next() {
		var operation idgen.ID
		var digest, status, reviewStatus, reviewRisk string
		var ciphertext []byte
		if err := rows.Scan(&operation, &digest, &ciphertext, &status, &reviewStatus, &reviewRisk); err != nil {
			return nil, err
		}
		fmt.Fprintf(hash, "%d:%s:%s:%s:%s\n", operation, digest, status, reviewStatus, reviewRisk)
		plain, err := s.vault.Open(operationAAD(operation), ciphertext)
		if err != nil {
			return nil, err
		}
		var sealed sealedExecution
		err = json.Unmarshal(plain, &sealed)
		clear(plain)
		if err != nil {
			return nil, err
		}
		if sealed.Action != "execute_sql" {
			continue
		}
		summary.Calls++
		if reviewStatus == "ask" || reviewStatus == "approved" {
			if reviewRisk == "high" || summary.Risk != "high" && reviewRisk == "unknown" {
				summary.Risk = reviewRisk
			}
		}
		size += len(sealed.Request.SQL)
		if summary.Calls > 15 || size > 24*1024 || status == "unknown" || status == "running" {
			summary.Complete = false
		}
		if sealed.PolicyRisk == nil {
			summary.RequiresHuman = true
			if summary.Risk != "high" {
				summary.Risk = "unknown"
			}
			continue
		}
		level := sealed.PolicyRisk.Level
		if sealed.PolicyRisk.Mandatory && level == "unknown" {
			summary.RequiresHuman = true
			if !capabilities[sealed.PolicyRisk.Code] && len(summary.UnavailableCapabilities) < 16 {
				capabilities[sealed.PolicyRisk.Code] = true
				summary.UnavailableCapabilities = append(summary.UnavailableCapabilities, sealed.PolicyRisk.Code)
			}
		}
		if level == "high" || summary.Risk != "high" && (level == "unknown" || level == "") {
			summary.Risk = level
			if level == "" {
				summary.Risk = "unknown"
			}
		} else if summary.Risk == "low" && level == "medium" {
			summary.Risk = "medium"
		}
	}
	summary.Fingerprint = hex.EncodeToString(hash.Sum(nil))
	return summary, rows.Err()
}
