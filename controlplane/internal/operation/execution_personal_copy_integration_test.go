package operation_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
	"io"
	"path"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

type observedPersonalCopy struct {
	count   atomic.Int32
	order   fileaccess.PersonalCopy
	unknown bool
	entries map[string]personalspace.Entry
}

func (*observedPersonalCopy) ListCopyDirectory(context.Context, *auth.User, string, fileaccess.Target, fileaccess.CopyDirectory) (json.RawMessage, error) {
	return nil, nil
}
func (c *observedPersonalCopy) PersonalDirectory(_ context.Context, _ *auth.User, dir string) ([]personalspace.Entry, error) {
	var out []personalspace.Entry
	for key, e := range c.entries {
		if path.Dir(key) == dir {
			e.Name = path.Base(key)
			out = append(out, e)
		}
	}
	return out, nil
}
func (c *observedPersonalCopy) OpenPersonalVersion(_ context.Context, _ *auth.User, name, version string) (io.ReadCloser, personalspace.Entry, error) {
	e, ok := c.entries[name]
	if !ok || e.Version != version {
		return nil, e, errors.New("not granted")
	}
	return io.NopCloser(strings.NewReader("fixture")), e, nil
}
func (*observedPersonalCopy) AuthorizePersonalFile(context.Context, *auth.User) error { return nil }
func (c *observedPersonalCopy) CopyPersonalFile(_ context.Context, _ *auth.User, _ string, _ idgen.ID, target fileaccess.Target, order fileaccess.PersonalCopy, snapshot *fileaccess.PersonalSnapshot) (fileaccess.CopyReceipt, error) {
	c.count.Add(1)
	if target.Agent != order.Agent || target.Host == 0 {
		return fileaccess.CopyReceipt{}, errors.New("incorrect target")
	}
	if order.Direction == fileaccess.AssetToSpace {
		if _, exists := c.entries[order.SpacePath]; exists {
			return fileaccess.CopyReceipt{Code: "destination_exists", Message: "同名文件"}, fileaccess.ErrNameExists
		}
		c.entries[order.SpacePath] = personalspace.Entry{Version: "imported", OriginHost: target.Host, Size: 7}
		return fileaccess.CopyReceipt{Bytes: 7, PublishedVersion: "imported"}, nil
	}
	if snapshot == nil || snapshot.Version != c.entries[order.SpacePath].Version {
		return fileaccess.CopyReceipt{Code: "changed", Message: "文件已变化"}, fileaccess.ErrChanged
	}
	c.order = order
	if c.unknown {
		return fileaccess.CopyReceipt{Unknown: true, Code: "outcome_unknown", Message: "未确认"}, fileaccess.ErrUnconfirmed
	}
	return fileaccess.CopyReceipt{Bytes: 17}, nil
}

func TestPersonalCopyOnlyConsumesInteractiveOrderOnce(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	copier := &observedPersonalCopy{entries: map[string]personalspace.Entry{
		"/source.dat": {Version: "selected", OriginHost: 1234, Size: 7},
		"/mine.txt":   {Version: "mine", Size: 7},
	}}
	f.execution.WithPersonalFileCopy(copier)
	host := f.ids.NewID()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := f.db.Exec(statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO hosts(id,name) VALUES($1,'copy-host')", host)
	exec("INSERT INTO agents(id,host_id,credential_hash) VALUES('test-agent',$1,'fixture')", host)
	exec("INSERT INTO host_grants(user_id,host_id,agent_terminal) VALUES($1,$2,true)", f.actor.ID, host)
	exec("UPDATE ai_conversations SET tool_version=$1 WHERE id=$2", operation.PersonalCopyToolVersion, f.conversation)
	task := "请把个人空间今天的日报放到测试机上"
	order := `{"direction":"space_to_asset","space_path":"/source.dat","asset_path":"/tmp/target.dat","agent_id":"test-agent"}`
	newTurn := func(input, source string) {
		exec("UPDATE ai_turns SET status='completed' WHERE id=$1", f.turn)
		f.turn = f.ids.NewID()
		exec("INSERT INTO ai_turns(id,conversation_id,user_id,input,source,status) VALUES($1,$2,$3,$4,$5,'running')", f.turn, f.conversation, f.actor.ID, input, source)
	}
	newTool := func(name, args string) idgen.ID {
		t.Helper()
		id := f.ids.NewID()
		exec("INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments) VALUES($1,$2,$3,$5,'running',$4)", id, f.turn, fmt.Sprint(id), f.vault.Seal(fmt.Sprintf("ai-tool-args:%d", id), []byte(args)), name)
		return id
	}
	newCall := func(args string) idgen.ID { return newTool("personal_copy_file", args) }
	call := func(args string, emit func(operation.ApprovalView) error) (operation.ExecutionOutcome, error) {
		t.Helper()
		return f.execution.Execute(ctx, f.actor, f.token, f.conversation, newCall(args), "personal_copy_file", json.RawMessage(args), emit)
	}
	runTool := func(name, args string, emit func(operation.ApprovalView) error) (operation.ExecutionOutcome, error) {
		return f.execution.Execute(ctx, f.actor, f.token, f.conversation, newTool(name, args), name, json.RawMessage(args), emit)
	}
	picker := func(allow bool, items []operation.PersonalSelection) error {
		_, err := runTool("personal_request_access", "{}", func(v operation.ApprovalView) error {
			if err := f.execution.DecidePersonalAccess(ctx, f.actor, f.token, f.conversation, v.ToolID, allow, items); err != nil {
				return err
			}
			if err := f.execution.DecidePersonalAccess(ctx, f.actor, f.token, f.conversation, v.ToolID, allow, items); err == nil {
				return errors.New("picker reused")
			}
			return nil
		})
		return err
	}
	list := func(dir string) string {
		out, err := runTool("personal_copy_list", fmt.Sprintf(`{"scope":"personal","path":%q}`, dir), nil)
		if err != nil {
			t.Fatal(err)
		}
		return string(out.Data)
	}
	noPrompt := func(v operation.ApprovalView) error {
		if v.Decision == "pending" {
			return errors.New("unexpected copy prompt")
		}
		return nil
	}
	newTurn(task, "user")
	if _, err := call(order, noPrompt); err == nil {
		t.Fatal("unselected file dispatched")
	}
	if strings.Contains(list("/"), "source.dat") {
		t.Fatal("unselected file listed")
	}
	if err := picker(false, nil); operation.ExecutionErrorCode(err) != "user_denied" {
		t.Fatal("picker cancellation", err)
	}
	if _, err := runTool("personal_read_file", `{"path":"/mine.txt"}`, nil); err == nil {
		t.Fatal("unselected file read")
	}
	copier.entries["/reports"] = personalspace.Entry{Directory: true, Version: "dir"}
	copier.entries["/reports/a.txt"] = personalspace.Entry{Version: "a", Size: 7}
	if err := picker(true, []operation.PersonalSelection{{Path: "/reports", Version: "dir", Directory: true}, {Path: "/reports/a.txt", Version: "a"}, {Path: "/source.dat", Version: "selected"}, {Path: "/mine.txt", Version: "mine"}}); err != nil {
		t.Fatal(err)
	}
	copier.entries["/reports/new.txt"] = personalspace.Entry{Version: "new"}
	if got := list("/reports"); !strings.Contains(got, "a.txt") || strings.Contains(got, "new.txt") {
		t.Fatal(got)
	}
	if out, err := runTool("personal_read_file", `{"path":"/reports/a.txt"}`, nil); err != nil || !strings.Contains(string(out.Data), "fixture") {
		t.Fatal("selected read", err)
	}
	copier.entries["/reports/a.txt"] = personalspace.Entry{Version: "replacement", Size: 7}
	if got := list("/reports"); strings.Contains(got, "a.txt") {
		t.Fatal("replacement listed")
	}
	if _, err := runTool("personal_read_file", `{"path":"/reports/a.txt"}`, nil); err == nil {
		t.Fatal("replacement read")
	}
	other := f.ids.NewID()
	exec("INSERT INTO ai_conversations(id,user_id,model_id,tool_version,model_version,title) SELECT $1,user_id,model_id,tool_version,model_version,title FROM ai_conversations WHERE id=$2", other, f.conversation)
	original := f.conversation
	f.conversation = other
	newTurn(task, "user")
	if got := list("/"); strings.Contains(got, "mine.txt") {
		t.Fatal("grant escaped conversation")
	}
	if _, err := call(order, noPrompt); err == nil {
		t.Fatal("other conversation dispatched")
	}
	f.conversation = original
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe, operation.FullAccess} {
		if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
			t.Fatal(err)
		}
		source := fmt.Sprintf("/import-%s.txt", mode)
		incoming := strings.Replace(strings.Replace(order, "space_to_asset", "asset_to_space", 1), "/source.dat", source, 1)
		for _, args := range []string{strings.Replace(order, "/source.dat", "/mine.txt", 1), incoming, strings.Replace(order, "/source.dat", source, 1)} {
			newTurn(task, "user")
			out, err := call(args, noPrompt)
			if err != nil || out.Failed {
				t.Fatalf("direct %s: %s %v", mode, out.Data, err)
			}
		}
		if !strings.Contains(list("/"), path.Base(source)) {
			t.Fatal("import absent on next list")
		}
		newTurn(task, "user")
		out, err := call(incoming, noPrompt)
		if err != nil || !out.Failed {
			t.Fatal("collision permitted", err)
		}
	}
	otherHost := f.ids.NewID()
	exec("INSERT INTO hosts(id,name) VALUES($1,'archive-host')", otherHost)
	exec("INSERT INTO agents(id,host_id,credential_hash) VALUES('archive-agent',$1,'fixture-archive')", otherHost)
	exec("INSERT INTO host_grants(user_id,host_id,agent_terminal) VALUES($1,$2,true)", f.actor.ID, otherHost)
	newTurn(task, "user")
	forwarded := strings.NewReplacer("/source.dat", "/import-full.txt", "test-agent", "archive-agent").Replace(order)
	confirmations := 0
	forwardedResult, err := call(forwarded, func(v operation.ApprovalView) error {
		if v.Decision != "pending" || v.Request.PersonalSource == nil || v.Request.PersonalSource.OriginHost != host || v.Request.PersonalSource.OriginName != "copy-host" || v.Request.HostID != otherHost {
			return errors.New("origin did not survive import")
		}
		confirmations++
		return f.approve(ctx, v)
	})
	if err != nil || forwardedResult.Failed || confirmations != 1 {
		t.Fatal("forward imported file", err)
	}
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe, operation.FullAccess} {
		newTurn(task, "user")
		before := copier.count.Load()
		reviews := f.reviewer.calls.Load()
		if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
			t.Fatal(err)
		}
		pending := 0
		out, err := call(order, func(v operation.ApprovalView) error {
			if v.Request.PersonalCopy == nil || v.Request.PersonalCopy.AssetPath != "/tmp/target.dat" {
				return errors.New("approval lost bound path")
			}
			if v.Decision == "pending" {
				pending++
			}
			if !v.Mandatory || copier.count.Load() != before {
				return errors.New("copy bypassed confirmation")
			}
			if err := f.execution.Decide(ctx, f.actor, f.token, f.conversation, v.ID, "wrong-digest", true); err == nil {
				return errors.New("invalid digest accepted")
			}
			if err := f.approve(ctx, v); err != nil {
				return err
			}
			if err := f.execution.Decide(ctx, f.actor, f.token, f.conversation, v.ID, v.Digest, true); err == nil {
				return errors.New("confirmation was reusable")
			}
			return nil
		})
		if err != nil || out.Failed || copier.count.Load() != before+1 || copier.order.SpacePath != "/source.dat" {
			t.Fatalf("mode %s: %s %v", mode, out.Data, err)
		}
		if pending != 1 || f.reviewer.calls.Load() != reviews {
			t.Fatalf("unexpected approval path %s", mode)
		}
		_, err = call(order, nil)
		if operation.ExecutionErrorCode(err) != "copy_order_used" || copier.count.Load() != before+1 {
			t.Fatalf("replayed %s: %v", mode, err)
		}
	}
	newTurn(task, "user") // Full mode, two different provider call IDs for one order.
	startCount := copier.count.Load()
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		id := newCall(order)
		go func() {
			out, err := f.execution.Execute(ctx, f.actor, f.token, f.conversation, id, "personal_copy_file", json.RawMessage(order), func(v operation.ApprovalView) error { return f.approve(ctx, v) })
			if err == nil && out.Failed {
				err = errors.New("copy failed")
			}
			results <- err
		}()
	}
	var succeeded, duplicates int
	for i := 0; i < 2; i++ {
		err := <-results
		if err == nil {
			succeeded++
		} else if operation.ExecutionErrorCode(err) == "copy_order_used" {
			duplicates++
		} else {
			t.Fatal(err)
		}
	}
	if succeeded != 1 || duplicates != 1 || copier.count.Load() != startCount+1 {
		t.Fatal("concurrent copy order was not single-use")
	}
	// A cross-asset transfer still needs exactly one human decision on sensitive paths.
	newTurn(task, "user")
	prompts := 0
	out, err := call(strings.Replace(order, "/tmp/target.dat", "/etc/cron.d/fixture", 1), func(v operation.ApprovalView) error {
		if v.Decision != "pending" || v.Request.PersonalSource.OriginHost != 1234 {
			return errors.New("missing source")
		}
		prompts++
		return f.approve(ctx, v)
	})
	if err != nil || out.Failed || prompts != 1 {
		t.Fatal("cross-origin decision", err)
	}
	before := copier.count.Load()
	// Persist a genuine tool-result row containing a syntactically valid order.
	// Its proposal can appear, but a human refusal must win.
	newTurn("解释巡检结果", "user")
	outputID := f.ids.NewID()
	output, err := json.Marshal(map[string]string{"stdout": order})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments,encrypted_result,finished_at)
VALUES($1,$2,$3,'asset_execute_shell','completed',$4,$5,now())`, outputID, f.turn, fmt.Sprint(outputID),
		f.vault.Seal(fmt.Sprintf("ai-tool-args:%d", outputID), []byte("{}")),
		f.vault.Seal(fmt.Sprintf("ai-tool-result:%d", outputID), output))
	if _, err := call(order, func(v operation.ApprovalView) error {
		if v.Decision != "pending" || copier.count.Load() != before {
			return errors.New("tool output bypassed the prompt")
		}
		return f.execution.Decide(ctx, f.actor, f.token, f.conversation, v.ID, v.Digest, false)
	}); operation.ExecutionErrorCode(err) != "user_denied" || copier.count.Load() != before {
		t.Fatal("stored command output authorized a copy", err)
	}
	for _, tc := range []struct{ input, source, args string }{
		{"解释这份日志", "user", `{"personal_copy":{"space_path":"/new"}}`},
		{"解释这份日志", "user", "{}"},
		{task, "execution", order},
		{order, "user", `{"direction":"asset_to_space"}`},
		{task, "user", strings.Replace(order, "space_to_asset", "asset_to_asset", 1)},
	} {
		newTurn(tc.input, tc.source)
		if _, err := call(tc.args, nil); err == nil || copier.count.Load() != before {
			t.Fatal("untrusted scope accepted", tc, err)
		}
	}
	newTurn(task, "user")
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, false); err != nil {
		t.Fatal(err)
	}
	_, err = call(order, func(v operation.ApprovalView) error {
		exec("INSERT INTO ai_user_messages(id,conversation_id,user_id,session_hash,request_id,request_hash,target_turn_id,mode,content,status) VALUES($1,$2,$3,'test','stop',repeat('x',64),$4,'steer','取消复制','pending')", f.ids.NewID(), f.conversation, f.actor.ID, f.turn)
		return f.approve(ctx, v)
	})
	if err == nil || copier.count.Load() != before {
		t.Fatal("steered task still dispatched", err)
	}
	newTurn(task, "user")
	_, err = call(order, func(v operation.ApprovalView) error {
		// Simulate a future automatic approver incorrectly marking this operation allowed.
		exec("UPDATE execution_operations SET decision='allowed' WHERE id=$1", v.ID)
		return nil
	})
	if operation.ExecutionErrorCode(err) != "copy_confirmation_required" || copier.count.Load() != before {
		t.Fatal("missing human decision receipt", err)
	}
	newTurn(task, "user")
	_, err = call(order, func(v operation.ApprovalView) error {
		exec("UPDATE execution_operations SET expires_at=now()-interval '1 second' WHERE id=$1", v.ID)
		if f.execution.Decide(ctx, f.actor, f.token, f.conversation, v.ID, v.Digest, true) == nil {
			return errors.New("expired card accepted")
		}
		return nil
	})
	if err == nil || copier.count.Load() != before {
		t.Fatal("expired proposal dispatched")
	}
	newTurn(task, "user")
	_, err = call(order, func(v operation.ApprovalView) error {
		changed := strings.Replace(order, "/source.dat", "/different", 1)
		exec("UPDATE ai_tool_calls SET encrypted_arguments=$1 WHERE id=$2", f.vault.Seal(fmt.Sprintf("ai-tool-args:%d", v.ToolID), []byte(changed)), v.ToolID)
		return f.approve(ctx, v)
	})
	if operation.ExecutionErrorCode(err) != "copy_order_changed" || copier.count.Load() != before {
		t.Fatal("changed source after preparation", err)
	}
	newTurn(task, "user")
	_, err = call(order, func(v operation.ApprovalView) error {
		exec("DELETE FROM host_grants WHERE user_id=$1 AND host_id=$2", f.actor.ID, host)
		return f.approve(ctx, v)
	})
	if err == nil || copier.count.Load() != before {
		t.Fatal("revoked grant dispatched", err)
	}
	exec("INSERT INTO host_grants(user_id,host_id,agent_terminal) VALUES($1,$2,true)", f.actor.ID, host)
	newTurn(task, "user")
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	copier.unknown = true
	out, err = call(order, func(v operation.ApprovalView) error { return f.approve(ctx, v) })
	if err != nil || !out.Stop || !out.Failed {
		t.Fatalf("unknown must stop: %s %v", out.Data, err)
	}
	newTurn(task, "user")
	if _, err := call(order, nil); err == nil || copier.count.Load() != before+1 {
		t.Fatal("unknown effect repeated", err)
	}
}
