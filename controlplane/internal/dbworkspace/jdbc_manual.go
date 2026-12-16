package dbworkspace

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

// JDBCManualConnector is a trusted deployment adapter, never an HTTP/model
// parameter. It must bind all primary and cancellation connections to the
// saved resource, gateway and TLS identity for the supplied lifetime. Service
// still owns ACL/login/revision checks, exact confirmation, leases and audit.
type JDBCManualConnector interface {
	OpenManual(context.Context, context.Context, *auth.User, Connection, string) (*jdbcworker.Session, error)
}

type gatewayJDBCManualConnector struct {
	service *Service
	runtime *jdbcworker.Runtime
}

// WithJDBCRuntime installs the supported JDBC product transports. Both the
// main socket and driver cancellation sockets traverse the same saved resource
// admission; Java never receives authority to choose a network destination.
func (s *Service) WithJDBCRuntime(runtime *jdbcworker.Runtime) *Service {
	if runtime != nil && s.gateway != nil {
		s.jdbcManual = &gatewayJDBCManualConnector{service: s, runtime: runtime}
	}
	return s
}

func (g *gatewayJDBCManualConnector) OpenManual(ctx, lifetime context.Context, actor *auth.User, c Connection, password string) (*jdbcworker.Session, error) {
	if actor == nil || c.ID <= 0 || c.Version <= 0 || c.sessionHash == "" || !g.service.jdbcManualEnabled(c) {
		return nil, ErrJDBCAdmission
	}
	// The JDBC bridge closes its socket on dial failure. Keep the original
	// denial for this open only, never for errors on an established session.
	var updating atomic.Bool
	dial := func(flow context.Context) (net.Conn, error) {
		if !g.service.valid(flow, actor, c.ID, c.Version, c.sessionHash, c.executeAccess) {
			return nil, ErrConflict
		}
		conn, err := g.service.gateway.Dial(flow, actor, "database", c.ID, c.Address, c.Port)
		if err != nil {
			if errors.Is(err, agentapi.ErrAgentUpdating) {
				updating.Store(true)
			}
			return nil, err
		}
		if !g.service.valid(flow, actor, c.ID, c.Version, c.sessionHash, c.executeAccess) || flow.Err() != nil {
			conn.Close()
			return nil, ErrConflict
		}
		return conn, nil
	}
	session, err := g.runtime.OpenAuthorized(ctx, lifetime, c.JDBCDriverID, jdbcworker.OpenOptions{
		Engine: c.Engine, Host: c.Address, Port: c.Port, Database: c.Database,
		Username: c.Username, Password: password, TLSMode: c.TLSMode,
	}, dial)
	if err != nil && updating.Load() {
		return nil, agentapi.ErrAgentUpdating
	}
	return session, err
}

func (s *Service) WithJDBCManualConnector(connector JDBCManualConnector) *Service {
	s.jdbcManual = connector
	return s
}

func (s *Service) jdbcManualEnabled(c Connection) bool {
	engine := isMySQL(c.Engine) || c.Engine == "oracle" && c.OracleMode == "thin" || c.Engine == "postgres"
	return s.jdbcManual != nil && engine && c.JDBCDriverID != ""
}

func (s *Service) openJDBCManual(ctx, lifetime context.Context, c Connection) (*jdbcworker.Session, error) {
	if !s.jdbcManualEnabled(c) {
		return nil, ErrJDBCAdmission
	}
	if _, err := selectedJDBCRelease(c.Engine, c.JDBCDriverID); err != nil {
		return nil, err
	}
	var encrypted []byte
	if err := s.db.QueryRowContext(ctx, "SELECT ciphertext FROM database_credentials WHERE id=$1", c.credentialID).Scan(&encrypted); err != nil {
		return nil, err
	}
	plain, err := s.vault.Open("database:"+fmt.Sprint(c.credentialID), encrypted)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	session, err := s.jdbcManual.OpenManual(ctx, lifetime, c.actor, c, string(plain))
	if err == nil && session == nil {
		return nil, ErrUnavailable
	}
	return session, err
}

func (item *transactionSession) mysqlSettings(ctx context.Context) (mysqlObservedSettings, error) {
	if item.jdbc == nil {
		return mysqlSessionSettings(ctx, item.conn)
	}
	return mysqlJDBCSettings(ctx, item.jdbc)
}

func mysqlJDBCSettings(ctx context.Context, session *jdbcworker.Session) (mysqlObservedSettings, error) {
	result, err := session.Execute(ctx, mysqlSettingsSQL, nil, jdbcworker.Limits{Rows: 8, CellBytes: 128, ResultBytes: 4096})
	if err != nil {
		return mysqlObservedSettings{}, err
	}
	if result.MoreRows || len(result.Columns) != 2 {
		return mysqlObservedSettings{}, ErrQueryCapability
	}
	var values [][2]string
	for _, row := range result.Rows {
		if len(row) != 2 {
			return mysqlObservedSettings{}, ErrQueryCapability
		}
		for _, cell := range row {
			if cell.Kind != jdbcworker.Text || cell.ReadError || cell.Truncated {
				return mysqlObservedSettings{}, ErrQueryCapability
			}
		}
		values = append(values, [2]string{string(row[0].Data), string(row[1].Data)})
	}
	settings, err := parseMySQLSettings(values)
	settings.NativeState = mysqlJDBCTransactionState(result.TransactionState)
	return settings, err
}

func mysqlJDBCResult(ctx context.Context, session *jdbcworker.Session, node ast.StmtNode, budget *resultBudget) (result Result, err error) {
	started := time.Now()
	defer func() {
		result.StatementSQL = node.OriginalText()
		result.StatementLabel = mysqlStatementLabel(node)
		result.StatementCount = 1
		result.StartedAt = started.UTC().Format(time.RFC3339Nano)
		result.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		result.ElapsedMS = int(time.Since(started).Milliseconds())
		if err != nil {
			mysqlError(&result, err)
		}
	}()
	native, runErr := session.Execute(ctx, node.OriginalText(), nil, jdbcworker.Limits{})
	result, err = collectJDBC(native, budget)
	result.TransactionState = mysqlJDBCTransactionState(native.TransactionState)
	if runErr != nil {
		err = runErr
		result.TransactionState = "unknown"
	}
	if result.Affected < 0 {
		// JDBC -1 means no update count was reported, including native SQL
		// errors. It must not subtract from the completed-DML statistic.
		result.Affected = 0
	}
	if mysqlReturnsRows(node) {
		result.Affected = 0
	} else {
		result.CommandTag = mysqlCommandLabel(node)
		if result.Affected >= 0 {
			result.UpdatedRows = strconv.FormatInt(int64(result.Affected), 10)
		}
	}
	return result, err
}

func mysqlJDBCTransactionState(state string) string {
	switch state {
	case "OPEN":
		return "active"
	case "IDLE":
		return "idle"
	default:
		return "unknown"
	}
}
