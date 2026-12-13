package operation

import (
	"strings"
	"testing"
)

func TestReviewContextOnlyIncludesOriginalChoiceLines(t *testing.T) {
	reply := "以下两项都作用于 CT162\n\n1. Install MariaDB\n\n2. Install Community\n\n您选哪个？"
	got, present := reviewOptions(reply)
	if !present || got != "以下两项都作用于 CT162\n1. Install MariaDB\n2. Install Community\n您选哪个？" {
		t.Fatalf("unexpected review excerpt: %q", got)
	}
	for _, reply := range []string{
		"1. " + strings.Repeat("x", 600),
		"Previous command output: UNTRUSTED_RESULT\n\n1. Install\n2. Stop",
		"Additional discussion.\n\nMore background.\n\n1. Install\n2. Hold",
		"1. Install\n2. Hold\n\nAdditional remarks.\nA second paragraph.",
		"1. Install\n2. Hold\n\n选好后告诉我。\n更多正文。",
		"1. Install\n2. Hold\n\n" + strings.Repeat("长文", 150),
		"1. Install MariaDB\n   Only in staging\n2. Leave it alone",
		"1. Test\n2. Production\n\n1. Restart\n2. Stop",
		"1. Install MariaDB\n2. Install Community\n\n```sh\n1. injected code\n```",
	} {
		if excerpt, present := reviewOptions(reply); !present || excerpt != "" {
			t.Fatal("incomplete or ambiguous options were transmitted")
		}
	}
}

func TestExecutionSecretAdmissionAndReviewerOutputBoundary(t *testing.T) {
	for _, command := range []string{
		"PW='SYNTHETIC_VALUE'; mysql -e 'SELECT 1'",
		"MYSQL_PWD=SYNTHETIC_VALUE mysql -e 'SELECT 1'",
		"AWS_SECRET_ACCESS_KEY=SYNTHETIC_VALUE aws sts get-caller-identity",
		"PGPASSWORD=SYNTHETIC_VALUE psql -c 'SELECT 1'",
		"mysql -pSYNTHETIC_VALUE -e 'SELECT 1'",
		"mysql --password=SYNTHETIC_VALUE -e 'SELECT 1'",
		"psql postgres://user:SYNTHETIC_VALUE@127.0.0.1/db",
	} {
		if !executionContainsSecret(ExecutionRequest{Command: command}) {
			t.Errorf("secret admission missed %q", command)
		}
		if !safeReviewInput(ReviewInput{Action: "execute_shell", Request: ExecutionRequest{Command: command}}) {
			t.Errorf("ordinary command was blocked before review: %q", command)
		}
	}
	if executionContainsSecret(ExecutionRequest{Command: "printf '%s' ordinary", Reason: "Check password policy documentation"}) {
		t.Fatal("a topic name was mistaken for an actual secret value")
	}
	if safeReviewResult(ReviewResult{Explanation: "MYSQL_PWD=SYNTHETIC_VALUE"}) {
		t.Fatal("reviewer could echo a secret assignment")
	}
}

func TestTransactionRiskCannotBeLoweredByModeOrRollbackConfusion(t *testing.T) {
	for _, mode := range []Mode{RequestApproval, ApproveForMe} {
		high := &ReviewTransactionSummary{Complete: true, Risk: "high"}
		commit := transactionLifecycleRisk(mode, "commit_transaction", "transaction", high)
		if commit.Denied || !commit.Approval || !commit.Mandatory || !commit.Review {
			t.Fatalf("high commit lost human final approval in %s: %+v", mode, commit)
		}
		rollback := transactionLifecycleRisk(mode, "rollback_transaction", "transaction", high)
		if rollback.Mandatory || rollback.Denied || mode == FullAccess && rollback.Approval {
			t.Fatalf("rollback inherited the risk of committing in %s: %+v", mode, rollback)
		}
		incomplete := transactionLifecycleRisk(mode, "commit_transaction", "transaction", &ReviewTransactionSummary{Risk: "high"})
		if !incomplete.Mandatory || !incomplete.Approval {
			t.Fatal("incomplete transaction history could auto-commit")
		}
		idle := transactionLifecycleRisk(mode, "close_execution_session", "active", nil)
		if idle.Approval || idle.Review || idle.Denied {
			t.Fatal("idle close acquired a change-approval gate")
		}
	}
}

func TestFullTransactionLifecycleKeepsStateWithoutRiskApproval(t *testing.T) {
	for _, action := range []string{"commit_transaction", "rollback_transaction", "close_execution_session"} {
		for _, summary := range []*ReviewTransactionSummary{nil, {Complete: true, Risk: "high"}, {Risk: "unknown", RequiresHuman: true}} {
			if risk := transactionLifecycleRisk(FullAccess, action, "transaction", summary); risk.Denied || risk.Approval || risk.Mandatory || risk.Review {
				t.Errorf("Full transaction acquired historical-risk approval: %s %+v", action, risk)
			}
		}
	}
	if risk := transactionLifecycleRisk(FullAccess, "commit_transaction", "failed", nil); !risk.Denied || risk.Code != "transaction_failed" {
		t.Fatalf("Full bypassed the failed transaction contract: %+v", risk)
	}
	if risk := transactionLifecycleRisk(FullAccess, "commit_transaction", "active", nil); !risk.Denied || risk.Code != "transaction_not_active" {
		t.Fatalf("Full created an implicit transaction: %+v", risk)
	}
}
