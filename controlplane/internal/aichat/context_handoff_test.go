package aichat

import (
	"errors"
	"strings"
	"testing"
)

func TestDecodeContextHandoff(t *testing.T) {
	const raw = `{"pending":["核实原执行状态"],"progress":[],"exact_values":["编号 001-A","路径 /srv/a b，阈值 １２ ms"],"decisions":["改为北区"]}`
	const want = "Decisions\n- 改为北区\nExact values\n- 编号 001-A\n- 路径 /srv/a b，阈值 １２ ms\nPending\n- 核实原执行状态"
	for _, text := range []string{raw, " ```json\n" + raw + "\n```\n", "```JSON\r\n" + raw + "\r\n```", "```\n" + raw + "\n```"} {
		got, err := decodeContextHandoff(text)
		if err != nil || got != want {
			t.Fatalf("handoff changed evidence or assignment to sections: %q %v", got, err)
		}
	}
	for _, text := range []string{
		"", "已确认，切换到北区。", "{}", "null", "[]", raw + " previous acknowledgement", raw + raw,
		"```json\n" + raw, "```json\n" + raw + "\n```\nsecond answer",
		`{"decisions":[],"exact_values":[],"progress":[],"pending":[]}`,
		`{"decisions":["x"],"exact_values":[],"progress":[]}`,
		`{"decisions":["x"],"exact_values":[],"progress":[],"pending":[],"extra":[]}`,
		`{"decisions":["x"],"exact_values":[],"progress":[],"pending":null}`,
		`{"decisions":["x"],"exact_values":[null],"progress":[],"pending":[]}`,
		`{"decisions":[" "],"exact_values":[],"progress":[],"pending":[]}`,
		`{"decisions":["x"],"decisions":["y"],"exact_values":[],"progress":[],"pending":[]}`,
		`{"decisions":["x"],"exact_values":[],"progress":[3],"pending":[]}`,
	} {
		got, err := decodeContextHandoff(text)
		if got != "" || !errors.Is(err, ErrIncomplete) {
			t.Fatalf("invalid handoff accepted: %q", text)
		}
	}
}

func TestHandoffFormatRepair(t *testing.T) {
	const acknowledgement = "已确认，切换到北区。"
	for _, test := range []struct {
		name         string
		repaired     string
		wantAccepted bool
	}{
		{"second acknowledgement", acknowledgement, false},
		{"valid corrected handoff", fixtureHandoff("北区已确认，编号 001-A"), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newBackgroundFixture(t)
			if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=0; UPDATE ai_models SET max_context_tokens=4000"); err != nil {
				t.Fatal(err)
			}
			previous := f.service.ids.NewID()
			if _, err := f.db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,output,status)
VALUES($1,$2,$3,$4,$5,'interrupted')`, previous, f.conversation, f.actor.ID, strings.Repeat("A previous observation. ", 400), acknowledgement); err != nil {
				t.Fatal(err)
			}
			_, done, summary := startMessageRun(t, f)
			if !strings.Contains(string(summary.body), contextCompactionPrompt) {
				t.Fatal("expected a summary request")
			}
			summary.reply <- fixtureCompletedResponse(acknowledgement)
			repair := f.next(t)
			body := string(repair.body)
			if !strings.Contains(body, contextCompactionPrompt) || !strings.Contains(body, "A previous observation.") || strings.Contains(body, `"tools":`) {
				t.Fatal("format repair lost the original evidence or offered tools")
			}
			repair.reply <- fixtureCompletedResponse(test.repaired)
			wantCheckpoints := 0
			if test.wantAccepted {
				continued := f.next(t)
				if body := string(continued.body); !strings.Contains(body, "001-A") || strings.Contains(body, contextCompactionPrompt) {
					t.Fatal("ordinary request did not use the corrected handoff")
				}
				close(continued.release)
				wantCheckpoints = 1
			}
			turn := messageTurn(t, done)
			if test.wantAccepted {
				if turn.Status != "completed" || !turn.Usage.Compacted || turn.Usage.ModelRequests != 3 || f.calls.Load() != 3 {
					t.Fatal("format repair did not account for exactly one continuation", turn.Status, turn.Usage, f.calls.Load())
				}
			} else if turn.Status != "failed" || turn.Error != ErrIncomplete.Error() || turn.Usage.Compacted || turn.Usage.ModelRequests != 2 || f.calls.Load() != 2 {
				t.Fatal("malformed handoff replaced history or triggered another request", turn.Status, turn.Usage, f.calls.Load())
			}
			var checkpointCount int
			if err := f.db.QueryRow("SELECT count(*) FROM ai_context_checkpoints WHERE conversation_id=$1", f.conversation).Scan(&checkpointCount); err != nil || checkpointCount != wantCheckpoints {
				t.Fatal("checkpoint count did not match validated handoffs", checkpointCount, err)
			}
		})
	}
}
