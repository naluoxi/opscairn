package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/ailibrary"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"github.com/naluoxi/opscairn/proto/execution"
)

var ErrOutcomeUnknown = errors.New("未取得执行结果")

var ErrExecution = errors.New("执行会话、批准或参数已失效")
var ErrPending = errors.New("执行未获得批准")

type ExecutionRequest struct {
	*WorkspaceArguments
	AgentID           string   `json:"agent_id,omitempty"`
	LibraryName       string   `json:"library_name,omitempty"`
	LibraryOriginHost idgen.ID `json:"library_origin_host,omitempty"`
	LibraryID         idgen.ID `json:"library_id,omitempty"`

	Registration   *RegistrationPreview         `json:"registration,omitempty"`
	PersonalSource *fileaccess.PersonalSnapshot `json:"personal_source,omitempty"`
	PersonalCopy   *fileaccess.PersonalCopy     `json:"personal_copy,omitempty"`
	ExecutionID    idgen.ID                     `json:"execution_id,omitempty"`
	SessionID      idgen.ID                     `json:"session_id,omitempty"`
	Transport      string                       `json:"transport,omitempty"`
	HostID         idgen.ID                     `json:"host_id,omitempty"`
	ConnectionID   idgen.ID                     `json:"connection_id,omitempty"`
	DatabaseID     idgen.ID                     `json:"database_id,omitempty"`
	CWD            string                       `json:"cwd,omitempty"`
	Background     bool                         `json:"background,omitempty"`
	Wait           *bool                        `json:"wait,omitempty"`
	Command        string                       `json:"command,omitempty"`
	SQL            string                       `json:"sql,omitempty"`
	Description    string                       `json:"description,omitempty"`
	Reason         string                       `json:"reason,omitempty"`
	Path           string                       `json:"path,omitempty"`
	SnapshotID     idgen.ID                     `json:"snapshot_id,omitempty"`
	Content        string                       `json:"content,omitempty"`
	OldString      *string                      `json:"old_string,omitempty"`
	NewString      *string                      `json:"new_string,omitempty"`
	ReplaceAll     *bool                        `json:"replace_all,omitempty"`
	InputRef       idgen.ID                     `json:"private_input_ref,omitempty"`
	InputPurpose   string                       `json:"input_purpose,omitempty"`
	PrivateOutput  bool                         `json:"private_output,omitempty"`
	CredentialRef  idgen.ID                     `json:"credential_ref,omitempty"`
}

type ResourceRef struct {
	Kind string   `json:"kind"`
	ID   idgen.ID `json:"id"`
}

type ExecutionOutcome struct {
	Data   json.RawMessage
	Refs   []ResourceRef
	Failed bool
	Stop   bool
}

type ApprovalView struct {
	TargetAccount  string               `json:"target_account,omitempty"`
	ConnectionName string               `json:"connection_name,omitempty"`
	ID             idgen.ID             `json:"id"`
	ToolID         idgen.ID             `json:"tool_id"`
	SessionID      idgen.ID             `json:"session_id,omitempty"`
	Action         string               `json:"action"`
	Target         string               `json:"target"`
	Request        ExecutionRequest     `json:"request"`
	Digest         string               `json:"digest"`
	Mode           Mode                 `json:"mode"`
	Risk           string               `json:"risk,omitempty"`
	ReviewStatus   string               `json:"review_status,omitempty"`
	Review         *ExecutionReviewView `json:"review,omitempty"`
	Code           string               `json:"code,omitempty"`
	Mandatory      bool                 `json:"mandatory"`
	Decision       string               `json:"decision"`
	Status         string               `json:"status"`
	ExpiresAt      time.Time            `json:"expires_at"`
	FileDiff       *ExecutionFileDiff   `json:"file_diff,omitempty"`
}

// ExecutionReviewView contains a short verdict, never the reviewer's reasoning
// trace or credentials. An advisory verdict cannot grant execution permission.
type ExecutionReviewView struct {
	Purpose              string     `json:"purpose"`
	Status               string     `json:"status"`
	Risk                 string     `json:"risk,omitempty"`
	Decision             string     `json:"decision,omitempty"`
	Explanation          string     `json:"explanation,omitempty"`
	Recommendation       string     `json:"recommendation,omitempty"`
	Uncertainties        string     `json:"uncertainties,omitempty"`
	ModelID              idgen.ID   `json:"model_id,omitempty"`
	ModelVersion         idgen.Long `json:"model_version,omitempty"`
	ReviewedAt           *time.Time `json:"reviewed_at,omitempty"`
	ConfigurationChanged bool       `json:"configuration_changed,omitempty"`
	ErrorCode            string     `json:"error_code,omitempty"`
}

type ExecutionSessionView struct {
	ID        idgen.ID    `json:"id"`
	Transport string      `json:"transport"`
	Shell     string      `json:"shell,omitempty"`
	Resource  ResourceRef `json:"resource"`
	Name      string      `json:"name"`
	CWD       string      `json:"cwd,omitempty"`
	State     string      `json:"state"`
	Revision  idgen.Long  `json:"revision"`
}

type executionBinding struct {
	IdleExpired bool `json:"idle_expired,omitempty"`
	ExecutionSessionView
	AgentID              string                    `json:"agent_id,omitempty"`
	Instance             string                    `json:"instance,omitempty"`
	RemoteID             string                    `json:"remote_id,omitempty"`
	Sequence             uint64                    `json:"sequence"`
	ExecutionID          idgen.ID                  `json:"execution_id,omitempty"`
	DatabaseWrite        bool                      `json:"database_write,omitempty"`
	DatabaseRevision     uint64                    `json:"database_revision"`
	DatabaseVersion      idgen.Long                `json:"database_version,omitempty"`
	DatabaseEngine       string                    `json:"database_engine,omitempty"`
	DatabaseJDBCDriverID string                    `json:"database_jdbc_driver_id,omitempty"`
	TransactionState     string                    `json:"transaction_state,omitempty"`
	SSH                  sshaccess.ExecutionTarget `json:"ssh,omitempty"`
}

type managedExecution struct {
	op           sync.Mutex
	owner        idgen.ID
	login        string
	conversation idgen.ID
	direct       *directAccess
	binding      executionBinding
	database     *dbworkspace.ExecutionSession
	touched      time.Time
	job          *shellExecutionJob
	// fileUndoActive is protected by ExecutionService.mu, including admission.
	fileUndoActive bool
}

type executionHub interface {
	Updating(string) bool
	ExecutionProfile(string) (string, string, error)
	PrivateInputInstance(string) (string, error)
	ManagementExecutionInstance(string) (string, error)
	BackgroundExecutionInstance(string) (string, error)
	ExchangeExecution(context.Context, string, execution.Request) (execution.Response, error)
}

func (s *ExecutionService) WithLibrary(lib *ailibrary.Store) *ExecutionService {
	s.library = lib
	return s
}

type ExecutionService struct {
	library            *ailibrary.Store
	workspace          workspaceNode
	registrationInputs sync.Map // operation ID -> one-use password channel
	personalFiles      PersonalFileCopier
	reviewer           ApprovalReviewer
	workers            sync.WaitGroup
	db                 *sql.DB
	ids                *idgen.Generator
	vault              *credential.Vault
	access             *authz.Service
	audit              *auth.Service
	hub                executionHub
	ssh                *sshaccess.Service
	databases          *dbworkspace.Service
	mu                 sync.Mutex
	sessions           map[idgen.ID]*managedExecution
	jobs               map[idgen.ID]*shellExecutionJob
	completionHandler  func(*auth.User, string, idgen.ID, BackgroundExecutionView)
	pendingCompletions []*shellExecutionJob
	observers          map[*conversationObserver]struct{}
	shellMaxDuration   time.Duration
	ctx                context.Context
	cancel             context.CancelFunc
}

func (s *ExecutionService) WithReviewer(reviewer ApprovalReviewer) *ExecutionService {
	s.reviewer = reviewer
	return s
}

// WithShellMaxDuration configures the service before it admits any executions.
func (s *ExecutionService) WithShellMaxDuration(duration time.Duration) *ExecutionService {
	s.shellMaxDuration = duration
	return s
}

func NewExecutionService(db *sql.DB, ids *idgen.Generator, vault *credential.Vault, access *authz.Service, audit *auth.Service, hub *agentapi.Hub, ssh *sshaccess.Service, databases *dbworkspace.Service) *ExecutionService {
	ctx, cancel := context.WithCancel(context.Background())
	s := &ExecutionService{db: db, ids: ids, vault: vault, access: access, audit: audit, ssh: ssh, databases: databases, sessions: map[idgen.ID]*managedExecution{}, jobs: map[idgen.ID]*shellExecutionJob{}, shellMaxDuration: config.DefaultShellMaxDuration, ctx: ctx, cancel: cancel}
	if hub != nil {
		s.hub = hub
	}
	s.workers.Add(1)
	go s.maintain()
	return s
}

func IsExecutionTool(name string) bool {
	if IsWorkspaceTool(name) || IsAssetTransfer(name) || hostManagementAction(name) {
		return true
	}
	switch name {
	case privateInputTool, accessRequest, "personal_read_file", "personal_copy_list", "personal_copy_file", "list_execution_targets", "list_background_executions", "open_execution_session", "get_execution_status", "get_execution_output", "cancel_execution", "get_database_session_context", "query_sql", "execute_shell", "execute_sql", "begin_transaction", "commit_transaction", "rollback_transaction", "close_execution_session":
		return true
	}
	return false
}
