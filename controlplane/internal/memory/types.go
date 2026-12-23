// Package memory manages authorized, independently versioned memory entries.
package memory

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

var (
	ErrInvalid           = errors.New("记忆参数无效")
	ErrDenied            = authz.ErrDenied
	ErrNotFound          = errors.New("记忆不存在或不可访问")
	ErrConflict          = errors.New("记忆版本或请求内容已变更")
	ErrOutcomeUnknown    = errors.New("请用原请求查询记忆保存结果")
	ErrEmbeddingDisabled = errors.New("记忆向量索引未启用")
)

const (
	Machine       = "machine"
	Personal      = "personal"
	Environment   = "environment"
	MaxContent    = 2048
	MaxBody       = 16 * 1024
	MaxQueryRunes = 256
)

// Source is provided by a trusted API/runtime adapter, never by model input.
// RequestID is an optional manual idempotency key and is not content metadata.
type Source struct {
	Kind           string   `json:"kind"`
	ConversationID idgen.ID `json:"conversation_id,omitempty"`
	TurnID         idgen.ID `json:"turn_id,omitempty"`
	ToolCallID     string   `json:"tool_call_id,omitempty"`
	RequestID      string   `json:"-"`
	grant          *mcpGrant
}

type Entry struct {
	ID               idgen.ID   `json:"id"`
	Kind             string     `json:"kind"`
	Content          string     `json:"content,omitempty"`
	ContentTruncated bool       `json:"content_truncated,omitempty"`
	Summary          string     `json:"summary,omitempty"`
	Body             string     `json:"body,omitempty"`
	FactType         string     `json:"fact_type"`
	OwnerID          idgen.ID   `json:"owner_id"`
	HostID           *idgen.ID  `json:"host_id,omitempty"`
	HostName         string     `json:"host_name,omitempty"`
	RelatedHostIDs   []idgen.ID `json:"related_host_ids"`
	Version          idgen.Long `json:"version"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	DeletedAt        *time.Time `json:"deleted_at,omitempty"`
	CanWrite         bool       `json:"can_write"`
	EmbeddingStatus  string     `json:"embedding_status,omitempty"`
	EmbeddingFailure string     `json:"embedding_failure,omitempty"`
	SearchMatch      string     `json:"match,omitempty"`
	Source           Source     `json:"source"`
}

// Unified projects stored or historical fields without changing the snapshot.
func (e Entry) Unified() Entry {
	if e.Summary != "" {
		e.Content = joinContent(e.Summary, e.Body)
		e.Summary, e.Body = "", ""
	}
	return e
}

func joinContent(summary, body string) string {
	if body == "" {
		return summary
	}
	return summary + "\n" + body
}

type ListOptions struct {
	Kind           string
	HostID         idgen.ID
	Query          string
	IncludeDeleted bool
	Offset         int
	Limit          int
	Hybrid         bool
	Scope          HostScope
	permitted      []int64
}

type Page struct {
	Items      []Entry `json:"items"`
	NextOffset *int    `json:"next_offset"`
}

// Save replaces one complete memory. Only historical restores write the legacy body.
// The kind, owner, and primary machine are immutable after creation.
type SaveInput struct {
	ID             idgen.ID   `json:"id,omitempty"`
	Version        idgen.Long `json:"version,omitempty"`
	Kind           string     `json:"kind"`
	HostID         idgen.ID   `json:"host_id,omitempty"`
	RelatedHostIDs []idgen.ID `json:"related_host_ids"`
	Content        string     `json:"content"`
	FactType       string     `json:"fact_type"`
}

type Mutation struct {
	Entry    Entry `json:"entry"`
	Changed  bool  `json:"changed"`
	Replayed bool  `json:"replayed,omitempty"`
}

type Revision struct {
	Version   idgen.Long `json:"version"`
	Action    string     `json:"action"`
	ActorID   idgen.ID   `json:"actor_id"`
	ActorName string     `json:"actor_name"`
	CreatedAt time.Time  `json:"created_at"`
	Entry     Entry      `json:"entry"`
}

type Change struct {
	ID      idgen.ID   `json:"id"`
	Kind    string     `json:"kind"`
	Summary string     `json:"summary"`
	Action  string     `json:"action"`
	Version idgen.Long `json:"version"`
	Before  *Entry     `json:"before,omitempty"`
	After   Entry      `json:"after"`
}

type Auditor interface {
	AuditEventInTx(context.Context, *sql.Tx, string, string, string, auth.AuditDetail) error
}

type Service struct {
	db               *sql.DB
	ids              *idgen.Generator
	audit            Auditor
	embeddingWake    chan struct{}
	embeddingChanged <-chan struct{}
	embeddingConfig  func(context.Context) (systemsettings.MemoryEmbeddingConfig, error)
	embed            func(context.Context, systemsettings.MemoryEmbeddingConfig, string) (embedding, error)
}

var _ authz.MemoryAuthorizer = (*Service)(nil)

func New(db *sql.DB, ids *idgen.Generator, audit Auditor) *Service {
	return &Service{db: db, ids: ids, audit: audit, embeddingWake: make(chan struct{}, 1)}
}
