package aichat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
)

type revokeBeforeDelivery struct {
	toolRegistry
	revoke func(aitools.Outcome)
}

func (registry revokeBeforeDelivery) Execute(ctx context.Context, actor *auth.User, call aitools.Call) (aitools.Outcome, error) {
	result, err := registry.toolRegistry.Execute(ctx, actor, call)
	if err == nil {
		registry.revoke(result)
	}
	return result, err
}

func TestRevocationBeforeToolDeliveryWithholdsOnlyNewResult(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	f.service.tools = revokeBeforeDelivery{f.service.tools, func(result aitools.Outcome) {
		if !strings.Contains(string(result.Data), "background-test-host") {
			t.Fatal("fixture did not read the originally authorized host")
		}
		if _, err := f.db.Exec("DELETE FROM host_grants WHERE host_id=$1 AND user_id=$2", f.host, f.actor.ID); err != nil {
			t.Fatal(err)
		}
	}}
	run, err := f.service.Start(ctx, f.actor, f.token, f.conversation, "List assets")
	if err != nil {
		t.Fatal(err)
	}
	var eventResult string
	result, err := run.executeTool(aitools.Call{ID: "list", Name: "asset_list", Arguments: json.RawMessage(`{}`)}, func(event Event) error {
		if event.Tool != nil && event.Tool.Status == "failed" {
			eventResult = string(event.Tool.Result)
		}
		return nil
	})
	if err != nil || !result.Failed || result.Stop || !strings.Contains(string(result.Data), "result_access_revoked") || strings.Contains(string(result.Data), "background-test-host") || eventResult != string(result.Data) {
		t.Fatalf("post-read revocation did not withhold new result: %s %v", result.Data, err)
	}
	finishConsumptionUserTurn(t, f, run)
	history, err := f.service.Turns(ctx, f.actor, f.conversation)
	if err != nil || len(history) != 1 || len(history[0].Tools) != 1 || string(history[0].Tools[0].Result) != eventResult {
		t.Fatal("history did not retain the bounded tool error", err)
	}
}
