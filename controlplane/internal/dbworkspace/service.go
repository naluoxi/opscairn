// Package dbworkspace owns direct database access and manual SQL execution.
// It has no AI entry point and does not infer access from Host permissions.
package dbworkspace

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

var (
	ErrInvalid     = errors.New("数据库连接或 SQL 参数无效")
	ErrConflict    = errors.New("执行已消费、已过期或连接配置已变化，请刷新后重新准备")
	ErrUnavailable = errors.New("数据库服务不可用或未配置凭据主密钥")
	ErrRemote      = errors.New("数据库连接或操作失败")
	ErrBusy        = errors.New("数据库操作已达并发上限")
)

const (
	QueryTimeout      = 30 * time.Second
	MaxRows           = 500
	MaxBytes          = 2 * 1024 * 1024
	MaxCellBytes      = 64 * 1024
	MaxReadStatements = 32
)

type Connection struct {
	ID            idgen.ID   `json:"id"`
	Name          string     `json:"name"`
	Engine        string     `json:"engine"`
	Address       string     `json:"address"`
	Port          int        `json:"port"`
	Database      string     `json:"database"`
	Username      string     `json:"username"`
	TLSMode       string     `json:"tls_mode"`
	OracleMode    string     `json:"oracle_mode,omitempty"`
	OracleClient  string     `json:"oracle_client_profile,omitempty"`
	JDBCDriverID  string     `json:"jdbc_driver_id,omitempty"`
	SQLCapability string     `json:"sql_capability,omitempty"`
	Version       idgen.Long `json:"version"`
	CreatedAt     time.Time  `json:"created_at"`

	Access        authz.DatabaseAccess `json:"access"`
	credentialID  idgen.ID
	actor         *auth.User
	sessionHash   string
	conversation  idgen.ID
	direct        *directGrant
	executeAccess bool

	Gateway gateway.Path `json:"gateway"`
}

type Input struct {
	Name         string  `json:"name"`
	Engine       string  `json:"engine"`
	Address      string  `json:"address"`
	Port         int     `json:"port"`
	Database     string  `json:"database"`
	Username     string  `json:"username"`
	TLSMode      string  `json:"tls_mode"`
	Password     *string `json:"password"`
	OracleMode   string  `json:"oracle_mode,omitempty"`
	OracleClient string  `json:"oracle_client_profile,omitempty"`
	JDBCDriverID *string `json:"jdbc_driver_id,omitempty"`

	Gateway gateway.Path `json:"gateway"`
}

type running struct {
	transaction idgen.ID
	user        idgen.ID
	cancel      context.CancelFunc
}

type databaseGateway interface {
	Get(context.Context, string, idgen.ID) (gateway.Path, error)
	Save(context.Context, *sql.Tx, string, idgen.ID, gateway.Path, string, int) error
	Dial(context.Context, *auth.User, string, idgen.ID, string, int) (net.Conn, error)
	CheckDatabaseAdmission(context.Context, *auth.User, idgen.ID) error
}

type Service struct {
	gateway           databaseGateway
	db                *sql.DB
	ids               *idgen.Generator
	vault             *credential.Vault
	access            *authz.Service
	audit             *auth.Service
	mu                sync.Mutex
	active            map[idgen.ID]running
	transactions      map[idgen.ID]*transactionSession
	executionSessions map[idgen.ID]*ExecutionSession
	results           map[idgen.ID]cachedResult
	operations        chan struct{}
	jdbcDrivers       *jdbcworker.Store
	jdbcManual        JDBCManualConnector
	driverDownloads   chan struct{}
}

func New(db *sql.DB, ids *idgen.Generator, vault *credential.Vault, access *authz.Service, audit *auth.Service) *Service {
	return &Service{
		db:                db,
		ids:               ids,
		vault:             vault,
		access:            access,
		audit:             audit,
		active:            make(map[idgen.ID]running),
		transactions:      make(map[idgen.ID]*transactionSession),
		executionSessions: make(map[idgen.ID]*ExecutionSession),
		results:           make(map[idgen.ID]cachedResult),
		operations:        make(chan struct{}, 8),
		driverDownloads:   make(chan struct{}, 2),
	}
}

func (s *Service) WithGateway(service *gateway.Service) *Service {
	if service == nil {
		s.gateway = nil
	} else {
		s.gateway = service
	}
	return s
}

func (s *Service) checkGateway(ctx context.Context, c Connection) error {
	if s.gateway == nil {
		return nil
	}
	return s.gateway.CheckDatabaseAdmission(ctx, c.actor, c.ID)
}

// Keep the admission reason without returning driver or endpoint details.
func remoteError(err error) error {
	if errors.Is(err, agentapi.ErrAgentUpdating) {
		return agentapi.ErrAgentUpdating
	}
	return ErrRemote
}

func (s *Service) Enabled() bool {
	return s != nil && s.vault != nil && s.access != nil
}

func (s *Service) authorize(ctx context.Context, user *auth.User, id idgen.ID, execute bool) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	allowed, err := s.access.CanAccessDatabase(ctx, user, id, execute)
	if err != nil {
		return err
	}
	if !allowed {
		return authz.ErrDenied
	}
	return nil
}

const connectionColumns = "id,name,engine,address,port,database_name,username,tls_mode,version,created_at,credential_id,oracle_mode,oracle_client_profile,jdbc_driver_id"

type scanner interface{ Scan(...any) error }

func scanConnection(row scanner) (Connection, error) {
	var c Connection
	err := row.Scan(&c.ID, &c.Name, &c.Engine, &c.Address, &c.Port, &c.Database, &c.Username,
		&c.TLSMode, &c.Version, &c.CreatedAt, &c.credentialID, &c.OracleMode, &c.OracleClient, &c.JDBCDriverID)
	return c, err
}

func (s *Service) List(ctx context.Context, user *auth.User) ([]Connection, error) {
	items := []Connection{}
	if !s.Enabled() || user == nil || user.ID <= 0 {
		return items, authz.ErrDenied
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+connectionColumns+" FROM database_connections WHERE NOT archived ORDER BY id")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		item, err := scanConnection(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	visible := []Connection{}
	for _, item := range items {
		item.Access, err = s.access.DatabaseAccess(ctx, user, item.ID)
		if err != nil {
			return nil, err
		}
		if item.Access == authz.DatabaseNone {
			continue
		}
		if s.gateway != nil {
			item.Gateway, err = s.gateway.Get(ctx, "database", item.ID)
			if err != nil {
				return nil, err
			}
		}
		if item.JDBCDriverID != "" {
			item.SQLCapability = "unavailable"
			if s.jdbcManualEnabled(item) && s.jdbcDrivers != nil {
				if _, err := s.jdbcDrivers.Available(item.JDBCDriverID); err == nil {
					item.SQLCapability = "full"
				}
			}
		}
		visible = append(visible, item)
	}
	return visible, nil
}

func validInput(in Input) bool {
	return strings.TrimSpace(in.Name) != "" && len(in.Name) <= 120 &&
		validEngineInput(in) && in.Port > 0 && in.Port <= 65535 &&
		in.Address != "" && len(in.Address) <= 253 && !strings.ContainsAny(in.Address, "/\\\x00\r\n\t ?#@") &&
		in.Database != "" && len(in.Database) <= 128 && !strings.ContainsRune(in.Database, 0) &&
		in.Username != "" && len(in.Username) <= 128 && !strings.ContainsRune(in.Username, 0) &&
		(in.TLSMode == "verify-full" || in.TLSMode == "require" || in.TLSMode == "disable") &&
		(in.Password == nil || len(*in.Password) <= 8192)
}

var ErrReadOnlyEngineChange = errors.New("remove read-only grants before changing the Oracle engine")

func (s *Service) Save(ctx context.Context, actor *auth.User, id idgen.ID, in Input) (idgen.ID, error) {
	return s.save(ctx, actor, id, in, nil)
}

// Register is create-only. Recheck the tool grant and duplicates while the
// administrator transaction serializes changes to the inventory.
func (s *Service) Register(ctx context.Context, actor *auth.User, in Input, check func(context.Context, *sql.Tx) error) (idgen.ID, error) {
	if check == nil {
		return 0, authz.ErrDenied
	}
	return s.save(ctx, actor, 0, in, check)
}

func (s *Service) save(ctx context.Context, actor *auth.User, id idgen.ID, in Input, check func(context.Context, *sql.Tx) error) (saved idgen.ID, operationErr error) {
	if in.Engine == "oracle" && in.OracleMode == "" {
		in.OracleMode = "thin"
	}
	action := "database.connection.save"
	requestedID := id
	detail := connectionAudit(actor, Connection{ID: id}, "succeeded")
	detail.ChangeKind = "connection_updated"
	if id == 0 {
		detail.ChangeKind = "created"
	} else if in.Password != nil {
		action, detail.ChangeKind = "database.connection.credential.replace", "credential_replaced"
	}
	commitAttempted := false
	var oldCredential idgen.ID
	var oldVersion idgen.Long
	var oldName, oldUsername, oldDatabase string
	defer func() {
		if operationErr != nil && !commitAttempted {
			// A rolled-back update did not publish its tentative new version or
			// credential. Attribute failure to the captured original binding.
			detail.ConnectionID, detail.CredentialID = requestedID, oldCredential
			detail.ConnectionVersion, detail.PreviousCredentialID = oldVersion, 0
			detail.ResourceName, detail.PreviousResourceName = oldName, ""
			detail.ConnectionName, detail.AuthenticationUsername = oldName, oldUsername
			detail.ResourceContext = ""
			if oldUsername != "" || oldDatabase != "" {
				detail.ResourceContext = oldUsername + "@" + oldDatabase
			}
		}
		operationErr = s.recordChangeFailure(actor, action, detail, commitAttempted, operationErr)
	}()
	if !s.Enabled() {
		return 0, ErrUnavailable
	}
	if !validInput(in) || (id == 0 && in.Password == nil) {
		return 0, ErrInvalid
	}
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if check != nil {
		if err := check(ctx, tx); err != nil {
			return 0, err
		}
	}

	driverID := ""
	if id != 0 {
		var oldEngine string
		if err := tx.QueryRowContext(ctx, "SELECT credential_id,version,name,username,database_name,jdbc_driver_id,engine FROM database_connections WHERE id=$1 AND NOT archived FOR UPDATE", id).Scan(&oldCredential, &oldVersion, &oldName, &oldUsername, &oldDatabase, &driverID, &oldEngine); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return 0, authz.ErrNotFound
			}
			return 0, err
		}
		if (oldEngine == "oracle") != (in.Engine == "oracle") {
			// Changing the engine cannot activate or silently ignore a read-only grant.
			var hasReadOnly bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM database_grants WHERE connection_id=$1 AND NOT execute_sql)", id).Scan(&hasReadOnly); err != nil {
				return 0, err
			}
			if hasReadOnly {
				return 0, ErrReadOnlyEngineChange
			}
		}
	}
	// Older clients omit this field. Preserve the original release rather than
	// silently switching that saved connection back to another driver.
	if in.JDBCDriverID != nil {
		driverID = *in.JDBCDriverID
	}
	if driverID != "" {
		if _, err := selectedJDBCRelease(in.Engine, driverID); err != nil {
			return 0, err
		}
		if s.jdbcDrivers == nil {
			return 0, ErrUnavailable
		}
		if _, err := s.jdbcDrivers.Available(driverID); err != nil {
			return 0, err
		}
	}
	if in.Password != nil {
		detail.PreviousCredentialID = oldCredential
	}
	secretID := oldCredential
	if in.Password != nil {
		secretID = s.ids.NewID()
		encrypted := s.vault.Seal("database:"+fmt.Sprint(secretID), []byte(*in.Password))
		if _, err := tx.ExecContext(ctx, "INSERT INTO database_credentials(id,ciphertext) VALUES($1,$2)", secretID, encrypted); err != nil {
			return 0, err
		}
	}
	if id == 0 {
		id = s.ids.NewID()
		err = tx.QueryRowContext(ctx, `INSERT INTO database_connections(id,name,engine,address,port,database_name,username,tls_mode,credential_id,oracle_mode,oracle_client_profile,jdbc_driver_id)
            VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING version`, id, strings.TrimSpace(in.Name), in.Engine, in.Address, in.Port, in.Database, in.Username, in.TLSMode, secretID, in.OracleMode, in.OracleClient, driverID).Scan(&detail.ConnectionVersion)
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE database_connections SET name=$2,engine=$3,address=$4,port=$5,database_name=$6,
            username=$7,tls_mode=$8,credential_id=$9,oracle_mode=$10,oracle_client_profile=$11,jdbc_driver_id=$12,version=version+1 WHERE id=$1 RETURNING version`,
			id, strings.TrimSpace(in.Name), in.Engine, in.Address, in.Port, in.Database, in.Username, in.TLSMode, secretID, in.OracleMode, in.OracleClient, driverID).Scan(&detail.ConnectionVersion)
	}
	if err != nil {
		return 0, err
	}
	if s.gateway != nil {
		if err := s.gateway.Save(ctx, tx, "database", id, in.Gateway, in.Address, in.Port); err != nil {
			return 0, err
		}
	} else if !in.Gateway.Direct() {
		return 0, ErrInvalid
	}
	if oldCredential != 0 && oldCredential != secretID {
		if _, err := tx.ExecContext(ctx, "DELETE FROM database_credentials WHERE id=$1", oldCredential); err != nil {
			return 0, err
		}
	}
	detail.ConnectionID, detail.CredentialID = id, secretID
	detail.ResourceName, detail.ResourceContext = strings.TrimSpace(in.Name), in.Username+"@"+in.Database
	detail.ConnectionName, detail.AuthenticationUsername = detail.ResourceName, in.Username
	if oldName != "" && oldName != detail.ResourceName {
		detail.PreviousResourceName = oldName
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, action, fmt.Sprint(id), detail); err != nil {
		return 0, err
	}
	commitAttempted = true
	return id, tx.Commit()
}

func (s *Service) Archive(ctx context.Context, actor *auth.User, id idgen.ID) (operationErr error) {
	detail := connectionAudit(actor, Connection{ID: id}, "succeeded")
	detail.ChangeKind = "archive"
	commitAttempted := false
	defer func() {
		if operationErr != nil && !commitAttempted && detail.ConnectionVersion > 0 {
			detail.ConnectionVersion--
		}
		operationErr = s.recordChangeFailure(actor, "database.connection.archive", detail, commitAttempted, operationErr)
	}()
	if !s.Enabled() {
		return ErrUnavailable
	}
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var username, database string
	err = tx.QueryRowContext(ctx, "UPDATE database_connections SET archived=true,version=version+1 WHERE id=$1 AND NOT archived RETURNING credential_id,version,name,username,database_name", id).Scan(&detail.CredentialID, &detail.ConnectionVersion, &detail.ResourceName, &username, &database)
	if err == nil {
		detail.ResourceContext = username + "@" + database
		detail.ConnectionName, detail.AuthenticationUsername = detail.ResourceName, username
	}
	if errors.Is(err, sql.ErrNoRows) {
		return authz.ErrNotFound
	}
	if err != nil {
		return err
	}
	if s.gateway != nil {
		if _, err := tx.ExecContext(ctx, "DELETE FROM gateway_paths WHERE database_target_id=$1", id); err != nil {
			return err
		}
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "database.connection.archive", fmt.Sprint(id), detail); err != nil {
		return err
	}
	commitAttempted = true
	return tx.Commit()
}

func (s *Service) connection(ctx context.Context, user *auth.User, id idgen.ID, execute bool) (Connection, error) {
	if !s.Enabled() {
		return Connection{}, ErrUnavailable
	}
	level, err := s.access.DatabaseAccess(ctx, user, id)
	if err != nil {
		return Connection{}, err
	}
	if level != authz.DatabaseReadWrite && (execute || level != authz.DatabaseReadOnly) {
		return Connection{}, authz.ErrDenied
	}
	c, err := scanConnection(s.db.QueryRowContext(ctx, "SELECT "+connectionColumns+" FROM database_connections WHERE id=$1 AND NOT archived", id))
	c.actor, c.Access = user, level
	if err == nil && c.JDBCDriverID != "" && !s.jdbcManualEnabled(c) {
		// Do not silently use a native driver for a connection explicitly pinned
		// to JDBC. Only explicitly installed product adapters can admit it.
		return Connection{}, ErrJDBCAdmission
	}
	return c, err
}

// Each operation gets a fresh pool with one connection. Session state and
// transactions cannot leak to another user, and disconnect is never retried.
func (s *Service) open(ctx context.Context, c Connection) (*sql.DB, error) {
	if c.JDBCDriverID != "" {
		if c.Engine == "postgres" || isMySQL(c.Engine) || c.Engine == "oracle" {
			return s.openJDBCSQL(ctx, c)
		}
		return nil, ErrJDBCAdmission
	}
	if c.Engine == "oracle" {
		// The native driver source was retired. Oracle stays unavailable until
		// its JDBC product transport is implemented and verified.
		return nil, ErrQueryCapability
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
	if isMySQL(c.Engine) {
		return s.openMySQL(ctx, c, string(plain))
	}
	if c.Engine != "postgres" {
		return nil, ErrInvalid
	}
	cfg, err := pgx.ParseConfig("host=localhost sslmode=" + c.TLSMode)
	if err != nil {
		return nil, ErrInvalid
	}
	cfg.Host, cfg.Port = c.Address, uint16(c.Port)
	cfg.User, cfg.Password, cfg.Database = c.Username, string(plain), c.Database
	cfg.ConnectTimeout = 5 * time.Second
	cfg.RuntimeParams = map[string]string{"application_name": "opscairn-workspace", "statement_timeout": "30000"}
	cfg.Fallbacks = nil
	if cfg.TLSConfig != nil {
		cfg.TLSConfig.ServerName = c.Address
		if c.TLSMode == "require" {
			// Explicit user choice: encryption is mandatory, but peer identity
			// is not verified. Do not inherit pgx's optional root-cert callback.
			cfg.TLSConfig.InsecureSkipVerify = true
			cfg.TLSConfig.VerifyConnection = nil
			cfg.TLSConfig.VerifyPeerCertificate = nil
		}
	}
	if s.gateway != nil {
		// Respect pgx's connection deadline during admission, then detach it:
		// pgx cancels this short context as soon as setup finishes. The query
		// context and explicit Close continue owning the established flow.
		cfg.DialFunc = func(connectCtx context.Context, network, address string) (net.Conn, error) {
			lifetime, cancel := context.WithCancel(ctx)
			stop := context.AfterFunc(connectCtx, cancel)
			conn, err := s.gateway.Dial(lifetime, c.actor, "database", c.ID, c.Address, c.Port)
			stop()
			if err != nil || connectCtx.Err() != nil {
				cancel()
				if conn != nil {
					conn.Close()
				}
				if err != nil {
					return nil, err
				}
				return nil, connectCtx.Err()
			}
			return &gatewayConn{Conn: conn, cancel: cancel}, nil
		}
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	return db, nil
}

func (s *Service) slot(ctx context.Context) (func(), error) {
	select {
	case s.operations <- struct{}{}:
		return func() { <-s.operations }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
		return nil, ErrBusy
	}
}

func (s *Service) Test(ctx context.Context, actor *auth.User, id idgen.ID) error {
	_, err := s.TestForSession(ctx, actor, "", id)
	return err
}

func (s *Service) TestForSession(ctx context.Context, actor *auth.User, token string, id idgen.ID) (ConnectionTest, error) {
	return s.testConnection(ctx, actor, token, id, nil)
}

// TestRegistration only probes a newly created, unmodified connection. The
// original grant must still authorize this operation, including gateway dials.
func (s *Service) TestRegistration(ctx context.Context, actor *auth.User, id idgen.ID, check func(context.Context) error) (ConnectionTest, error) {
	return s.testConnection(ctx, actor, "", id, &directGrant{check: check})
}

func (s *Service) testConnection(ctx context.Context, actor *auth.User, token string, id idgen.ID, grant *directGrant) (ConnectionTest, error) {
	if !s.Enabled() {
		return ConnectionTest{}, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	admin, err := s.access.IsAdmin(ctx, actor)
	if err != nil || !admin {
		return ConnectionTest{}, authz.ErrDenied
	}
	c, err := s.connection(ctx, actor, id, false)
	if err != nil {
		return ConnectionTest{}, err
	}
	if c.JDBCDriverID != "" && c.Engine != "postgres" && !isMySQL(c.Engine) && !(c.Engine == "oracle" && c.OracleMode == "thin") {
		return ConnectionTest{}, ErrJDBCAdmission
	}
	c.bindExecution(token, grant, false)
	if grant != nil && c.Version != 1 {
		return ConnectionTest{}, ErrConflict
	}
	if (grant != nil || c.JDBCDriverID != "") && !s.validConnection(ctx, actor, c) {
		return ConnectionTest{}, ErrConflict
	}
	release, err := s.slot(ctx)
	if err != nil {
		return ConnectionTest{}, err
	}
	defer release()
	if err := s.audit.AuditEvent(ctx, actor.Username, "database.connection.test", fmt.Sprint(id), connectionAudit(actor, c, "requested")); err != nil {
		return ConnectionTest{}, err
	}
	var version string
	if c.JDBCDriverID != "" {
		statement := "SELECT 1"
		if c.Engine == "oracle" {
			statement = "SELECT 1 FROM SYS.DUAL"
		}
		result, err := s.jdbcMetadata(ctx, c, statement, nil, true)
		if err != nil {
			return ConnectionTest{}, remoteError(err)
		}
		version = result.ServerVersion
	} else {
		db, err := s.open(ctx, c)
		if err != nil {
			return ConnectionTest{}, remoteError(err)
		}
		defer db.Close()
		conn, err := db.Conn(ctx)
		if err != nil {
			return ConnectionTest{}, remoteError(err)
		}
		defer conn.Close()
		if err := conn.PingContext(ctx); err != nil {
			return ConnectionTest{}, ErrRemote
		}
		if c.Engine == "postgres" {
			_ = conn.Raw(func(driverConn any) error {
				if pg, ok := driverConn.(*stdlib.Conn); ok {
					version = pg.Conn().PgConn().ParameterStatus("server_version")
				}
				return nil
			})
		} else if isMySQL(c.Engine) {
			// A working connection can lack permission to read its version.
			_ = conn.QueryRowContext(ctx, "SELECT VERSION()").Scan(&version)
		}
	}
	if (grant != nil || token != "") && !s.validConnection(ctx, actor, c) {
		return ConnectionTest{}, ErrConflict
	}
	return ConnectionTest{OK: true, ServerVersion: publicServerVersion(version)}, nil
}

// Closing a pgx transport also releases its detached gateway lifetime.
type gatewayConn struct {
	net.Conn
	cancel context.CancelFunc
}

func (c *gatewayConn) Close() error {
	c.cancel()
	return c.Conn.Close()
}
