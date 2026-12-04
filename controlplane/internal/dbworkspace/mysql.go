package dbworkspace

import (
	"context"
	"crypto/tls"
	"database/sql"
	"net"
	"strconv"
	"time"

	"github.com/go-sql-driver/mysql"
)

func isMySQL(engine string) bool {
	return engine == "mysql" || engine == "mariadb"
}

// Build a connector rather than a DSN or globally registered dial/TLS name.
// A connection's credentials, TLS identity and gateway cannot affect another.
func (s *Service) openMySQL(ctx context.Context, c Connection, password string) (*sql.DB, error) {
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.DBName = c.Username, password, c.Database
	cfg.Net, cfg.Addr = "tcp", net.JoinHostPort(c.Address, strconv.Itoa(c.Port))
	cfg.Timeout = 5 * time.Second
	cfg.ReadTimeout, cfg.WriteTimeout = QueryTimeout, QueryTimeout
	cfg.MultiStatements = false
	cfg.AllowAllFiles = false
	cfg.AllowCleartextPasswords = false
	cfg.AllowFallbackToPlaintext = false
	cfg.RejectReadOnly = false // This option can replay writes after error 1290.
	cfg.ParseTime = false      // Preserve server text, including zero dates and decimals.
	// The parser and server must agree on quotes and backslash escapes. Each
	// automatic operation opens a new connection with this explicit session mode.
	cfg.Params = map[string]string{
		"sql_mode":        "'STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION'",
		"autocommit":      "1",
		"completion_type": "0", // A server default must not chain or release COMMIT.
	}
	cfg.Logger = mysqlQuietLogger{}
	switch c.TLSMode {
	case "verify-full", "require":
		cfg.TLS = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.Address, InsecureSkipVerify: c.TLSMode == "require"}
	case "disable":
	default:
		return nil, ErrInvalid
	}
	if s.gateway != nil {
		cfg.DialFunc = func(connectCtx context.Context, _, _ string) (net.Conn, error) {
			lifetime, cancel := context.WithCancel(ctx)
			stop := context.AfterFunc(connectCtx, cancel)
			conn, err := s.gateway.Dial(lifetime, c.actor, "database", c.ID, c.Address, c.Port)
			stop()
			if err != nil || connectCtx.Err() != nil {
				cancel()
				if conn != nil {
					_ = conn.Close()
				}
				if err != nil {
					return nil, err
				}
				return nil, connectCtx.Err()
			}
			return &gatewayConn{Conn: conn, cancel: cancel}, nil
		}
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, ErrInvalid
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	return db, nil
}

// Driver diagnostics may contain account/transport details. The owned result
// path returns bounded native errors; the driver must not log credentials.
type mysqlQuietLogger struct{}

func (mysqlQuietLogger) Print(...any) {}
