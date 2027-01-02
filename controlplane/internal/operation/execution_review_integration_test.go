package operation_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

// Only Review is controlled to locate cancellation/version race windows. Model
// configuration checks, authorization, the execution ledger and SQL are real.
// These regressions do not validate a vendor model or browser acceptance.
type controlledApprovalReviewer struct {
	*aichat.Service
	calls atomic.Int32
	apply func(context.Context, operation.ReviewInput) (operation.ReviewResult, error)
}

func (r *controlledApprovalReviewer) Review(ctx context.Context, _ operation.ReviewConfiguration, input operation.ReviewInput) (operation.ReviewResult, error) {
	r.calls.Add(1)
	if r.apply != nil {
		return r.apply(ctx, input)
	}
	return operation.ReviewResult{Decision: "approve", Risk: "low"}, nil
}

type approvalReviewFixture struct {
	db           *sql.DB
	ids          *idgen.Generator
	vault        *credential.Vault
	actor        *auth.User
	admin        *auth.User
	token        string
	conversation idgen.ID
	turn         idgen.ID
	session      idgen.ID
	database     idgen.ID
	databases    *dbworkspace.Service
	execution    *operation.ExecutionService
	settings     *systemsettings.Service
	reviewer     *controlledApprovalReviewer

	adminPassword string
	login         func() string
}

func approvalReviewTestDatabase(t *testing.T) (*sql.DB, *pgx.ConnConfig) {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		if os.Getenv("OPSCAIRN_CI") == "1" {
			t.Fatal("review lifecycle integration requires temporary PostgreSQL")
		}
		t.Skip("requires isolated OPSCAIRN_TEST_DSN")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil || config.Host != "127.0.0.1" || config.Database != "opscairn_ci" {
		t.Fatal("review tests require the isolated loopback opscairn_ci database")
	}
	admin := stdlib.OpenDB(*config)
	name := "opscairn_review_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec("CREATE DATABASE " + name + " TEMPLATE template0"); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	config.Database = name
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() {
		db.Close()
		if _, err := admin.Exec("DROP DATABASE " + name); err != nil {
			t.Error(err)
		}
		admin.Close()
	})
	schema, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	return db, config
}

func newApprovalReviewFixture(t *testing.T) *approvalReviewFixture {
	t.Helper()
	db, config := approvalReviewTestDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	ids, err := idgen.New(977)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	audit := auth.NewService(db, time.Hour, 4, ids)
	admin, adminPassword, err := audit.CreateUserWithRole(ctx, "review-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	actor, password, err := audit.CreateUser(ctx, "review-user")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := audit.Authenticate(ctx, actor.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	access := authz.NewService(db, audit, ids)
	settings := systemsettings.New(db, audit)
	chat := aichat.New(db, ids, vault, access, audit).WithApprovalReview(settings)
	t.Cleanup(chat.Close)
	key := "controlled-test-model"
	model, err := chat.SaveModel(ctx, admin, 0, aichat.ModelInput{
		Name: "controlled reviewer", Protocol: "responses", BaseURL: "http://127.0.0.1:1/v1",
		Model: "controlled", SystemPrompt: aichat.DefaultPrompt, MaxOutputTokens: 4096,
		CacheMode: "default", Enabled: true, APIKey: &key,
	})
	if err != nil {
		t.Fatal(err)
	}
	value, _ := json.Marshal(fmt.Sprint(model))
	if _, err := settings.Put(ctx, admin, systemsettings.ApprovalReviewModelID, value, 0); err != nil {
		t.Fatal(err)
	}
	conversation, err := chat.Create(ctx, actor, model)
	if err != nil {
		t.Fatal(err)
	}
	databases := dbworkspace.New(db, ids, vault, access, audit)
	chat.WithTools(aitools.New(nil, access, databases, nil, time.Minute))
	t.Cleanup(databases.CloseTransactions)
	database, err := databases.Save(ctx, admin, 0, dbworkspace.Input{
		Name: "review database", Engine: "postgres", Address: config.Host, Port: int(config.Port),
		Database: config.Database, Username: config.User, TLSMode: "disable", Password: &config.Password,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO database_grants(user_id,connection_id,execute_sql) VALUES($1,$2,true)", actor.ID, database); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE review_probe(id integer PRIMARY KEY, value integer); INSERT INTO review_probe VALUES(1,0)"); err != nil {
		t.Fatal(err)
	}
	reviewer := &controlledApprovalReviewer{Service: chat}
	executor := operation.NewExecutionService(db, ids, vault, access, audit, nil, nil, databases).WithReviewer(reviewer)
	t.Cleanup(executor.Close)
	f := &approvalReviewFixture{login: func() string {
		t.Helper()
		_, peer, err := audit.Authenticate(ctx, actor.Username, password)
		if err != nil {
			t.Fatal(err)
		}
		return peer
	}, db: db, ids: ids, vault: vault, actor: actor, admin: admin, adminPassword: adminPassword, token: token,
		conversation: conversation.ID, turn: ids.NewID(), database: database, databases: databases,
		execution: executor, settings: settings, reviewer: reviewer}
	if _, err := db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,status)
VALUES($1,$2,$3,'Update the review probe row with ID 1 to value 1.','running')`, f.turn, f.conversation, actor.ID); err != nil {
		t.Fatal(err)
	}
	if err := executor.SetMode(ctx, actor, token, conversation.ID, operation.ApproveForMe, false); err != nil {
		t.Fatal(err)
	}
	opened, err := f.execute(ctx, "open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: database}, nil)
	if err != nil || opened.Failed {
		t.Fatal("open database execution", err)
	}
	var result struct {
		Session operation.ExecutionSessionView `json:"session"`
	}
	if json.Unmarshal(opened.Data, &result) != nil || result.Session.ID == 0 {
		t.Fatal("missing execution session")
	}
	f.session = result.Session.ID
	return f
}

func (f *approvalReviewFixture) execute(ctx context.Context, action string, request operation.ExecutionRequest, emit func(operation.ApprovalView) error) (operation.ExecutionOutcome, error) {
	raw, err := json.Marshal(request)
	if err != nil {
		return operation.ExecutionOutcome{}, err
	}
	tool := f.ids.NewID()
	_, err = f.db.ExecContext(ctx, `INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments)
VALUES($1,$2,$3,$4,'running',$5)`, tool, f.turn, fmt.Sprint(tool), action, f.vault.Seal(fmt.Sprintf("ai-tool-args:%d", tool), raw))
	if err != nil {
		return operation.ExecutionOutcome{}, err
	}
	return f.execution.Execute(ctx, f.actor, f.token, f.conversation, tool, action, raw, emit)
}

func (f *approvalReviewFixture) approve(ctx context.Context, view operation.ApprovalView) error {
	if view.Decision == "pending" && view.ReviewStatus != "reviewing" {
		return f.execution.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, true)
	}
	return nil
}

func (f *approvalReviewFixture) notDispatched(t *testing.T, id idgen.ID) {
	t.Helper()
	var status string
	var started sql.NullTime
	if err := f.db.QueryRow("SELECT status,started_at FROM execution_operations WHERE id=$1", id).Scan(&status, &started); err != nil {
		t.Fatal(err)
	}
	if status != "cancelled" || started.Valid {
		t.Fatalf("operation reached dispatch: status=%s started=%v", status, started.Valid)
	}
	var value int
	if err := f.db.QueryRow("SELECT value FROM review_probe WHERE id=1").Scan(&value); err != nil || value != 0 {
		t.Fatal("unexpected committed effect", value, err)
	}
}

func TestExecutionReviewOfAuthorizedDatabaseSurvivesHistoricalDockerRevocation(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	host := f.ids.NewID()
	if _, err := f.db.Exec("INSERT INTO hosts(id,name) VALUES($1,'review host')", host); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("INSERT INTO host_grants(user_id,host_id,docker_view) VALUES($1,$2,true)", f.actor.ID, host); err != nil {
		t.Fatal(err)
	}
	const previousTurn = 1
	if _, err := f.db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,status)
VALUES($1,$2,$3,'List my assets.','completed')`, previousTurn, f.conversation, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	refs, err := json.Marshal([]aitools.Ref{{Kind: "host", ID: host}, {Kind: "docker_host", ID: host}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments,resource_refs)
VALUES($1,$2,'asset-list','asset_list','completed',$3,$4)`, f.ids.NewID(), previousTurn, []byte{}, refs); err != nil {
		t.Fatal(err)
	}
	request := operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=1 WHERE id=1"}
	decide := func(view operation.ApprovalView) error {
		if view.Decision == "pending" && view.ReviewStatus != "reviewing" {
			return f.execution.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, false)
		}
		return nil
	}
	outcome, err := f.execute(ctx, "execute_sql", request, decide)
	if err != nil || outcome.Failed || f.reviewer.calls.Load() != 1 {
		t.Fatalf("authorized Docker history prevented review: calls=%d err=%v", f.reviewer.calls.Load(), err)
	}
	if _, err := f.db.Exec("UPDATE host_grants SET docker_view=false WHERE host_id=$1 AND user_id=$2", host, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	request.SQL = "UPDATE review_probe SET value=2 WHERE id=1"
	outcome, err = f.execute(ctx, "execute_sql", request, decide)
	if err != nil || outcome.Failed || f.reviewer.calls.Load() != 2 {
		t.Fatalf("unrelated Docker revocation blocked an authorized database operation: calls=%d err=%v", f.reviewer.calls.Load(), err)
	}
	var value int
	if err := f.db.QueryRow("SELECT value FROM review_probe WHERE id=1").Scan(&value); err != nil || value != 2 {
		t.Fatalf("reviewed database write was not committed: value=%d err=%v", value, err)
	}
}

func TestExecutionReviewConfigurationChangeStopsDispatch(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	f.reviewer.apply = func(_ context.Context, input operation.ReviewInput) (operation.ReviewResult, error) {
		if input.Resource != (operation.ResourceRef{Kind: "database", ID: f.database}) || input.Transport != "database" || input.CWD != "" {
			return operation.ReviewResult{}, errors.New("review did not receive the sealed database resource and transport")
		}
		if input.TransactionState != "active" || input.Request.SessionID != f.session {
			return operation.ReviewResult{}, errors.New("review did not receive the original non-transactional execution session")
		}
		return operation.ReviewResult{Decision: "approve", Risk: "low"}, nil
	}
	var id idgen.ID
	_, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=1 WHERE id=1"}, func(view operation.ApprovalView) error {
		id = view.ID
		if view.ReviewStatus == "approved" {
			_, err := f.settings.Put(ctx, f.admin, systemsettings.ApprovalReviewModelID, json.RawMessage("null"), 1)
			return err
		}
		return nil
	})
	if operation.ExecutionErrorCode(err) != "review_configuration_changed" || f.reviewer.calls.Load() != 1 {
		t.Fatal("stale model approval was not stopped", err, f.reviewer.calls.Load())
	}
	f.notDispatched(t, id)
}

func TestExecutionReviewHighRiskOpinionsSurviveHumanRejection(t *testing.T) {
	for _, mode := range []operation.Mode{operation.RequestApproval, operation.ApproveForMe} {
		t.Run(string(mode), func(t *testing.T) {
			f := newApprovalReviewFixture(t)
			ctx := context.Background()
			if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
				t.Fatal(err)
			}
			f.reviewer.apply = func(_ context.Context, input operation.ReviewInput) (operation.ReviewResult, error) {
				if input.Purpose != "advice" {
					return operation.ReviewResult{}, errors.New("high risk was sent as automatic permission")
				}
				// Deliberately disagree with the backend risk. This must remain
				// advice even when the reviewer recommends ordinary execution.
				return operation.ReviewResult{Decision: "approve", Risk: "low", Explanation: "Bounded test table.", Recommendation: "Consider the loss of every row."}, nil
			}
			var id idgen.ID
			_, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "DELETE FROM review_probe WHERE true"}, func(view operation.ApprovalView) error {
				id = view.ID
				if view.Decision != "pending" || !view.Mandatory {
					return errors.New("reviewer bypassed human final approval")
				}
				if view.ReviewStatus == "ask" {
					return f.execution.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, false)
				}
				return nil
			})
			if !errors.Is(err, operation.ErrPending) || f.reviewer.calls.Load() != 1 {
				t.Fatal("high-risk review did not remain advisory", err)
			}
			f.notDispatched(t, id)
			items, err := f.execution.Approvals(ctx, f.actor, f.token, f.conversation)
			if err != nil || len(items) == 0 || items[0].Review == nil || items[0].Review.Explanation != "Bounded test table." || items[0].Code != "user_denied" || items[0].Review.Purpose != "advice" {
				t.Fatal("history lost opinion or human decision", err)
			}
		})
	}
}

func TestExecutionReviewAdviceConfigChangeCannotRevokeHumanDecision(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.ApproveForMe, true); err != nil {
		t.Fatal(err)
	}
	f.reviewer.apply = func(_ context.Context, _ operation.ReviewInput) (operation.ReviewResult, error) {
		_, err := f.settings.Put(ctx, f.admin, systemsettings.ApprovalReviewModelID, json.RawMessage("null"), 1)
		return operation.ReviewResult{Decision: "ask", Risk: "high", Explanation: "All rows will be deleted.", Recommendation: "Human approval required."}, err
	}
	var id idgen.ID
	outcome, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "DELETE FROM review_probe WHERE true"}, func(view operation.ApprovalView) error {
		id = view.ID
		if view.Decision == "pending" && view.ReviewStatus == "reviewing" {
			return f.execution.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, true)
		}
		return nil
	})
	if err != nil || outcome.Failed {
		t.Fatal("advisory model change revoked a valid human decision", err)
	}
	items, err := f.execution.Approvals(ctx, f.actor, f.token, f.conversation)
	if err != nil || len(items) == 0 || items[0].ID != id || items[0].Decision != "allowed" || items[0].Review == nil || !items[0].Review.ConfigurationChanged || items[0].Review.Explanation != "All rows will be deleted." || items[0].Review.Status != "ask" {
		t.Fatal("advisory provenance was lost or rewritten as auto-approval", err)
	}
	var remaining int
	if err := f.db.QueryRow("SELECT count(*) FROM review_probe").Scan(&remaining); err != nil || remaining != 0 {
		t.Fatal("human-approved exact operation did not execute", err)
	}
}

func TestExecutionReviewCommitRetainsPriorRiskAndCoverage(t *testing.T) {
	for _, scenario := range []string{"reviewer_high", "deferred_trigger"} {
		t.Run(scenario, func(t *testing.T) {
			f := newApprovalReviewFixture(t)
			ctx := context.Background()
			statement := "UPDATE review_probe SET value=1 WHERE id=1"
			if scenario == "deferred_trigger" {
				_, err := f.db.Exec(`CREATE TABLE deferred_effects(value integer);
CREATE FUNCTION deferred_effect() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN INSERT INTO deferred_effects VALUES(NEW.value); RETURN NEW; END $$;
CREATE CONSTRAINT TRIGGER delayed_effect AFTER INSERT ON review_probe
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION deferred_effect()`)
				if err != nil {
					t.Fatal(err)
				}
				statement = "INSERT INTO review_probe VALUES(2,0)"
			}
			if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
				t.Fatal(err)
			}
			if outcome, err := f.execute(ctx, "begin_transaction", operation.ExecutionRequest{SessionID: f.session}, nil); err != nil || outcome.Failed {
				t.Fatal("begin", err)
			}
			if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.ApproveForMe, false); err != nil {
				t.Fatal(err)
			}
			f.reviewer.apply = func(context.Context, operation.ReviewInput) (operation.ReviewResult, error) {
				if scenario == "deferred_trigger" {
					return operation.ReviewResult{Decision: "approve", Risk: "low"}, nil
				}
				return operation.ReviewResult{Decision: "ask", Risk: "high"}, nil
			}
			if outcome, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: statement}, func(view operation.ApprovalView) error { return f.approve(ctx, view) }); err != nil || outcome.Failed {
				t.Fatal("human-approved statement", err, string(outcome.Data))
			}
			if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, false); err != nil {
				t.Fatal(err)
			}
			// A later low-risk recommendation must not erase the earlier high
			// verdict or unlock a capability missing from the deferred effects.
			f.reviewer.apply = func(context.Context, operation.ReviewInput) (operation.ReviewResult, error) {
				return operation.ReviewResult{Decision: "approve", Risk: "low"}, nil
			}
			var commit idgen.ID
			_, err := f.execute(ctx, "commit_transaction", operation.ExecutionRequest{SessionID: f.session}, func(view operation.ApprovalView) error {
				commit = view.ID
				if !view.Mandatory || view.Decision != "pending" {
					return errors.New("commit discarded prior risk or coverage")
				}
				if view.ReviewStatus != "reviewing" {
					return f.execution.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, false)
				}
				return nil
			})
			if !errors.Is(err, operation.ErrPending) {
				t.Fatal("commit became automatically eligible", err)
			}
			f.notDispatched(t, commit)
		})
	}
}

func TestExecutionReviewResolvesSelectionFromVisibleConversation(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	segments := `[{"type":"reasoning","text":"private_key=hidden-reasoning"},{"type":"text","text":"Intermediate explanation."},{"type":"tool","tool_id":"1"},{"type":"text","text":"1. Set row 1 to value 1.\n2. Leave it unchanged."}]`
	_, err := f.db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,output,status,segments)
VALUES($1,$2,$3,'Inspect the row and offer an update choice.','Intermediate explanation. Choose 1 to set row 1 to value 1; choose 2 to leave it unchanged.','completed',$4)`,
		f.turn-3, f.conversation, f.actor.ID, segments)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,status,source)
VALUES($1,$2,$3,'background notification is not a user choice','completed','execution'),
($4,$2,$5,'another user must not enter this review','completed','user')`,
		f.turn-2, f.conversation, f.actor.ID, f.turn-1, f.admin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE ai_turns SET input='1' WHERE id=$1", f.turn); err != nil {
		t.Fatal(err)
	}
	f.reviewer.apply = func(_ context.Context, input operation.ReviewInput) (operation.ReviewResult, error) {
		if input.UserRequest != "1" || len(input.ConversationContext) != 3 {
			return operation.ReviewResult{}, errors.New("review lost the actual user choice or included another message source")
		}
		messages := input.ConversationContext
		if messages[0].Role != "user" || messages[0].Source != "authenticated_user" || messages[0].Content != "Inspect the row and offer an update choice." ||
			messages[1].Role != "assistant" || messages[1].Source != "original_option_excerpt" || messages[1].Content != "1. Set row 1 to value 1.\n2. Leave it unchanged." ||
			messages[2].Role != "user" || messages[2].Content != "1" {
			return operation.ReviewResult{}, errors.New("review context did not separate final options and authenticated user inputs")
		}
		return operation.ReviewResult{Decision: "approve", Risk: "medium"}, nil
	}
	outcome, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=1 WHERE id=1"}, func(view operation.ApprovalView) error {
		if view.ReviewStatus == "failed" || view.ReviewStatus == "ask" {
			return errors.New("visible context was not accepted by the reviewer")
		}
		return nil
	})
	if err != nil || outcome.Failed || f.reviewer.calls.Load() != 1 {
		t.Fatal("selection did not reach the reviewer with safe visible context", err, f.reviewer.calls.Load())
	}
}

func TestExecutionReviewHistoryGapsRequireHumanDecision(t *testing.T) {
	for _, tc := range []struct{ reason, content string }{
		{"budget", strings.Repeat("x", 32*1024+1)},
		{"selection_unresolved", "选 2"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			f := newApprovalReviewFixture(t)
			ctx := context.Background()
			if tc.reason == "selection_unresolved" {
				if _, err := f.db.Exec("UPDATE ai_turns SET input=$1 WHERE id=$2", tc.content, f.turn); err != nil {
					t.Fatal(err)
				}
			} else if _, err := f.db.Exec(`INSERT INTO ai_turns(id,conversation_id,user_id,input,status)
VALUES($1,$2,$3,$4,'completed')`, f.turn-1, f.conversation, f.actor.ID, tc.content); err != nil {
				t.Fatal(err)
			}
			f.reviewer.apply = func(_ context.Context, input operation.ReviewInput) (operation.ReviewResult, error) {
				if len(input.HistoryGaps) != 1 || input.HistoryGaps[0] != tc.reason {
					t.Errorf("missing history gap: %v", input.HistoryGaps)
				}
				for _, item := range input.ConversationContext {
					if tc.reason != "selection_unresolved" && item.Content == tc.content {
						t.Error("excluded material reached the reviewer")
					}
				}
				return operation.ReviewResult{Decision: "approve", Risk: "low"}, nil
			}
			var id idgen.ID
			_, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=1 WHERE id=1"}, func(view operation.ApprovalView) error {
				id = view.ID
				if view.ReviewStatus != "reviewing" {
					if view.Decision != "pending" || view.ReviewStatus != "ask" || view.Review.ErrorCode != "review_history_incomplete" {
						return errors.New("incomplete history qualified for automatic approval")
					}
					return f.execution.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, false)
				}
				return nil
			})
			if !errors.Is(err, operation.ErrPending) || f.reviewer.calls.Load() != 1 {
				t.Fatal("history gap did not preserve human approval", err, f.reviewer.calls.Load())
			}
			f.notDispatched(t, id)
		})
	}
}

func TestExecutionReviewCancellationRejectsLateApproval(t *testing.T) {
	f := newApprovalReviewFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	releaseReview := sync.OnceFunc(func() { close(release) })
	defer releaseReview()
	f.reviewer.apply = func(context.Context, operation.ReviewInput) (operation.ReviewResult, error) {
		close(entered)
		<-release
		return operation.ReviewResult{Decision: "approve", Risk: "low"}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ids := make(chan idgen.ID, 1)
	done := make(chan error, 1)
	go func() {
		_, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=1 WHERE id=1"}, func(view operation.ApprovalView) error {
			if view.ReviewStatus == "reviewing" {
				ids <- view.ID
			}
			return nil
		})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("review did not start")
	}
	id := <-ids
	// Runtime Stop propagates cancellation to this operation context. The
	// controlled reviewer deliberately returns an approval after cancellation.
	cancel()
	releaseReview()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("late approval did not preserve cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled review did not finish")
	}
	f.notDispatched(t, id)
}

func TestExecutionReviewRecoveryClosesPendingReview(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	interrupted := errors.New("simulate restart after durable review admission")
	var pending operation.ApprovalView
	_, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=1 WHERE id=1"}, func(view operation.ApprovalView) error {
		pending = view
		if view.ReviewStatus != "reviewing" {
			return errors.New("operation did not enter durable review admission")
		}
		if err := f.execution.Recover(ctx); err != nil {
			return err
		}
		return interrupted
	})
	if !errors.Is(err, interrupted) || f.reviewer.calls.Load() != 0 {
		t.Fatal("recovered review continued", err)
	}
	f.notDispatched(t, pending.ID)
	var status string
	if err := f.db.QueryRow("SELECT status FROM execution_reviews WHERE operation_id=$1", pending.ID).Scan(&status); err != nil || status != "failed" {
		t.Fatal("recovery left a review in progress", status, err)
	}
	if err := f.execution.Decide(ctx, f.actor, f.token, f.conversation, pending.ID, pending.Digest, true); err == nil {
		t.Fatal("late approval revived a recovered operation")
	}
}

func TestApprovedSQLPreservesApplicationValues(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := t.Context()
	if _, err := f.db.Exec("ALTER TABLE review_probe ADD COLUMN password text"); err != nil {
		t.Fatal(err)
	}
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, false); err != nil {
		t.Fatal(err)
	}
	request := operation.ExecutionRequest{
		SessionID: f.session, SQL: "UPDATE review_probe SET password='fixture-value' WHERE id=1",
		Description: "Update fixture", Reason: "Verify TOKEN=fixture",
	}
	approved := false
	outcome, err := f.execute(ctx, "execute_sql", request, func(view operation.ApprovalView) error {
		if view.Decision == "pending" {
			if view.Request.SQL != request.SQL || view.Request.Reason != request.Reason {
				t.Fatal("approval changed the requested SQL or intent")
			}
			approved = true
		}
		return f.approve(ctx, view)
	})
	if err != nil || outcome.Failed || !approved {
		t.Fatal("application SQL did not follow manual approval", err)
	}
	var value string
	if err := f.db.QueryRow("SELECT password FROM review_probe WHERE id=1").Scan(&value); err != nil || value != "fixture-value" {
		t.Fatal("approved application value was not preserved", err)
	}
}

func TestExecutionReviewReceivesOriginalIntentAndSQL(t *testing.T) {
	f := newApprovalReviewFixture(t)
	const intent = "Set the test value using TOKEN=fixture without touching other rows"
	if _, err := f.db.Exec("UPDATE ai_turns SET input=$1 WHERE id=$2", intent, f.turn); err != nil {
		t.Fatal(err)
	}
	const statement = "UPDATE review_probe SET value=1 WHERE id=1 /* TOKEN=fixture */"
	f.reviewer.apply = func(_ context.Context, input operation.ReviewInput) (operation.ReviewResult, error) {
		if input.UserRequest != intent || input.Request.SQL != statement {
			t.Error("review lost the actual user instruction or SQL")
		}
		return operation.ReviewResult{Decision: "ask", Risk: "unknown"}, nil
	}
	var id idgen.ID
	ctx := t.Context()
	_, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: statement}, func(view operation.ApprovalView) error {
		if view.ReviewStatus == "ask" {
			id = view.ID
			return f.execution.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, false)
		}
		return nil
	})
	if !errors.Is(err, operation.ErrPending) || id == 0 || f.reviewer.calls.Load() != 1 {
		t.Fatal("uncertain review did not reach human approval", err)
	}
	f.notDispatched(t, id)
}

func TestExecutionReviewPrivateShellRequiresAgentBeforeApproval(t *testing.T) {
	f := newApprovalReviewFixture(t)
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=$1 WHERE id=$2", operation.InlineSessionToolVersion, f.conversation); err != nil {
		t.Fatal(err)
	}
	request := operation.ExecutionRequest{
		SessionID:     f.session,
		PrivateOutput: true,
		Command:       "mariadb -pfixture-literal",
		Description:   "Check the private execution transport",
		Reason:        "Verify that a database session cannot run a private shell",
	}
	_, err := f.execute(context.Background(), "execute_shell", request, nil)
	if operation.ExecutionErrorCode(err) != "execution_unsupported" ||
		strings.Contains(operation.ExecutionErrorMessage(err), "fixture-literal") {
		t.Fatal("expected private execution to reject the database session", err)
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM execution_operations WHERE conversation_id=$1 AND action='execute_shell'", f.conversation).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if f.reviewer.calls.Load() != 0 || count != 0 {
		t.Fatal("a private shell reached review on a database session")
	}
}

func TestExecutionReviewReadWriteSessionRetainsMandatoryApproval(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec(`CREATE FUNCTION review_effect() RETURNS integer LANGUAGE plpgsql AS $$
BEGIN
    UPDATE review_probe SET value=1 WHERE id=1;
    RETURN 1;
END $$;
CREATE VIEW review_effect_view AS SELECT review_effect() AS value`); err != nil {
		t.Fatal(err)
	}
	if outcome, err := f.execute(ctx, "begin_transaction", operation.ExecutionRequest{SessionID: f.session}, nil); err != nil || outcome.Failed {
		t.Fatal("begin transaction", err)
	}
	for _, mode := range []operation.Mode{operation.ApproveForMe} {
		if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, mode, true); err != nil {
			t.Fatal(err)
		}
		var id idgen.ID
		_, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "SELECT * FROM review_effect_view"}, func(view operation.ApprovalView) error {
			id = view.ID
			if !view.Mandatory || view.Review == nil || view.Review.Purpose != "advice" {
				return errors.New("READ WRITE read lost its mandatory policy floor")
			}
			if view.ReviewStatus != "reviewing" && view.Decision == "pending" {
				return f.execution.Decide(ctx, f.actor, f.token, f.conversation, view.ID, view.Digest, false)
			}
			return nil
		})
		if !errors.Is(err, operation.ErrPending) {
			t.Fatal("unexpected READ WRITE policy outcome", mode, err)
		}
		f.notDispatched(t, id)
	}
	if f.reviewer.calls.Load() < 1 {
		t.Fatal("mandatory requests lost independent advisory review")
	}
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.RequestApproval, false); err != nil {
		t.Fatal(err)
	}
	read, err := f.execute(ctx, "execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "SELECT value FROM review_probe WHERE id=1"}, func(view operation.ApprovalView) error { return f.approve(ctx, view) })
	var result struct {
		Result dbworkspace.Result `json:"result"`
	}
	if err != nil || read.Failed || json.Unmarshal(read.Data, &result) != nil || len(result.Result.Rows) != 1 || result.Result.Rows[0][0] == nil || *result.Result.Rows[0][0] != "0" {
		t.Fatal("blocked view changed the original transaction", err)
	}
}

func TestExecutionDatabaseAccessRestrictsFullAccess(t *testing.T) {
	f := newApprovalReviewFixture(t)
	ctx := context.Background()
	if _, err := f.db.Exec("UPDATE ai_conversations SET tool_version=4 WHERE id=$1", f.conversation); err != nil {
		t.Fatal(err)
	}
	if err := f.execution.SetMode(ctx, f.actor, f.token, f.conversation, operation.FullAccess, true); err != nil {
		t.Fatal(err)
	}
	grant := func(writable bool) {
		t.Helper()
		if _, err := f.db.Exec("UPDATE database_grants SET execute_sql=$1 WHERE user_id=$2 AND connection_id=$3", writable, f.actor.ID, f.database); err != nil {
			t.Fatal(err)
		}
	}
	grant(false)
	for _, attempt := range []struct {
		action  string
		request operation.ExecutionRequest
	}{
		{"open_execution_session", operation.ExecutionRequest{Transport: "database", DatabaseID: f.database}},
		{"begin_transaction", operation.ExecutionRequest{SessionID: f.session}},
		{"execute_sql", operation.ExecutionRequest{SessionID: f.session, SQL: "UPDATE review_probe SET value=7 WHERE id=1"}},
	} {
		if _, err := f.execute(ctx, attempt.action, attempt.request, nil); !errors.Is(err, authz.ErrDenied) {
			t.Fatalf("%s accepted a read-only connection grant: %v", attempt.action, err)
		}
	}
	var dispatched, value int
	if err := f.db.QueryRow("SELECT count(*) FROM execution_operations WHERE conversation_id=$1 AND action IN ('execute_sql','begin_transaction')", f.conversation).Scan(&dispatched); err != nil || dispatched != 0 {
		t.Fatalf("read-only user reached write preparation: count=%d err=%v", dispatched, err)
	}
	if err := f.db.QueryRow("SELECT value FROM review_probe WHERE id=1").Scan(&value); err != nil || value != 0 {
		t.Fatalf("rejected write changed the fixture: value=%d err=%v", value, err)
	}
	query := operation.ExecutionRequest{DatabaseID: f.database, SQL: "SELECT value FROM review_probe WHERE id=1"}
	outcome, err := f.execute(ctx, "query_sql", query, nil)
	if err != nil || outcome.Failed {
		t.Fatalf("independent query rejected current read-only grant: %v", err)
	}
}
