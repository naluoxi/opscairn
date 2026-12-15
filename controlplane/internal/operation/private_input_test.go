package operation

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/proto/execution"
)

func TestPrivateInputBindingExpiryAndRevocation(t *testing.T) {
	f := newExecutionProgressFixture(t)
	ctx := t.Context()
	if _, err := f.db.Exec(`INSERT INTO agents(id,host_id,credential_hash) VALUES('offline-progress-agent',7,'fixture');
 UPDATE ai_conversations SET tool_version=12;
 UPDATE ai_tool_calls SET name='asset_request_private_input' WHERE id=31`); err != nil {
		t.Fatal(err)
	}
	login := secrets.Hash(f.token)
	spec := PrivateInputSpec{HostID: 7, Kind: "token", Purpose: "fixture task"}
	b := f.job.binding
	pending, err := f.service.persistInput(ctx, f.actor, login, 8, 31, b.AgentID, PrivateInputView{PrivateInputSpec: spec}, nil)
	if err != nil {
		t.Fatal(err)
	}
	fields := execution.PrivateInput{Token: "fixture-sensitive-sentinel"}
	var agent string
	if err := f.service.inputStatus(ctx, &pending, &agent); err != nil || pending.Ready || agent != b.AgentID {
		t.Fatal("pending form lost its Agent binding", err)
	}
	pending.Ready = true
	view, err := f.service.persistInput(ctx, f.actor, login, 8, 0, b.AgentID, pending, &fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.inputStatus(ctx, &pending, &agent); err != nil || !pending.Ready || agent != b.AgentID {
		t.Fatal("submitted form lost its Agent binding", err)
	}
	if remaining := time.Until(view.ExpiresAt); remaining < 29*time.Minute || remaining > 31*time.Minute {
		t.Fatal("invalid lease")
	}
	if _, err = f.service.persistInput(ctx, f.actor, login, 8, 0, b.AgentID, pending, &fields); err == nil {
		t.Fatal("replayed submission")
	}
	items, err := f.service.PrivateInputs(ctx, f.actor, f.token, 8)
	if err != nil || len(items) != 1 || !items[0].Ready {
		t.Fatal("missing metadata", err)
	}
	data, _ := json.Marshal(items)
	var stored []byte
	if err = f.db.QueryRow("SELECT encrypted_input FROM ai_private_inputs WHERE id=$1", view.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte(fields.Token)) || bytes.Contains(data, []byte(fields.Token)) {
		t.Fatal("plaintext retained")
	}
	req := ExecutionRequest{PrivateOutput: true, InputRef: view.ID, InputPurpose: spec.Purpose}
	for range 2 {
		plain, err := f.service.boundInput(ctx, f.actor.ID, login, 8, req, b, true)
		if err != nil || !bytes.Contains(plain, []byte(fields.Token)) {
			t.Fatal("reuse failed", err)
		}
		clear(plain)
	}
	if _, err = f.service.boundInput(ctx, f.actor.ID+1, login, 8, req, b, true); err == nil {
		t.Fatal("other user accepted")
	}
	if _, err = f.service.boundInput(ctx, f.actor.ID, login, 9, req, b, true); err == nil {
		t.Fatal("other conversation accepted")
	}
	if _, err = f.service.boundInput(ctx, f.actor.ID, "other", 8, req, b, true); err == nil {
		t.Fatal("other login accepted")
	}
	altered := req
	altered.InputPurpose = "different task"
	if _, err = f.service.boundInput(ctx, f.actor.ID, login, 8, altered, b, true); err == nil {
		t.Fatal("purpose change accepted")
	}
	other := b
	other.AgentID = "other"
	if _, err = f.service.boundInput(ctx, f.actor.ID, login, 8, req, other, true); err == nil {
		t.Fatal("other agent accepted")
	}
	if _, err = f.service.resolveInput(ctx, f.actor, f.token, 8, req, b, true); err == nil {
		t.Fatal("offline Agent accepted")
	}
	if _, err = f.db.Exec("UPDATE ai_private_inputs SET expires_at=now()"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.service.boundInput(ctx, f.actor.ID, login, 8, req, b, true); err == nil {
		t.Fatal("expired reference accepted")
	}
	fresh, err := f.service.persistInput(ctx, f.actor, login, 8, 0, b.AgentID, PrivateInputView{PrivateInputSpec: spec, Ready: true}, &fields)
	if err != nil || fresh.ID == view.ID {
		t.Fatal("reference reused", err)
	}
	if err = f.service.RevokePrivateInput(ctx, f.actor, f.token, 8, fresh.ID); err != nil {
		t.Fatal(err)
	}
	req.InputRef = fresh.ID
	if _, err = f.service.boundInput(ctx, f.actor.ID, login, 8, req, b, true); err == nil {
		t.Fatal("revoked reference accepted")
	}
}

func TestPrivateInputJobNeverCreatesDownload(t *testing.T) {
	f := newExecutionProgressFixture(t)
	f.job.request = ExecutionRequest{PrivateOutput: true, InputRef: 123, InputPurpose: "test"}
	if strings.Contains(string(f.job.snapshot().Result), "credential_artifact") {
		t.Fatal("input displayed as generated output")
	}
	data, err := f.service.privateJobStoredPayload(f.job, []byte("{}"), []byte("fixture-fd3"))
	if err != nil || string(data) != "{}" {
		t.Fatal("input job retained FD3")
	}
}
