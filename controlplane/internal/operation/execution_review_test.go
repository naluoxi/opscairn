package operation

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFailedReviewRetainsOnlyAccounting(t *testing.T) {
	usage := json.RawMessage(`{"input_tokens":12,"output_tokens":2048,"reported":true}`)
	result := failedReviewResult(ReviewResult{
		Decision: "approve", Risk: "low", Explanation: "unaccepted partial text",
		Recommendation: "execute", Uncertainties: "partial", Usage: usage,
	}, "review_output_limit")
	if result.Decision != "ask" || result.Risk != "unknown" || result.ErrorCode != "review_output_limit" ||
		result.Explanation != "" || result.Recommendation != "" || result.Uncertainties != "" || string(result.Usage) != string(usage) {
		t.Fatalf("failed review retained a verdict or lost accounting: %#v", result)
	}
	for _, invalid := range []json.RawMessage{[]byte("partial"), []byte(`{"x":"` + strings.Repeat("x", 4096) + `"}`)} {
		if failedReviewResult(ReviewResult{Usage: invalid}, "review_request_failed").Usage != nil {
			t.Fatal("invalid or oversized accounting was persisted")
		}
	}
}

func TestSafeReviewInputRejectsSensitiveCurrentAndTransactionCalls(t *testing.T) {
	for _, item := range []struct {
		name  string
		input ReviewInput
	}{
		{
			name:  "password column",
			input: ReviewInput{Request: ExecutionRequest{SQL: "INSERT INTO accounts(password) VALUES ('fixture-value')"}},
		},
		{
			name:  "quoted token column",
			input: ReviewInput{Request: ExecutionRequest{SQL: `INSERT INTO accounts("access_token") VALUES ('fixture-value')`}},
		},
		{
			name:  "sensitive column suffix",
			input: ReviewInput{Request: ExecutionRequest{SQL: "UPDATE accounts SET database_password='fixture-value' WHERE id=1"}},
		},
		{
			name: "earlier transaction call",
			input: ReviewInput{
				Action:           "commit_transaction",
				TransactionState: "transaction",
				TransactionCalls: []ReviewCall{{
					Action:  "execute_sql",
					Request: ExecutionRequest{SQL: "INSERT INTO accounts(token) VALUES ('fixture-value')"},
				}},
			},
		},
		{
			name:  "direct user text",
			input: ReviewInput{UserRequest: "Save API_KEY=fixture-value in the account"},
		},
		{
			name: "earlier conversation message",
			input: ReviewInput{ConversationContext: []ReviewContextMessage{{
				Role: "user", Source: "authenticated_user", Content: "API_KEY=fixture-value",
			}}},
		},
		{
			name:  "private key block",
			input: ReviewInput{UserRequest: "-----BEGIN PRIVATE KEY-----\nfixture-value\n-----END PRIVATE KEY-----"},
		},
	} {
		t.Run(item.name, func(t *testing.T) {
			if safeReviewInput(item.input) {
				t.Fatal("sensitive input was eligible for external review")
			}
		})
	}
}

func TestSafeReviewInputRejectsEmbeddedURLCredentials(t *testing.T) {
	for _, address := range []string{
		"postgresql://fixture-user:fixture-value@example.test:5432/app",
		"https://fixture-user:fixture%3Avalue@example.test/api?next=https://other.test",
		"https://first.test/path then https://fixture-user:fixture-value@second.test/api",
	} {
		for _, input := range []ReviewInput{
			{UserRequest: "Use " + address},
			{Request: ExecutionRequest{SQL: "UPDATE endpoints SET address='" + address + "' WHERE id=1"}},
			{Action: "commit_transaction", TransactionCalls: []ReviewCall{{Request: ExecutionRequest{Command: "curl '" + address + "'"}}}},
		} {
			if safeReviewInput(input) {
				t.Errorf("URL credentials were eligible for external review: %q", address)
			}
		}
	}
	if !safeReviewInput(ReviewInput{Request: ExecutionRequest{SQL: "UPDATE endpoints SET address='https://example.test/api' WHERE id=1"}}) {
		t.Fatal("ordinary URL without credentials was rejected")
	}
}

func TestSafeReviewInputUsesEncodedByteLimit(t *testing.T) {
	input := ReviewInput{
		Action:  "execute_sql",
		Target:  "reports",
		Request: ExecutionRequest{SQL: "UPDATE reports SET state='ready' WHERE id=1"},
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	input.UserRequest = strings.Repeat("x", 32*1024-len(encoded))
	encoded, err = json.Marshal(input)
	if err != nil || len(encoded) != 32*1024 {
		t.Fatal("invalid exact-limit fixture", len(encoded), err)
	}
	if !safeReviewInput(input) {
		t.Fatal("ordinary input at the encoded byte limit was rejected")
	}
	input.UserRequest += "x"
	if safeReviewInput(input) {
		t.Fatal("input above the encoded byte limit was accepted")
	}
	input.UserRequest = strings.Repeat("界", 11*1024)
	if safeReviewInput(input) {
		t.Fatal("byte limit was treated as a character limit")
	}
}

func TestIndependentReviewEligibilityPreservesPolicyFloor(t *testing.T) {
	for _, item := range []struct {
		name string
		mode Mode
		risk Risk
		want bool
	}{
		{"ordinary review", ApproveForMe, Risk{Approval: true}, true},
		{"explicit request mode", RequestApproval, Risk{Approval: true}, false},
		{"full access mode", FullAccess, Risk{Approval: true}, false},
		{"full unknown review", FullAccess, Risk{Approval: true, Review: true}, false},
		{"request high advice", RequestApproval, Risk{Approval: true, Mandatory: true, Review: true}, true},
		{"help high advice", ApproveForMe, Risk{Approval: true, Mandatory: true, Review: true}, true},
		{"full high advice", FullAccess, Risk{Approval: true, Mandatory: true, Review: true}, false},
		{"already allowed", ApproveForMe, Risk{}, false},
		{"mandatory manual approval", ApproveForMe, Risk{Approval: true, Mandatory: true}, false},
		{"policy denial", ApproveForMe, Risk{Approval: true, Denied: true}, false},
		{"mandatory policy denial", ApproveForMe, Risk{Approval: true, Mandatory: true, Denied: true}, false},
		{"invalid mode", Mode("invalid"), Risk{Approval: true}, false},
	} {
		t.Run(item.name, func(t *testing.T) {
			if got := reviewEligible(item.mode, item.risk); got != item.want {
				t.Fatalf("eligible=%v, want %v", got, item.want)
			}
		})
	}
	approved := ReviewResult{Decision: "approve", Risk: "low"}
	for _, mode := range []Mode{RequestApproval, ApproveForMe, FullAccess} {
		for _, item := range []struct {
			action  string
			request ExecutionRequest
			binding executionBinding
		}{
			{"execute_shell", ExecutionRequest{Command: "rm -rf /"}, executionBinding{}},
			{"execute_sql", ExecutionRequest{SQL: "DELETE FROM items WHERE true"}, executionBinding{}},
			{"execute_sql", ExecutionRequest{SQL: "SELECT * FROM effect_view"}, executionBinding{TransactionState: "transaction"}},
		} {
			risk := executionRisk(mode, item.action, item.request, item.binding)
			if reviewEligible(mode, risk) && !risk.Mandatory && reviewApproved(approved) {
				t.Errorf("model approval could override %s policy in mode %s", item.action, mode)
			}
		}
	}
}

func TestIndependentReviewApprovesOnlyExplicitBoundedVerdicts(t *testing.T) {
	for _, item := range []struct {
		decision, risk string
		want           bool
	}{
		{"approve", "low", true},
		{"approve", "medium", true},
		{"approve", "high", false},
		{"approve", "unknown", false},
		{"approve", "", false},
		{"ask", "low", false},
		{"ask", "medium", false},
		{"deny", "low", false},
		{"", "low", false},
		{"Approve", "low", false},
	} {
		if got := reviewApproved(ReviewResult{Decision: item.decision, Risk: item.risk}); got != item.want {
			t.Errorf("decision=%q risk=%q approved=%v, want %v", item.decision, item.risk, got, item.want)
		}
	}
}
