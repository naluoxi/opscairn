package auth

import (
	"encoding/json"
	"testing"
)

func TestAuditDetailContract(t *testing.T) {
	value, err := encodeAuditDetail(AuditDetail{Outcome: "succeeded", ActorType: "user", CredentialID: 42, PreviousCredentialID: 41, ChangeKind: "credential_replaced", ChangedFields: []string{"credential"}})
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if json.Unmarshal(value, &object) != nil || object["version"] != float64(1) || object["credential_id"] != "42" || object["outcome"] != "succeeded" {
		t.Fatalf("invalid serialized contract: %s", value)
	}
	for _, detail := range []AuditDetail{
		{ResourceType: "arbitrary_resource"}, {ResourceName: string(make([]byte, 257))},
		{Outcome: "whatever"}, {ReasonCode: "unbounded_driver_error"}, {ActorType: "guessed"},
		{AuthenticationType: "password-content"}, {CredentialID: -1}, {ChangeKind: "arbitrary text"},
		{TransactionOutcome: "possibly_committed"}, {UpdatedRows: "1e9"}, {ChangedFields: []string{"secret value"}},
	} {
		if detail.Outcome == "" {
			detail.Outcome = "succeeded"
		}
		if _, err := encodeAuditDetail(detail); err == nil {
			t.Errorf("invalid detail accepted: %+v", detail)
		}
	}
	for _, outcome := range []string{"commit_acknowledged", "rollback_acknowledged"} {
		encoded, err := encodeAuditDetail(AuditDetail{Outcome: "succeeded", TransactionOutcome: outcome})
		var detail map[string]any
		if err != nil || json.Unmarshal(encoded, &detail) != nil || detail["transaction_outcome"] != outcome {
			t.Fatal("native transaction acknowledgment lost its distinct audit meaning")
		}
	}
}

func TestAuditRequiresExplicitOutcome(t *testing.T) {
	if _, err := encodeAuditDetail(AuditDetail{Context: "status=completed"}); err != ErrAuditInvalid {
		t.Fatalf("missing outcome accepted: %v", err)
	}
	for _, tc := range []struct{ status, outcome, change string }{
		{"completed", "succeeded", ""},
		{"failed", "failed", ""},
		{"interrupted", "failed", ""},
		{"unknown", "unknown", ""},
		{"cancelled", "unknown", "cancelled"},
		{"future", "unknown", ""},
	} {
		detail := CompletionAudit(22, tc.status, "opaque")
		if _, err := encodeAuditDetail(detail); err != nil || detail.Outcome != tc.outcome || detail.ChangeKind != tc.change ||
			detail.ActorType != "user" || detail.ActorID != 22 || detail.Context != "opaque" {
			t.Errorf("status %q: %+v, %v", tc.status, detail, err)
		}
	}
}
