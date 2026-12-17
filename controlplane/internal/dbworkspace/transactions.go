package dbworkspace

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

const TransactionReconnectGrace = time.Minute

var ErrTransactionControl = errors.New("此事务控制需要通过受管事务执行入口确认")

// Transaction describes this process's pinned database connection. It is never
// reconstructed from a browser ID after a control-plane restart.
type Transaction struct {
	StartedAt     string     `json:"started_at,omitempty"`
	FinishedAt    string     `json:"finished_at,omitempty"`
	ElapsedMS     int        `json:"elapsed_ms"`
	Revision      idgen.Long `json:"revision"`
	UpdatedRows   string     `json:"updated_rows"`
	AffectedKnown bool       `json:"affected_known"`
	ID            idgen.ID   `json:"id"`
	ConnectionID  idgen.ID   `json:"connection_id"`
	State         string     `json:"state"`
	Outcome       string     `json:"outcome,omitempty"`
	NativeState   string     `json:"native_state,omitempty"`
	SQLSequence   string     `json:"sql_sequence,omitempty"`
	LeaseUntil    time.Time  `json:"lease_until"`
	Message       string     `json:"message,omitempty"`
}

type transactionSession struct {
	mu             sync.Mutex
	op             sync.Mutex
	live           atomic.Bool
	view           Transaction
	actor          *auth.User
	sessionHash    string
	connection     Connection
	ctx            context.Context
	cancel         context.CancelFunc
	db             *sql.DB
	conn           *sql.Conn
	tx             *sql.Tx
	jdbc           *jdbcworker.Session
	cursors        map[idgen.ID]*jdbcResultCursor
	lastCursorPage *jdbcCursorPage
	release        func()
	epoch          uint64
	attachment     context.Context
	detach         context.CancelFunc
}

func (s *Service) transaction(actor *auth.User, token string, id idgen.ID) (*transactionSession, error) {
	if !s.Enabled() || actor == nil || token == "" {
		return nil, authz.ErrDenied
	}
	s.mu.Lock()
	item := s.transactions[id]
	s.mu.Unlock()
	if item == nil || item.actor.ID != actor.ID || item.sessionHash != secrets.Hash(token) {
		return nil, authz.ErrNotFound
	}
	return item, nil
}

// A pinned transaction consumes the existing operation slot until it ends;
// its statements do not reserve a second slot for the same connection.
func (s *Service) userDatabaseUsageLocked(user idgen.ID) int {
	count := 0
	for _, item := range s.active {
		if item.user == user && item.transaction == 0 {
			count++
		}
	}
	for _, item := range s.transactions {
		if item.actor.ID == user && item.live.Load() {
			count++
		}
	}
	for _, item := range s.executionSessions {
		if item.actor.ID == user && item.live.Load() {
			count++
		}
	}
	return count
}

func (s *Service) BeginTransaction(ctx context.Context, actor *auth.User, token string, id idgen.ID) (Transaction, error) {
	c, err := s.connection(ctx, actor, id, true)
	if err != nil {
		return Transaction{}, err
	}
	if c.Engine != "postgres" && !isMySQL(c.Engine) && c.Engine != "oracle" {
		return Transaction{}, ErrTransactionControl
	}
	if token == "" || !s.valid(ctx, actor, id, c.Version, secrets.Hash(token), true) {
		return Transaction{}, authz.ErrDenied
	}
	c.sessionHash = secrets.Hash(token)
	c.executeAccess = true
	release, err := s.slot(ctx)
	if err != nil {
		return Transaction{}, err
	}
	lifetime, cancel := context.WithCancel(context.Background())
	item := &transactionSession{
		view:  Transaction{ID: s.ids.NewID(), ConnectionID: id, State: "opening", Revision: 1, UpdatedRows: "0", AffectedKnown: true, LeaseUntil: time.Now().Add(TransactionReconnectGrace)},
		actor: actor, sessionHash: secrets.Hash(token), connection: c,
		ctx: lifetime, cancel: cancel, release: release,
	}
	item.live.Store(true)
	s.mu.Lock()
	if s.userDatabaseUsageLocked(actor.ID) >= 2 {
		s.mu.Unlock()
		cancel()
		release()
		return Transaction{}, ErrBusy
	}
	// Completed entries are only short-lived status hints, not durable sessions.
	for key, old := range s.transactions {
		old.mu.Lock()
		expired := !old.live.Load() && time.Since(old.view.LeaseUntil) > 10*time.Minute
		old.mu.Unlock()
		if expired {
			delete(s.transactions, key)
		}
	}
	if len(s.transactions) >= cap(s.operations)+32 {
		for key, old := range s.transactions {
			if !old.live.Load() {
				delete(s.transactions, key)
				break
			}
		}
	}
	s.transactions[item.view.ID] = item
	s.mu.Unlock()
	item.op.Lock()
	defer item.op.Unlock()
	fail := func(err error) (Transaction, error) {
		if errors.Is(err, agentapi.ErrAgentUpdating) {
			s.closeTransactionWithReason(item, "expired", "", agentapi.ErrAgentUpdating.Error(), "agent_updating")
		} else {
			s.closeTransaction(item, "expired", "unknown", "事务未建立。")
		}
		return Transaction{}, err
	}
	if err := s.audit.AuditEvent(ctx, actor.Username, "database.transaction.begin_requested", fmt.Sprint(item.view.ID), executionAudit(actor, c, "requested", 0, item.view.ID)); err != nil {
		return fail(err)
	}
	// Admission has the original query deadline; the transaction lifetime does
	// not inherit the HTTP request context or a single statement's deadline.
	openCtx, stop := context.WithTimeout(ctx, QueryTimeout)
	if c.JDBCDriverID != "" {
		item.jdbc, err = s.openJDBCManual(openCtx, lifetime, c)
	} else {
		item.db, err = s.open(lifetime, c)
		if err == nil {
			item.conn, err = item.db.Conn(openCtx)
		}
	}
	stop()
	if err != nil {
		return fail(remoteError(err))
	}
	if !s.valid(ctx, actor, id, c.Version, item.sessionHash, true) {
		return fail(authz.ErrDenied)
	}
	beginTimer := time.AfterFunc(QueryTimeout, cancel)
	if isMySQL(c.Engine) {
		beginCtx, stop := context.WithTimeout(ctx, QueryTimeout)
		err = item.beginMySQLTransaction(beginCtx)
		stop()
	} else if (c.Engine == "oracle" || c.Engine == "postgres") && item.jdbc != nil {
		beginCtx, stop := context.WithTimeout(ctx, QueryTimeout)
		_, err = item.jdbc.Begin(beginCtx)
		stop()
		if err == nil {
			if c.Engine == "oracle" {
				item.view.NativeState, item.view.SQLSequence = "unknown", "0"
				item.view.AffectedKnown = false
			}
		}
	} else {
		item.tx, err = item.conn.BeginTx(lifetime, nil)
		if c.Engine == "oracle" && err == nil {
			item.view.NativeState, item.view.SQLSequence = "unknown", "0"
			item.view.AffectedKnown = false
		}
	}
	if c.Engine == "postgres" && err == nil {
		item.view.SQLSequence = "0"
	}
	beginTimer.Stop()
	if err != nil {
		return fail(ErrRemote)
	}
	item.mu.Lock()
	item.view.State = "active"
	view := item.view
	item.mu.Unlock()
	go s.watchTransaction(item)
	return view, nil
}

func (s *Service) TransactionStatus(ctx context.Context, actor *auth.User, token string, id idgen.ID) (Transaction, error) {
	item, err := s.transaction(actor, token, id)
	if err != nil {
		return Transaction{}, err
	}
	if err := s.authorize(ctx, actor, item.connection.ID, true); err != nil {
		return Transaction{}, err
	}
	item.mu.Lock()
	defer item.mu.Unlock()
	return item.view, nil
}

// AttachTransaction fences older sockets. Native WebSocket Ping/Pong renews the
// lease even when JavaScript timers are throttled in a hidden browser tab.
func (s *Service) AttachTransaction(ctx context.Context, actor *auth.User, token string, id idgen.ID) (context.Context, func() bool, func(), error) {
	item, err := s.transaction(actor, token, id)
	if err != nil {
		return nil, nil, nil, err
	}
	if !s.valid(ctx, actor, item.connection.ID, item.connection.Version, item.sessionHash, true) {
		return nil, nil, nil, authz.ErrDenied
	}
	return item.attach()
}

func (item *transactionSession) attach() (context.Context, func() bool, func(), error) {
	item.mu.Lock()
	defer item.mu.Unlock()
	if !item.live.Load() || !time.Now().Before(item.view.LeaseUntil) {
		return nil, nil, nil, ErrConflict
	}
	if item.detach != nil {
		item.detach()
	}
	attached, detach := context.WithCancel(item.ctx)
	item.detach = detach
	item.attachment = attached
	item.epoch++
	epoch := item.epoch
	item.view.LeaseUntil = time.Now().Add(TransactionReconnectGrace)
	renew := func() bool {
		item.mu.Lock()
		defer item.mu.Unlock()
		if !item.live.Load() || attached.Err() != nil || item.epoch != epoch || !time.Now().Before(item.view.LeaseUntil) {
			return false
		}
		item.view.LeaseUntil = time.Now().Add(TransactionReconnectGrace)
		return true
	}
	finish := func() {
		item.mu.Lock()
		defer item.mu.Unlock()
		if item.live.Load() && item.epoch == epoch && time.Now().Before(item.view.LeaseUntil) {
			item.view.LeaseUntil = time.Now().Add(TransactionReconnectGrace)
		}
		detach()
	}
	return attached, renew, finish, nil
}

func (s *Service) watchTransaction(item *transactionSession) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var workerLost <-chan struct{}
	if item.jdbc != nil {
		workerLost = item.jdbc.Done()
	}
	for {
		select {
		case <-item.ctx.Done():
			return
		case <-workerLost:
			item.cancel()
			item.op.Lock()
			if item.live.Load() {
				s.closeTransaction(item, "unknown", "unknown", "原数据库进程已退出，结果待确认；不会自动重试。")
			}
			item.op.Unlock()
			return
		case <-ticker.C:
			item.mu.Lock()
			expired := !time.Now().Before(item.view.LeaseUntil)
			item.mu.Unlock()
			checkCtx, stop := context.WithTimeout(item.ctx, 3*time.Second)
			valid := s.valid(checkCtx, item.actor, item.connection.ID, item.connection.Version, item.sessionHash, true)
			stop()
			if !valid || expired {
				// Stop work immediately; closing the physical connection cannot
				// prove a COMMIT that was already sent did not succeed.
				if !item.op.TryLock() {
					item.cancel()
					item.op.Lock()
				}
				if item.live.Load() {
					timer := time.AfterFunc(QueryTimeout, item.cancel)
					defer timer.Stop()
					outcome := "unknown"
					if isMySQL(item.connection.Engine) {
						cleanup, stop := context.WithTimeout(context.Background(), QueryTimeout)
						if item.endMySQLTransaction(cleanup, false) == nil {
							outcome = "rollback_acknowledged"
						}
						stop()
					} else if item.connection.Engine == "oracle" && item.jdbc != nil {
						cleanup, stop := context.WithTimeout(context.Background(), QueryTimeout)
						if item.endOracleJDBCTransaction(cleanup, false) == nil {
							outcome = "rollback_acknowledged"
						}
						stop()
					} else if item.connection.Engine == "postgres" && item.jdbc != nil {
						cleanup, stop := context.WithTimeout(context.Background(), QueryTimeout)
						if item.endPostgresJDBCTransaction(cleanup, false) == nil {
							outcome = "rolled_back"
						}
						stop()
					} else if item.tx != nil && item.tx.Rollback() == nil {
						outcome = "rolled_back"
						if item.connection.Engine == "oracle" {
							outcome = "rollback_acknowledged"
						}
					}
					s.closeTransaction(item, "expired", outcome, "连接租约或访问权限已失效，事务不可继续。")
				}
				item.op.Unlock()
				return
			}
		}
	}
}

// caller holds item.op; all connection use, COMMIT and ROLLBACK is serialized.
func (s *Service) closeTransaction(item *transactionSession, state, outcome, message string) {
	s.closeTransactionWithReason(item, state, outcome, message, "")
}

func (s *Service) closeTransactionWithReason(item *transactionSession, state, outcome, message, reason string) {
	if !item.live.CompareAndSwap(true, false) {
		return
	}
	item.mu.Lock()
	item.view.State, item.view.Outcome, item.view.Message = state, outcome, message
	if item.connection.Engine == "postgres" {
		item.view.SQLSequence = "0"
	}
	item.cursors, item.lastCursorPage = nil, nil
	item.view.Revision++
	if outcome == "rolled_back" {
		item.view.UpdatedRows = "0"
		item.view.AffectedKnown = true
	} else if outcome == "unknown" || outcome == "rollback_acknowledged" {
		item.view.AffectedKnown = false
	}
	if isMySQL(item.connection.Engine) || item.connection.Engine == "oracle" {
		item.view.NativeState = "unknown"
		if outcome == "commit_acknowledged" || outcome == "rollback_acknowledged" || outcome == "rolled_back" {
			item.view.SQLSequence = "0"
		}
	}
	snapshot := item.view
	item.mu.Unlock()
	if item.jdbc == nil {
		item.cancel()
	}
	cleanupUnconfirmed := false
	if item.jdbc != nil {
		// The caller holds item.op: no SQL is in flight. Keep the original
		// bridge alive until JDBC has responded to Close, even after an error.
		cleanup, stop := context.WithTimeout(context.Background(), QueryTimeout)
		if err := item.jdbc.Close(cleanup); err != nil {
			cleanupUnconfirmed = true
			log.Printf("[database] JDBC cleanup unconfirmed transaction_id=%d", item.view.ID)
		}
		stop()
		item.cancel()
	}
	if item.conn != nil {
		_ = item.conn.Close()
	}
	if item.db != nil {
		_ = item.db.Close()
	}
	item.release()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	detail := executionAudit(item.actor, item.connection, "unknown", 0, snapshot.ID)
	if reason == "agent_updating" {
		detail.Outcome, detail.ReasonCode = "denied", reason
	} else if outcome == "committed" || outcome == "rolled_back" || outcome == "commit_acknowledged" || outcome == "rollback_acknowledged" {
		detail.Outcome = "succeeded"
	}
	detail.TransactionOutcome = outcome
	detail.Revision, detail.UpdatedRows, detail.AffectedKnown = snapshot.Revision, snapshot.UpdatedRows, &snapshot.AffectedKnown
	if err := s.audit.AuditEvent(ctx, item.actor.Username, "database.transaction."+state, fmt.Sprint(snapshot.ID), detail); err != nil {
		log.Printf("[database] transaction outcome audit failed transaction_id=%d", item.view.ID)
	}
	if cleanupUnconfirmed {
		detail.Outcome, detail.ReasonCode, detail.TransactionOutcome = "unknown", "cleanup_pending", ""
		if err := s.audit.AuditEvent(ctx, item.actor.Username, "database.transaction.cleanup", fmt.Sprint(snapshot.ID), detail); err != nil {
			log.Printf("[database] JDBC cleanup audit failed transaction_id=%d", item.view.ID)
		}
	}
}

func (s *Service) EndTransaction(ctx context.Context, actor *auth.User, token string, id idgen.ID, commit bool, revision idgen.Long) (Transaction, error) {
	item, err := s.transaction(actor, token, id)
	if err != nil {
		return Transaction{}, err
	}
	if !item.op.TryLock() {
		return Transaction{}, ErrBusy
	}
	defer item.op.Unlock()
	item.mu.Lock()
	snapshot := item.view
	state, lease, currentRevision := snapshot.State, snapshot.LeaseUntil, snapshot.Revision
	item.mu.Unlock()
	if !item.live.Load() || revision != currentRevision || !time.Now().Before(lease) || (commit && state != "active") {
		return Transaction{}, ErrConflict
	}
	if !s.valid(ctx, actor, item.connection.ID, item.connection.Version, item.sessionHash, true) {
		return Transaction{}, authz.ErrDenied
	}
	action := "rollback"
	if commit {
		action = "commit"
	}
	detail := executionAudit(actor, item.connection, "requested", 0, id)
	detail.Revision, detail.UpdatedRows, detail.AffectedKnown = snapshot.Revision, snapshot.UpdatedRows, &snapshot.AffectedKnown
	if err := s.audit.AuditEvent(ctx, actor.Username, "database.transaction."+action+"_requested", fmt.Sprint(id), detail); err != nil {
		return Transaction{}, err
	}
	if !s.valid(ctx, actor, item.connection.ID, item.connection.Version, item.sessionHash, true) {
		return Transaction{}, authz.ErrDenied
	}
	if commit {
		if err := s.checkGateway(ctx, item.connection); err != nil {
			return Transaction{}, err
		}
	}
	item.mu.Lock()
	item.view.State = "rolling_back"
	if commit {
		item.view.State = "committing"
	}
	item.mu.Unlock()
	// database/sql has no CommitContext. Canceling the connection lifetime is
	// the bounded escape hatch; an error after COMMIT is always unknown.
	started := time.Now()
	timer := time.AfterFunc(QueryTimeout, item.cancel)
	if isMySQL(item.connection.Engine) {
		finishCtx, stop := context.WithTimeout(ctx, QueryTimeout)
		err = item.endMySQLTransaction(finishCtx, commit)
		stop()
	} else if item.connection.Engine == "oracle" && item.jdbc != nil {
		finishCtx, stop := context.WithTimeout(ctx, QueryTimeout)
		err = item.endOracleJDBCTransaction(finishCtx, commit)
		stop()
	} else if item.connection.Engine == "postgres" && item.jdbc != nil {
		finishCtx, stop := context.WithTimeout(ctx, QueryTimeout)
		err = item.endPostgresJDBCTransaction(finishCtx, commit)
		stop()
	} else if commit {
		err = item.tx.Commit()
	} else {
		err = item.tx.Rollback()
	}
	timer.Stop()
	finished := time.Now()
	item.mu.Lock()
	item.view.StartedAt = started.UTC().Format(time.RFC3339Nano)
	item.view.FinishedAt = finished.UTC().Format(time.RFC3339Nano)
	item.view.ElapsedMS = int(finished.Sub(started).Milliseconds())
	item.mu.Unlock()
	if err != nil {
		s.closeTransaction(item, "unknown", "unknown", "结束事务的结果未知，请核实数据库状态；不会自动重试。")
	} else if (isMySQL(item.connection.Engine) || item.connection.Engine == "oracle") && commit {
		s.closeTransaction(item, "committed", "commit_acknowledged", "数据库已响应提交。")
	} else if isMySQL(item.connection.Engine) || item.connection.Engine == "oracle" {
		s.closeTransaction(item, "rolled_back", "rollback_acknowledged", "数据库已响应回滚。")
	} else if commit {
		s.closeTransaction(item, "committed", "committed", "数据库已确认提交。")
	} else {
		s.closeTransaction(item, "rolled_back", "rolled_back", "数据库已确认回滚。")
	}
	item.mu.Lock()
	defer item.mu.Unlock()
	return item.view, nil
}

// CloseTransactions is used on orderly control-plane shutdown. In-flight
// COMMIT outcomes remain unknown unless their own response already confirmed it.
func (s *Service) CloseTransactions() {
	s.closeExecutionSessions()
	s.mu.Lock()
	items := make([]*transactionSession, 0, len(s.transactions))
	for _, item := range s.transactions {
		if item.live.Load() {
			items = append(items, item)
		}
	}
	s.mu.Unlock()
	var pending sync.WaitGroup
	for _, item := range items {
		item.cancel()
		pending.Add(1)
		go func() {
			defer pending.Done()
			item.op.Lock()
			defer item.op.Unlock()
			if item.live.Load() {
				if isMySQL(item.connection.Engine) {
					cleanup, stop := context.WithTimeout(context.Background(), QueryTimeout)
					_ = item.endMySQLTransaction(cleanup, false)
					stop()
				} else if item.connection.Engine == "oracle" && item.jdbc != nil {
					cleanup, stop := context.WithTimeout(context.Background(), QueryTimeout)
					_ = item.endOracleJDBCTransaction(cleanup, false)
					stop()
				} else if item.connection.Engine == "postgres" && item.jdbc != nil {
					cleanup, stop := context.WithTimeout(context.Background(), QueryTimeout)
					_ = item.endPostgresJDBCTransaction(cleanup, false)
					stop()
				} else if item.tx != nil {
					_ = item.tx.Rollback()
				}
				s.closeTransaction(item, "expired", "unknown", "控制端已关闭，不能恢复此事务。")
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		pending.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(QueryTimeout):
		log.Print("[database] transaction shutdown cleanup incomplete")
	}
}

func (item *transactionSession) checkExecution(c Connection) error {
	item.mu.Lock()
	defer item.mu.Unlock()
	if !item.live.Load() || item.connection.ID != c.ID || item.connection.Version != c.Version || (item.view.State != "active" && item.view.State != "failed") || !time.Now().Before(item.view.LeaseUntil) {
		return ErrConflict
	}
	return nil
}

func (s *Service) executeInTransaction(ctx context.Context, actor *auth.User, sessionHash string, execution idgen.ID, c Connection, payload preparedSQL, result *Result, count *int) (outcome string) {
	s.mu.Lock()
	item := s.transactions[payload.TransactionID]
	s.mu.Unlock()
	if item == nil || item.actor.ID != actor.ID || item.sessionHash != sessionHash || !item.op.TryLock() {
		result.Message = "Transaction unavailable; SQL not dispatched."
		return "expired"
	}
	defer item.op.Unlock()
	defer func() {
		item.mu.Lock()
		if c.Engine == "postgres" && outcome == "succeeded" && !transactionControlSQL(payload.SQL) {
			total, ok := new(big.Int).SetString(item.view.SQLSequence, 10)
			if ok {
				item.view.SQLSequence = total.Add(total, big.NewInt(int64(*count))).String()
			}
		}
		result.gridRevision, result.gridEpoch = item.view.Revision, item.epoch
		item.mu.Unlock()
	}()
	if payload.ResultRead != nil {
		item.mu.Lock()
		unchanged := item.view.Revision == payload.ResultRead.TransactionRevision
		item.mu.Unlock()
		if !unchanged {
			result.Message = "原事务已变化，SQL 未派发；请重新准备并确认。"
			return "expired"
		}
	}
	if item.checkExecution(c) != nil || (c.Engine == "postgres" && transactionControlSQL(payload.SQL) && !plainControl(payload.SQL, "begin")) {
		return "expired"
	}
	if err := s.checkGateway(ctx, item.connection); err != nil {
		return result.admissionFailure(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(item.ctx, cancel)
	defer stop()
	defer cancel()
	if isMySQL(c.Engine) {
		return s.executeMySQLInTransaction(ctx, item, execution, payload, result, count)
	}
	if c.Engine == "oracle" {
		return s.executeOracleJDBCInTransaction(ctx, item, execution, payload, result, count)
	}
	if c.Engine == "postgres" && item.jdbc != nil {
		return s.executePostgresJDBCInTransaction(ctx, item, execution, payload, result, count)
	}
	statements := batchStatements(payload.SQL)
	if len(statements) == 0 {
		statements = []string{payload.SQL}
	}
	err := executeStatements(ctx, item.conn, item.tx, statements, result, count)
	wireState, wireErr := transactionWireState(item.conn)
	if wireErr != nil || wireState != 'T' && wireState != 'E' {
		result.TransactionState = "unknown"
		s.closeTransaction(item, "unknown", "unknown", "Database transaction connection lost; verify the outcome.")
		return "unknown"
	}
	item.mu.Lock()
	defer item.mu.Unlock()
	item.view.Revision++
	if err != nil || wireState == 'E' {
		item.view.State = "failed"
		item.view.AffectedKnown = false
		result.TransactionState = "failed"
		return "unknown"
	}
	total, _ := new(big.Int).SetString(item.view.UpdatedRows, 10)
	added, _ := new(big.Int).SetString(reportedUpdatedRows(*result), 10)
	total.Add(total, added)
	item.view.UpdatedRows = total.String()
	parts := result.ResultSets
	if len(parts) == 0 {
		parts = []Result{*result}
	}
	if !payload.ReadOnly {
		for _, part := range parts {
			switch part.CommandTag {
			case "DO", "CALL":
				item.view.AffectedKnown = false
			}
			if strings.HasPrefix(part.CommandTag, "SELECT") && !readOnlySQL(part.StatementSQL) {
				item.view.AffectedKnown = false
			}
		}
	}
	result.TransactionState = "active"
	return "succeeded"
}
