package dbworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

// Only the opaque locator is public. Baselines and catalog facts live solely
// inside the bounded execution cache or the original cursor's last-page cache.
type GridPage struct {
	ID          idgen.ID `json:"id"`
	Execution   idgen.ID `json:"execution"`
	Statement   int      `json:"statement"`
	Transaction idgen.ID `json:"transaction,omitempty"`

	mu                sync.Mutex
	target            InsertTarget
	connectionVersion idgen.Long
	txRevision        idgen.Long
	txEpoch           uint64
	generation        int
	layout            gridLayout
	rows              [][]*string
	updates           map[int][]*string
	expired           bool
	expires           time.Time
}

type GridChange struct {
	Row   int             `json:"row"`
	Cells map[int]*string `json:"cells"`
}

// Row zero is valid; a missing row index must not silently target it.
func (c *GridChange) UnmarshalJSON(data []byte) error {
	var wire struct {
		Row   *int            `json:"row"`
		Cells map[int]*string `json:"cells"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.Row == nil {
		return ErrInvalid
	}
	c.Row, c.Cells = *wire.Row, wire.Cells
	return nil
}

type GridInput struct {
	Page       idgen.ID     `json:"page"`
	Statement  int          `json:"statement"`
	Generation int          `json:"generation"`
	Changes    []GridChange `json:"changes"`
}

type GridState struct {
	Writable   []int             `json:"writable"`
	Generation int               `json:"generation"`
	Rows       map[int][]*string `json:"rows,omitempty"`
}

func (s *Service) attachGrid(result *Result, c Connection, execution, tx idgen.ID, revision idgen.Long, epoch uint64) {
	if result.InsertTarget == nil || result.Returning || result.Truncated || len(result.Rows) == 0 ||
		!gridSelect(c.Engine, result.StatementSQL, tx != 0) {
		return
	}
	result.Grid = &GridPage{ID: s.ids.NewID(), Execution: execution, Statement: max(1, result.StatementIndex), Transaction: tx,
		connectionVersion: c.Version, txRevision: revision, txEpoch: epoch, generation: 1, expires: time.Now().Add(resultCacheTTL), target: *result.InsertTarget, rows: result.Rows}
}

func (s *Service) ResultGrid(ctx context.Context, actor *auth.User, token string, execution idgen.ID, in GridInput, save bool) (GridState, error) {
	var state GridState
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	status, err := s.Status(ctx, actor, token, execution)
	if err != nil {
		return state, err
	}
	if status.Status != "succeeded" || status.Result == nil || status.Result.StatementCount != 1 || in.Page <= 0 {
		return state, ErrGridStale
	}
	part, ok := resultStatement(*status.Result, in.Statement)
	if !ok {
		return state, ErrGridConflict
	}
	c, err := s.connection(ctx, actor, status.ConnectionID, true)
	if err != nil {
		return state, err
	}
	c.sessionHash, c.executeAccess = secrets.Hash(token), true
	valid := func() bool { return s.valid(ctx, actor, c.ID, c.Version, c.sessionHash, true) }
	if !valid() {
		return state, authz.ErrDenied
	}

	var item *transactionSession
	if txID := status.Result.TransactionID; txID != 0 {
		item, err = s.transaction(actor, token, txID)
		if err != nil {
			return state, ErrGridConflict
		}
		if !item.op.TryLock() {
			return state, ErrBusy
		}
		defer item.op.Unlock()
		if err = item.checkExecution(c); err != nil {
			return state, ErrGridConflict
		}
		stop := context.AfterFunc(item.ctx, cancel)
		defer stop()
		if latest := item.lastCursorPage; latest != nil && latest.result.Grid != nil && latest.result.Grid.Execution == execution && latest.result.Grid.Statement == in.Statement {
			part = latest.result
		}
	}
	page := part.Grid
	if page == nil || page.ID != in.Page || page.Execution != execution || c.Version != page.connectionVersion {
		return state, ErrGridStale
	}
	if !page.mu.TryLock() {
		return state, ErrBusy
	}
	defer page.mu.Unlock()
	if page.expired || !time.Now().Before(page.expires) {
		return state, ErrGridStale
	}
	if item != nil && !page.currentTransaction(item) {
		return state, ErrGridConflict
	}

	if len(page.layout.columns) == 0 {
		release, err := s.slot(ctx)
		if err != nil {
			return state, err
		}
		func() {
			defer release()
			var lookup gridDB
			lookup.engine = c.Engine
			db, openErr := s.open(ctx, c)
			if openErr != nil {
				err = openErr
				return
			}
			defer db.Close()
			lookup.native = db
			layout, lookupErr := lookup.layout(ctx, &page.target)
			if lookupErr == nil {
				page.layout = layout
			}
			err = lookupErr
		}()
		if err != nil {
			return state, err
		}
	}
	if save {
		if in.Generation != page.generation {
			return state, ErrGridStale
		}
		if err := page.validate(in.Changes); err != nil {
			return state, err
		}
		if item != nil && isMySQL(c.Engine) && item.hasJDBCCursor() {
			return state, ErrBusy
		}
		if item == nil {
			release, err := s.slot(ctx)
			if err != nil {
				return state, err
			}
			defer release()
			s.mu.Lock()
			if s.userDatabaseUsageLocked(actor.ID) >= 2 {
				s.mu.Unlock()
				return state, ErrBusy
			}
			s.active[page.ID] = running{user: actor.ID, cancel: cancel}
			s.mu.Unlock()
			defer func() { s.mu.Lock(); delete(s.active, page.ID); s.mu.Unlock() }()
		}
		if err := s.checkGateway(ctx, c); err != nil {
			return state, err
		}
		page.generation++ // Consume before dispatch, including a lost HTTP reply.
		op := s.ids.NewID()
		audit := func(outcome string) error {
			auditCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			detail := executionAudit(actor, c, outcome, execution, page.Transaction)
			return s.audit.AuditEvent(auditCtx, actor.Username, "database.result.edit", fmt.Sprint(op), detail)
		}
		if err := audit("dispatched"); err != nil {
			return state, err
		}
		checkAccess := func() error {
			if !valid() {
				return authz.ErrDenied
			}
			if item != nil && !page.currentTransaction(item) {
				return ErrGridConflict
			}
			return nil
		}
		updated, saveErr := s.saveGrid(ctx, c, item, page, in.Changes, checkAccess)
		outcome := "succeeded"
		if saveErr != nil {
			outcome = "failed"
			if errors.Is(saveErr, ErrGridUnknown) {
				outcome = "unknown"
				page.expired = true
			}
		}
		if err := audit(outcome); err != nil {
			page.expired = true
			return state, ErrGridUnknown
		}
		if saveErr != nil {
			return state, saveErr
		}
		if page.updates == nil {
			page.updates = make(map[int][]*string)
		}
		for index, row := range updated {
			page.updates[index] = row
		}
	}
	if !valid() {
		return state, authz.ErrDenied
	}
	for i, col := range page.layout.columns {
		if col.writable {
			state.Writable = append(state.Writable, i)
		}
	}
	state.Generation = page.generation
	state.Rows = make(map[int][]*string, len(page.updates))
	for k, v := range page.updates {
		state.Rows[k] = v
	}
	return state, nil
}

func (p *GridPage) currentTransaction(item *transactionSession) bool {
	item.mu.Lock()
	defer item.mu.Unlock()
	return item.view.ID == p.Transaction && item.view.State == "active" && item.view.Revision == p.txRevision &&
		item.live.Load() && time.Now().Before(item.view.LeaseUntil) && item.epoch == p.txEpoch && (item.attachment == nil || item.attachment.Err() == nil)
}

func (p *GridPage) baseline(index int) []*string {
	if row, ok := p.updates[index]; ok {
		return row
	}
	return p.rows[index]
}

func (p *GridPage) validate(changes []GridChange) error {
	if len(changes) == 0 || len(changes) > MaxRows {
		return ErrInvalid
	}
	seen := make(map[int]bool)
	for _, change := range changes {
		if seen[change.Row] || change.Row < 0 || change.Row >= len(p.rows) || len(change.Cells) == 0 {
			return ErrInvalid
		}
		seen[change.Row] = true
		row := p.baseline(change.Row)
		if len(row) != len(p.layout.columns) {
			return ErrGridReadonly
		}
		for i, v := range change.Cells {
			if i < 0 || i >= len(row) || !p.layout.columns[i].writable ||
				v != nil && (len(*v) > MaxCellBytes || !utf8.ValidString(*v) || strings.ContainsRune(*v, 0)) ||
				reflect.DeepEqual(row[i], v) {
				return ErrInvalid
			}
		}
	}
	return nil
}

func (s *Service) saveGrid(ctx context.Context, c Connection, item *transactionSession, page *GridPage, changes []GridChange, checkAccess func() error) (map[int][]*string, error) {
	g := gridDB{engine: c.Engine, postgresWireText: c.Engine == "postgres" && c.JDBCDriverID == ""}
	if item == nil {
		db, err := s.open(ctx, c)
		if err != nil {
			return nil, err
		}
		defer db.Close()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return nil, remoteError(err)
		}
		defer tx.Rollback()
		g.native = tx
		rows, err := g.apply(ctx, page, changes, checkAccess)
		if err == nil {
			err = checkAccess()
		}
		if err != nil {
			if rollbackErr := tx.Rollback(); rollbackErr != nil {
				return nil, ErrGridUnknown
			}
			if err == errGridEngineRollback {
				return nil, ErrGridConflict
			}
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, ErrGridUnknown
		}
		return rows, nil
	}
	if item.jdbc != nil {
		g.jdbc = item.jdbc
	} else if item.tx != nil {
		g.native = item.tx
	} else {
		g.native = item.conn
	}
	marker := fmt.Sprintf("oc_grid_%d", s.ids.NewID())
	if _, err := g.exec(ctx, "SAVEPOINT "+marker); err != nil {
		s.closeTransaction(item, "unknown", "unknown", "本次修改未发送，请核对原事务。")
		return nil, ErrGridUnknown
	}
	rows, err := g.apply(ctx, page, changes, checkAccess)
	if err == nil {
		err = checkAccess()
	}
	if err != nil {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if _, rollbackErr := g.exec(cleanup, "ROLLBACK TO SAVEPOINT "+marker); rollbackErr != nil {
			if err == errGridEngineRollback {
				state, probeErr := item.mysqlSettings(cleanup)
				if probeErr == nil && !state.Automatic && state.NativeState == "idle" {
					s.closeTransaction(item, "rolled_back", "rolled_back", ErrGridTxnRolledBack.Error())
					return nil, ErrGridTxnRolledBack
				}
			}
			s.closeTransaction(item, "unknown", "unknown", "原事务已失效，请重新查询并核对修改。")
			return nil, ErrGridUnknown
		}
		if c.Engine != "oracle" {
			_, errRelease := g.exec(cleanup, "RELEASE SAVEPOINT "+marker)
			if errRelease != nil {
				s.closeTransaction(item, "unknown", "unknown", "请核对事务状态。")
				return nil, ErrGridUnknown
			}
		}
		if err == errGridEngineRollback {
			return nil, ErrGridConflict
		}
		return nil, err
	}
	if c.Engine != "oracle" {
		if _, err := g.exec(ctx, "RELEASE SAVEPOINT "+marker); err != nil {
			s.closeTransaction(item, "unknown", "unknown", "原事务已失效，请重新查询并核对修改。")
			return nil, ErrGridUnknown
		}
	}
	item.mu.Lock()
	defer item.mu.Unlock()
	item.view.Revision++
	page.txRevision = item.view.Revision
	count := big.NewInt(int64(len(changes)))
	for _, dest := range []*string{&item.view.UpdatedRows, &item.view.SQLSequence} {
		if total, ok := new(big.Int).SetString(*dest, 10); ok {
			*dest = total.Add(total, count).String()
		}
	}
	if isMySQL(c.Engine) && item.view.NativeState != "unknown" {
		item.view.NativeState = "active"
	}
	return rows, nil
}

func (g gridDB) value(i int, kind string) string {
	if g.engine == "postgres" {
		// Both native and JDBC bind as text, then use the verified builtin type.
		return "CAST(CAST(" + g.marker(i) + " AS pg_catalog.text) AS pg_catalog." + gridIdentifier(g.engine, kind) + ")"
	}
	return g.marker(i)
}

func (g gridDB) apply(ctx context.Context, p *GridPage, changes []GridChange, checkAccess func() error) (map[int][]*string, error) {
	table := gridTable(g.engine, &p.target)
	layout := p.layout
	names := make([]string, len(layout.columns))
	projection := make([]string, len(layout.columns))
	for i, col := range layout.columns {
		names[i] = gridIdentifier(g.engine, col.name)
		projection[i] = names[i]
		if g.postgresWireText {
			// Native execution displays the server's text protocol. Reading
			// a date/bool through database/sql otherwise changes its spelling.
			projection[i] = "CASE WHEN " + names[i] + " IS NULL THEN NULL ELSE pg_catalog.format('%s'," + names[i] + ") END"
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Row < changes[j].Row })
	rows := make(map[int][]*string, len(changes))
	for _, change := range changes {
		original := p.baseline(change.Row)
		where := func(start int) (string, []any) {
			var predicates []string
			var args []any
			for j, col := range layout.columns {
				if col.key {
					if original[j] == nil {
						return "", nil
					}
					predicates = append(predicates, names[j]+"="+g.value(start+len(args)+1, col.kind))
					args = append(args, *original[j])
				}
			}
			return strings.Join(predicates, " AND "), args
		}
		clause, keys := where(0)
		if clause == "" {
			return nil, ErrGridReadonly
		}
		selectRow := "SELECT " + strings.Join(projection, ",") + " FROM " + table + " WHERE " + clause
		locked, err := g.query(ctx, selectRow+" FOR UPDATE", keys...)
		if err != nil {
			return nil, gridWriteError(g.engine, err)
		}
		// The first row lock pins the actual relation against DDL for the
		// batch. Inspect that relation on this session before issuing a write.
		if len(rows) == 0 {
			if isMySQL(g.engine) {
				def, err := g.query(ctx, "SHOW CREATE TABLE "+table)
				if err != nil || len(def.Rows) != 1 || len(def.Rows[0]) != 2 || def.Rows[0][1] == nil ||
					!strings.HasPrefix(strings.ToUpper(*def.Rows[0][1]), "CREATE TABLE ") {
					return nil, ErrGridReadonly
				}
			}
			current, err := g.layout(ctx, &p.target)
			if err != nil || current.object != layout.object || !slices.Equal(current.columns, layout.columns) {
				return nil, ErrGridConflict
			}
		}
		if len(locked.Rows) != 1 || !reflect.DeepEqual(locked.Rows[0], original) {
			return nil, ErrGridConflict
		}
		var sets []string
		var args []any
		for i, col := range layout.columns {
			if value, ok := change.Cells[i]; ok {
				sets = append(sets, names[i]+"="+g.value(len(args)+1, col.kind))
				if value == nil {
					args = append(args, nil)
				} else {
					args = append(args, *value)
				}
			}
		}
		clause, keys = where(len(args))
		if accessErr := checkAccess(); accessErr != nil {
			return nil, accessErr
		}
		n, err := g.exec(ctx, "UPDATE "+table+" SET "+strings.Join(sets, ",")+" WHERE "+clause, append(args, keys...)...)
		if err != nil {
			return nil, gridWriteError(g.engine, err)
		}
		if n != 1 {
			return nil, ErrGridRejected
		}
		// Read just this identity to reflect defaults/normalization/triggers.
		saved, err := g.query(ctx, selectRow, keys...)
		if err != nil || len(saved.Rows) != 1 {
			return nil, ErrGridRejected
		}
		rows[change.Row] = saved.Rows[0]
	}
	// Include trigger-generated values before committing to the bounded cache.
	remaining := MaxBytes
	for i := range p.rows {
		row, changed := rows[i]
		if !changed {
			row = p.baseline(i)
		}
		encoded, err := json.Marshal(row)
		if err != nil {
			return nil, ErrGridRejected
		}
		remaining -= len(encoded)
		if remaining < 0 {
			return nil, ErrGridRejected
		}
	}
	return rows, nil
}
