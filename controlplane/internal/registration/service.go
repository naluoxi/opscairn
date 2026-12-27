// Package registration implements create-only administrative tools. Model and
// MCP calls pass the same validated arguments and use the normal audited stores.
package registration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

type Service struct {
	db        *sql.DB
	access    *authz.Service
	hosts     *inventory.Store
	ssh       *sshaccess.Service
	databases *dbworkspace.Service
}

func New(db *sql.DB, access *authz.Service, hosts *inventory.Store, ssh *sshaccess.Service, databases *dbworkspace.Service) *Service {
	return &Service{db: db, access: access, hosts: hosts, ssh: ssh, databases: databases}
}

// Access is per-call. Check verifies the originating session or OAuth grant.
// CheckTx locks and revalidates it for a create, after any network probe.
// AllowsHost further restricts selected hosts and gateways for MCP.
type Access struct {
	Check      func(context.Context) error
	CheckTx    func(context.Context, *sql.Tx) error
	AllowsHost func(idgen.ID) bool
}

type fields = map[string]any

func result(data any, refs ...aitools.Ref) (aitools.Outcome, error) {
	encoded, err := json.Marshal(data)
	if err != nil || len(encoded) > aitools.MaxResultBytes {
		return aitools.Outcome{}, aitools.ErrResultTooLarge
	}
	return aitools.Outcome{Data: encoded, Refs: refs}, nil
}

func failure(code, message string) (aitools.Outcome, error) {
	out, err := result(fields{"error": fields{"code": code, "message": message}})
	out.Failed = true
	out.Stop = code == "outcome_unknown"
	return out, err
}

var errDuplicate = errors.New("registration already exists")

func failed(err error, uncertain bool) (aitools.Outcome, error) {
	switch {
	case uncertain:
		return failure("outcome_unknown", "Check the current state before retrying. The write may have completed.")
	case errors.Is(err, authz.ErrDenied), errors.Is(err, aitools.ErrContextRevoked), errors.Is(err, sshaccess.ErrDenied):
		return aitools.Outcome{}, aitools.ErrContextRevoked
	case errors.Is(err, errDuplicate), errors.Is(err, inventory.ErrConflict):
		return failure("already_exists", "A matching entry already exists. Inspect it before making changes.")
	case errors.Is(err, inventory.ErrNotFound), errors.Is(err, sshaccess.ErrNotFound), errors.Is(err, authz.ErrNotFound):
		return failure("not_found", "The selected resource was not found.")
	case errors.Is(err, gateway.ErrInvalid):
		return failure("invalid_gateway", "Select one direct gateway and an explicit target IP address.")
	case errors.Is(err, sshaccess.ErrInvalid), errors.Is(err, dbworkspace.ErrInvalid), errors.Is(err, inventory.ErrInvalid):
		return aitools.Outcome{}, aitools.ErrInvalid
	case errors.Is(err, auth.ErrAuditUnavailable):
		return failure("audit_unavailable", "The audit service is unavailable.")
	case errors.Is(err, dbworkspace.ErrUnavailable):
		return failure("service_unavailable", "The database service or driver store is unavailable.")
	}
	return failure("registration_failed", "The operation failed. Check the target and configuration before retrying.")
}

func testStatus(err error) string {
	if err != nil {
		return "failed"
	}
	return "passed"
}

// SSHKeyIdentity resolves the account for approval without opening the vault.
// The username and key of a managed credential are immutable.
func (s *Service) SSHKeyIdentity(ctx context.Context, actor *auth.User, id string) (name, username string, err error) {
	if admin, err := s.access.IsAdmin(ctx, actor); err != nil || !admin {
		return "", "", aitools.ErrContextRevoked
	}
	err = s.db.QueryRowContext(ctx, "SELECT name,username FROM credentials WHERE id=$1 AND shared AND kind='ssh_private_key'", id).Scan(&name, &username)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", aitools.ErrInvalid
	}
	return name, username, err
}

func (s *Service) Execute(ctx context.Context, actor *auth.User, call aitools.Call, access Access) (aitools.Outcome, error) {
	check := func(ctx context.Context) error {
		if s == nil || s.access == nil || access.Check == nil || access.Check(ctx) != nil {
			return authz.ErrDenied
		}
		if admin, err := s.access.IsAdmin(ctx, actor); err != nil || !admin {
			return authz.ErrDenied
		}
		return nil
	}
	if check(ctx) != nil {
		return aitools.Outcome{}, aitools.ErrContextRevoked
	}
	a, err := decode(call, false)
	if err != nil {
		return aitools.Outcome{}, err
	}
	if access.AllowsHost != nil {
		if a.hostID != 0 && !access.AllowsHost(a.hostID) {
			return aitools.Outcome{}, aitools.ErrContextRevoked
		}
		host := a.gateway.Agent
		if a.gateway.SSH != 0 {
			if err := s.db.QueryRowContext(ctx, "SELECT host_id FROM ssh_connections WHERE id=$1", a.gateway.SSH).Scan(&host); err != nil {
				return aitools.Outcome{}, aitools.ErrContextRevoked
			}
		}
		if host != 0 && !access.AllowsHost(host) {
			return aitools.Outcome{}, aitools.ErrContextRevoked
		}
	}
	// Each create path already holds the administrator transaction lock. Check
	// the initiating session or MCP grant in that transaction, then reject a
	// duplicate without disclosing any existing resource IDs.
	guard := func(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
		if access.CheckTx == nil || access.CheckTx(ctx, tx) != nil {
			return authz.ErrDenied
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, query, args...).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return errDuplicate
		}
		return nil
	}
	switch call.Name {
	case aitools.AssetCreateTool:
		input := inventory.HostInput{Name: a.name, Address: a.address, Description: a.description}
		if a.groupID != 0 {
			input.GroupID = &a.groupID
		}
		id, err := s.hosts.RegisterHost(ctx, actor, input, func(ctx context.Context, tx *sql.Tx) error {
			return guard(ctx, tx, `SELECT EXISTS(SELECT 1 FROM hosts WHERE removed_at IS NULL
 AND (lower(name)=lower($1) OR lower(address)=lower($2)))`, a.name, a.address)
		})
		if err != nil {
			return failed(err, id != 0)
		}
		return result(fields{"status": "created", "host_id": id}, aitools.Ref{Kind: "host", ID: id})
	case aitools.CredentialGenerateSSHKeyTool:
		key, err := s.ssh.GenerateSSHKey(ctx, actor, a.name, a.username, a.algorithm, func(ctx context.Context, tx *sql.Tx) error {
			return guard(ctx, tx, `SELECT EXISTS(SELECT 1 FROM credentials WHERE shared AND lower(name)=lower($1) AND username=$2 AND kind='ssh_private_key')`, a.name, a.username)
		})
		if err != nil {
			return failed(err, key.CredentialID != 0)
		}
		return result(key)
	case aitools.CredentialListTool:
		// Stay within the tool result budget even with escaped UTF-8 metadata.
		const pageSize = 25
		credentials, err := s.ssh.CredentialPage(ctx, actor, int(a.offset), pageSize+1)
		if err != nil {
			return failed(err, false)
		}
		page := fields{}
		if len(credentials) > pageSize {
			page["next_offset"] = a.offset + pageSize
			credentials = credentials[:pageSize]
		}
		items := make([]fields, 0, len(credentials))
		for _, v := range credentials {
			items = append(items, fields{"credential_id": v.ID, "name": v.Name, "username": v.Username, "kind": v.Kind})
		}
		page["credentials"] = items
		return result(page)
	case aitools.CredentialGetPublicKeyTool:
		key, err := s.ssh.CredentialPublicKey(ctx, actor, a.credentialID)
		if err != nil {
			return failed(err, false)
		}
		return result(key)
	case aitools.AssetAddSSHConnectionTool:
		req := sshaccess.CreateRequest{Name: a.name, Address: a.address, Port: a.port, Username: a.username, Password: a.password, CredentialID: a.credentialID, Gateway: a.gateway}
		c, err := s.ssh.Register(ctx, actor, a.hostID, req, func(ctx context.Context, tx *sql.Tx, username string) error {
			return guard(ctx, tx, `SELECT EXISTS(SELECT 1 FROM ssh_connections c LEFT JOIN gateway_paths p ON p.ssh_target_id=c.id
 WHERE c.host_id=$1 AND (lower(c.name)=lower($2) OR (lower(c.address)=lower($3) AND c.port=$4 AND c.username=$5
 AND COALESCE(p.ssh_gateway_id,0)=$6 AND COALESCE(p.agent_gateway_host_id,0)=$7)))`,
				a.hostID, a.name, a.address, a.port, username, a.gateway.SSH, a.gateway.Agent)
		})
		if err != nil {
			return failed(err, c != nil)
		}
		err = s.ssh.TestRegistration(ctx, actor, *c, check)
		return result(fields{"status": "created", "host_id": a.hostID, "connection_id": c.ID, "credential_id": c.CredentialID, "test_status": testStatus(err)}, aitools.Ref{Kind: "host", ID: a.hostID})
	case aitools.DatabaseListDriversTool:
		return s.listDrivers(ctx, actor, a.engine)
	case aitools.DatabaseInstallDriverTool:
		if err := s.databases.InstallAuthorizedJDBCDriver(ctx, actor, a.driverID, check); err != nil {
			return failed(err, errors.Is(err, auth.ErrAuditUnavailable))
		}
		return result(fields{"status": "installed", "driver_id": a.driverID})
	case aitools.DatabaseCreateConnectionTool:
		driver, err := s.driver(ctx, actor, a.engine, a.driverID)
		if errors.Is(err, errDriver) {
			return failure("driver_unavailable", "Select an installed executable driver for this engine with database_list_drivers. Installation requires separate authorization.")
		}
		if err != nil {
			return failed(err, false)
		}
		input := dbworkspace.Input{Name: a.name, Address: a.address, Port: a.port, Username: a.username, Password: &a.password, Gateway: a.gateway, Engine: a.engine, Database: a.database, TLSMode: a.tlsMode, JDBCDriverID: &driver}
		id, err := s.databases.Register(ctx, actor, input, func(ctx context.Context, tx *sql.Tx) error {
			return guard(ctx, tx, `SELECT EXISTS(SELECT 1 FROM database_connections c LEFT JOIN gateway_paths p ON p.database_target_id=c.id
 WHERE NOT c.archived AND (lower(c.name)=lower($1) OR (lower(c.address)=lower($2) AND c.port=$3 AND c.username=$4 AND c.engine=$5 AND c.database_name=$6
 AND COALESCE(p.ssh_gateway_id,0)=$7 AND COALESCE(p.agent_gateway_host_id,0)=$8)))`,
				a.name, a.address, a.port, a.username, a.engine, a.database, a.gateway.SSH, a.gateway.Agent)
		})
		if err != nil {
			return failed(err, id != 0)
		}
		_, err = s.databases.TestRegistration(ctx, actor, id, check)
		if driver == "" {
			driver = "builtin"
		}
		return result(fields{"status": "created", "database_id": id, "jdbc_driver_id": driver, "test_status": testStatus(err)}, aitools.Ref{Kind: "database", ID: id})
	}
	return aitools.Outcome{}, aitools.ErrInvalid
}

var errDriver = errors.New("driver unavailable")

func (s *Service) listDrivers(ctx context.Context, actor *auth.User, engine string) (aitools.Outcome, error) {
	drivers, err := s.databases.JDBCDrivers(ctx, actor)
	if err != nil {
		return failed(err, false)
	}
	items := make([]dbworkspace.JDBCDriver, 0, len(drivers)+3)
	for _, name := range []string{"postgres", "mysql", "mariadb"} {
		if engine == "" || name == engine {
			items = append(items, dbworkspace.JDBCDriver{ID: "builtin", Engine: name, Status: "installed", Executable: true, Licenses: []string{}})
		}
	}
	for _, d := range drivers {
		if engine == "" || d.Engine == engine {
			items = append(items, d)
		}
	}
	return result(fields{"drivers": items})
}

// The empty stored driver ID selects a native driver. Never fall back after an
// explicit selection. For engines whose persistent sessions require JDBC,
// prefer an already installed executable package, without installing one.
func (s *Service) driver(ctx context.Context, actor *auth.User, engine, requested string) (string, error) {
	if requested == "builtin" || (requested == "" && engine == "postgres") {
		if engine == "oracle" {
			return "", errDriver
		}
		return "", nil
	}
	drivers, err := s.databases.JDBCDrivers(ctx, actor)
	if err != nil {
		return "", err
	}
	for _, d := range drivers {
		if d.Engine == engine && d.Status == "installed" && d.Executable && (requested == "" || requested == d.ID) {
			return d.ID, nil
		}
	}
	if requested == "" && engine != "oracle" {
		return "", nil
	}
	return "", errDriver
}
