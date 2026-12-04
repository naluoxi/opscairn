package jdbcworker

import (
	"context"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// OpenOptions is backend-owned. It is not accepted from a model or browser.
// Open is also used by direct component tests. Products use OpenAuthorized
// with a service-owned dialer; these options alone never establish authority.
type OpenOptions struct {
	Engine   string
	Host     string
	Port     int
	Database string
	Username string
	Password string
	TLSMode  string
}

type Session struct {
	mu             sync.Mutex
	worker         *Process
	handle         uint64
	revision       uint64
	closed         bool
	closeTransport context.CancelFunc
}

func plainName(s string) bool {
	if s == "" || len(s) > 255 {
		return false
	}
	for _, r := range s {
		if r != '.' && r != '_' && r != '-' && !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func (p *Process) Open(ctx context.Context, options OpenOptions) (*Session, error) {
	return p.open(ctx, options, 0, "")
}

func (p *Process) open(ctx context.Context, options OpenOptions, bridgePort int, bridgeToken string) (*Session, error) {
	p.loadMu.Lock()
	loaded := p.loaded[options.Engine] != ""
	p.loadMu.Unlock()
	if !loaded {
		return nil, ErrDriverMissing
	}
	if options.TLSMode == "" {
		options.TLSMode = "disable"
	}
	if options.TLSMode != "disable" && options.TLSMode != "require" && options.TLSMode != "verify-full" {
		return nil, ErrProtocol
	}
	if !supportedEngine(options.Engine) || options.Port < 1 || options.Port > 65535 || !plainName(options.Database) || options.Username == "" || len(options.Username) > 256 || len(options.Password) > 4096 || !utf8.ValidString(options.Password) {
		return nil, ErrProtocol
	}
	if net.ParseIP(options.Host) == nil && !plainName(options.Host) {
		return nil, ErrProtocol
	}
	body := &encoder{}
	for _, v := range []string{options.Engine, options.Host, strconv.Itoa(options.Port), options.Database, options.Username, options.Password, options.TLSMode} {
		body.text(v)
	}
	body.value(int32(bridgePort))
	body.text(bridgeToken)
	result, err := p.call(ctx, opOpen, 0, 0, body.Bytes())
	clear(body.Bytes())
	if err != nil {
		return nil, err
	}
	return &Session{worker: p, handle: result.Handle, revision: result.Revision}, nil
}

func supportedEngine(engine string) bool {
	switch engine {
	case "oracle", "postgres", "mysql", "mariadb":
		return true
	default:
		return false
	}
}

func (s *Session) Revision() uint64 { s.mu.Lock(); defer s.mu.Unlock(); return s.revision }

// Done closes when this original worker generation dies. It never follows a
// replacement Runtime process and does not grant permission to reconnect.
func (s *Session) Done() <-chan struct{} { return s.worker.dead }

func (s *Session) Execute(ctx context.Context, statement string, parameters []Parameter, limits Limits) (Result, error) {
	return s.execute(ctx, statement, parameters, limits, false, false)
}

func (s *Session) ExecutePaged(ctx context.Context, statement string, parameters []Parameter, limits Limits) (Result, error) {
	return s.execute(ctx, statement, parameters, limits, true, false)
}

// ExecuteAnalyzedPaged describes and executes one unchanged prepared statement
// under the caller's original relation locks. It does not execute SQL to inspect it.
func (s *Session) ExecuteAnalyzedPaged(ctx context.Context, statement string, limits Limits) (Result, error) {
	return s.execute(ctx, statement, nil, limits, true, true)
}

func (s *Session) execute(ctx context.Context, statement string, parameters []Parameter, limits Limits, pageable, analyzed bool) (Result, error) {
	if strings.TrimSpace(statement) == "" || len(statement) > maxSQLBytes || !utf8.ValidString(statement) || strings.ContainsRune(statement, 0) || len(parameters) > 64 {
		return Result{}, ErrProtocol
	}
	if pageable {
		if limits == (Limits{}) {
			limits = Limits{Rows: 100, CellBytes: maxCellBytes, ResultBytes: maxResultBytes}
		}
		if limits.Rows < 0 || limits.Rows > 100 || limits.CellBytes < 1 || limits.CellBytes > maxCellBytes || limits.ResultBytes < 1024 || limits.ResultBytes > maxResultBytes {
			return Result{}, ErrProtocol
		}
	} else {
		var err error
		limits, err = limits.normalized()
		if err != nil {
			return Result{}, err
		}
	}
	body := &encoder{}
	body.text(statement)
	timeout := 30 * time.Second
	if end, ok := ctx.Deadline(); ok && time.Until(end) < timeout {
		timeout = time.Until(end)
	}
	if timeout <= 0 {
		return Result{}, ctx.Err()
	}
	body.value(int32((timeout + time.Millisecond - 1) / time.Millisecond))
	body.value(int32(limits.Rows))
	body.value(int32(limits.CellBytes))
	body.value(int32(limits.ResultBytes))
	body.value(pageable)
	body.value(analyzed)
	body.value(uint32(len(parameters)))
	for _, p := range parameters {
		if p.Kind > LongBinary || (p.Kind == Text || p.Kind == LongText) && !utf8.Valid(p.Data) {
			return Result{}, ErrProtocol
		}
		body.value(p.Kind)
		if p.Kind == Integer {
			body.value(p.Integer)
		} else if p.Kind != Null {
			body.data(p.Data)
		}
	}
	if body.err != nil || body.Len() > maxRequestBytes-64 {
		return Result{}, ErrProtocol
	}
	defer clear(body.Bytes())
	return s.apply(ctx, opExecute, body.Bytes())
}

func (s *Session) Fetch(ctx context.Context, cursor, page uint64) (Result, error) {
	if cursor == 0 {
		return Result{}, ErrProtocol
	}
	body := &encoder{}
	body.value(cursor)
	body.value(page)
	return s.apply(ctx, opFetch, body.Bytes())
}

func (s *Session) CloseCursor(ctx context.Context, cursor uint64) error {
	body := &encoder{}
	body.value(cursor)
	_, err := s.apply(ctx, opCloseCursor, body.Bytes())
	return err
}

func (s *Session) Begin(ctx context.Context) (Result, error)    { return s.apply(ctx, opBegin, nil) }
func (s *Session) Commit(ctx context.Context) (Result, error)   { return s.apply(ctx, opCommit, nil) }
func (s *Session) Rollback(ctx context.Context) (Result, error) { return s.apply(ctx, opRollback, nil) }
func (s *Session) Close(ctx context.Context) error {
	_, err := s.apply(ctx, opClose, nil)
	if s.closeTransport != nil {
		s.closeTransport()
	}
	return err
}

func (s *Session) apply(ctx context.Context, operation byte, body []byte) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Result{}, ErrLost
	}
	result, err := s.worker.call(ctx, operation, s.handle, s.revision, body)
	if result.Revision > 0 {
		s.revision = result.Revision
	}
	if operation == opClose && err == nil || err == ErrLost || err == ErrProtocol || result.Code != "" && !result.Known {
		s.closed = true
	}
	return result, err
}
