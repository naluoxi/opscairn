package aichat

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/ailibrary"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/iconcache"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"github.com/naluoxi/opscairn/controlplane/internal/registration"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

type activeRun struct {
	conversation idgen.ID
	display      *liveDisplay
	user         idgen.ID
	cancel       context.CancelFunc
}

func (s *Service) WithLibrary(lib *ailibrary.Store) *Service { s.Library = lib; return s }

type Service struct {
	traces           requestWindow
	Library          *ailibrary.Store
	registration     *registration.Service
	settings         *systemsettings.Service
	web              *tavilyClient
	faviconClient    *http.Client
	favicons         *iconcache.Cache
	execution        *operation.ExecutionService
	memory           memoryBackend
	tools            toolRegistry
	db               *sql.DB
	ids              *idgen.Generator
	vault            *credential.Vault
	access           *authz.Service
	audit            *auth.Service
	client           *http.Client
	mu               sync.Mutex
	active           map[idgen.ID]activeRun
	compactions      map[idgen.ID]*compactCommand
	slots            chan struct{}
	titles           map[idgen.ID]context.CancelFunc
	titleSlots       chan struct{}
	titlesEnabled    bool
	titleWG          sync.WaitGroup
	closed           bool
	backgroundCtx    context.Context
	backgroundCancel context.CancelFunc
	backgroundWG     sync.WaitGroup
	wakeRunning      map[idgen.ID]bool
	wakeEvents       map[idgen.ID]backgroundWake
	messageSessions  map[idgen.ID]messageContinuation
	messageWorkers   map[idgen.ID]bool
}

func New(db *sql.DB, ids *idgen.Generator, vault *credential.Vault, access *authz.Service, audit *auth.Service) *Service {
	backgroundCtx, backgroundCancel := context.WithCancel(context.Background())
	return &Service{db: db, ids: ids, vault: vault, access: access, audit: audit,
		client: providerClient(), active: make(map[idgen.ID]activeRun), slots: make(chan struct{}, 8), titles: make(map[idgen.ID]context.CancelFunc), titleSlots: make(chan struct{}, 8),
		backgroundCtx: backgroundCtx, backgroundCancel: backgroundCancel, wakeRunning: make(map[idgen.ID]bool), wakeEvents: make(map[idgen.ID]backgroundWake),
		compactions:     make(map[idgen.ID]*compactCommand),
		messageSessions: make(map[idgen.ID]messageContinuation), messageWorkers: make(map[idgen.ID]bool)}
}

func (s *Service) Enabled() bool { return s != nil && s.vault != nil && s.access != nil }

// Recover runs once at control-plane startup. Records survive; model requests
// are never replayed. This runtime currently supports one control-plane process.
func (s *Service) Recover(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE ai_conversations SET compaction_usage=jsonb_set(compaction_usage,'{operation}',
		(compaction_usage->'operation') || '{"status":"failed","error_code":"compaction_interrupted"}'::jsonb)
		WHERE compaction_usage->'operation'->>'status'='running'`); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE ai_user_messages SET status='interrupted',error='控制端重启，消息未自动发送' WHERE status='pending'"); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE ai_execution_notifications SET status='cancelled' WHERE status IN ('waiting','pending')"); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE ai_tool_calls SET status='interrupted',finished_at=now() WHERE status='running'"); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE ai_turns SET status='interrupted',finished_at=now(),error='控制端重启，本轮已中断' WHERE status='running'`)
	return err
}

func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	s.backgroundCancel()
	for _, run := range s.active {
		run.cancel()
	}
	for _, cancel := range s.titles {
		cancel()
	}
	s.mu.Unlock()
	s.backgroundWG.Wait()
	s.titleWG.Wait()
	s.client.CloseIdleConnections()
}

func (s *Service) user(ctx context.Context, actor *auth.User) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	if actor == nil || actor.ID <= 0 {
		return authz.ErrDenied
	}
	var enabled bool
	if err := s.db.QueryRowContext(ctx, "SELECT enabled FROM users WHERE id=$1", actor.ID).Scan(&enabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return authz.ErrDenied
		}
		return err
	}
	if !enabled {
		return authz.ErrDenied
	}
	return nil
}

func (s *Service) admin(ctx context.Context, actor *auth.User) error {
	if err := s.user(ctx, actor); err != nil {
		return err
	}
	ok, err := s.access.IsAdmin(ctx, actor)
	if err != nil {
		return err
	}
	if !ok {
		return authz.ErrDenied
	}
	return nil
}

const modelColumns = `id,name,protocol,base_url,model,system_prompt,max_output_tokens,reasoning,thinking_budget,cache_mode,enabled,version,encrypted_key,chat_token_limit,max_context_tokens,supports_images,effort_format,reasoning_capabilities,encrypted_proxy,compaction_percent,use_prompt_cache_key,prompt_cache_ttl`

type scanner interface{ Scan(...any) error }

func (s *Service) scanModel(row scanner, loadRoute bool) (Model, []byte, error) {
	var m Model
	var key []byte
	var capabilities, proxy []byte
	err := row.Scan(&m.ID, &m.Name, &m.Protocol, &m.BaseURL, &m.Model, &m.SystemPrompt,
		&m.MaxOutputTokens, &m.Reasoning, &m.ThinkingBudget, &m.CacheMode, &m.Enabled, &m.Version, &key, &m.ChatTokenLimit, &m.MaxContextTokens, &m.SupportsImages, &m.EffortFormat, &capabilities, &proxy, &m.CompactionPercent, &m.UsePromptCacheKey, &m.PromptCacheTTL)
	if err == nil {
		m.ReasoningCapabilities, err = decodeReasoningCapabilities(capabilities)
	}
	if err == nil && loadRoute {
		m.route, err = outboundproxy.Open(s.vault, modelProxyBinding(m.ID), proxy)
	}
	return m, key, err
}

func modelProxyBinding(id idgen.ID) string { return fmt.Sprintf("ai-model-proxy:%d", id) }

func (s *Service) Models(ctx context.Context, actor *auth.User, manage bool) ([]Model, error) {
	if err := s.user(ctx, actor); err != nil {
		return nil, err
	}
	if manage {
		if err := s.admin(ctx, actor); err != nil {
			return nil, err
		}
	}
	query := "SELECT " + modelColumns + " FROM ai_models"
	if !manage {
		query += " WHERE enabled"
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY created_at,id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Model{}
	for rows.Next() {
		item, key, err := s.scanModel(rows, manage)
		if err != nil {
			return nil, err
		}
		plain, err := s.vault.Open(fmt.Sprintf("ai-model:%d", item.ID), key)
		if err != nil {
			return nil, err
		}
		item.HasKey = len(plain) > 0
		clear(plain)
		if !manage {
			item.BaseURL, item.SystemPrompt = "", ""
		} else {
			item.Proxy = item.route.View()
			item.route = outboundproxy.Config{}
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func validateModel(in *ModelInput) error {
	if in.EffortFormat == "" {
		in.EffortFormat = "named"
	}
	if in.EffortFormat != "named" && in.EffortFormat != "numeric" {
		return ErrInvalid
	}
	if in.EffortFormat == "numeric" && in.Protocol == "anthropic" {
		return ErrInvalid
	}
	in.Name = strings.TrimSpace(in.Name)
	in.BaseURL = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	in.Model = strings.TrimSpace(in.Model)
	if in.ChatTokenLimit == "" {
		in.ChatTokenLimit = "max_completion_tokens"
	}
	if in.ChatTokenLimit != "max_completion_tokens" && in.ChatTokenLimit != "max_tokens" {
		return ErrInvalid
	}
	if in.SystemPrompt == "" {
		in.SystemPrompt = DefaultPrompt
	}
	u, err := url.Parse(in.BaseURL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(in.BaseURL) > 2048 {
		return ErrInvalid
	}
	if in.Name == "" || len(in.Name) > 120 || in.Model == "" || len(in.Model) > 200 ||
		len(in.SystemPrompt) > 32*1024 || in.MaxOutputTokens < 1 || int64(in.MaxOutputTokens) > 2147483647 || in.MaxContextTokens < 0 || int64(in.MaxContextTokens) > 2147483647 {
		return ErrInvalid
	}
	if ttl := in.PromptCacheTTL; ttl != nil && *ttl != "" && (in.Protocol != "responses" || (*ttl != "30m" && *ttl != "12h")) {
		return ErrInvalid
	}
	if in.Protocol == "anthropic" && in.UsePromptCacheKey != nil && *in.UsePromptCacheKey {
		return ErrInvalid
	}
	if p := in.CompactionPercent; p != nil && (*p < 1 || *p > 99) {
		return ErrInvalid
	}
	if in.APIKey != nil && (len(*in.APIKey) > 16*1024 || strings.ContainsAny(*in.APIKey, "\r\n")) {
		return ErrInvalid
	}
	switch in.Protocol {
	case "responses", "chat-completions":
		switch in.Reasoning {
		case "", "none", "minimal", "low", "medium", "high", "xhigh", "max":
		default:
			return ErrInvalid
		}
		if in.ThinkingBudget != 0 || (in.CacheMode != "default" && !explicitCacheBreakpoints(in.Protocol, in.CacheMode)) {
			return ErrInvalid
		}
	case "anthropic":
		if in.Reasoning != "" && in.Reasoning != "adaptive" {
			return ErrInvalid
		}
		if in.ThinkingBudget != 0 && (in.ThinkingBudget < 1024 || in.ThinkingBudget >= in.MaxOutputTokens || in.Reasoning == "adaptive") {
			return ErrInvalid
		}
		if in.CacheMode != "default" && in.CacheMode != "anthropic-auto" {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	return nil
}

func (s *Service) SaveModel(ctx context.Context, actor *auth.User, id idgen.ID, in ModelInput) (idgen.ID, error) {
	if err := s.admin(ctx, actor); err != nil {
		return 0, err
	}
	if err := validateModel(&in); err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Lock the actor for the actual write, not only the earlier UI check.
	var admin bool
	if err := tx.QueryRowContext(ctx, "SELECT enabled AND role='admin' FROM users WHERE id=$1 FOR SHARE", actor.ID).Scan(&admin); err != nil {
		return 0, err
	}
	if !admin {
		return 0, authz.ErrDenied
	}
	create := id == 0
	var encrypted, proxy []byte
	capabilitiesJSON := in.ReasoningCapabilities
	if create {
		id = s.ids.NewID()
		secret := ""
		if in.APIKey != nil {
			secret = *in.APIKey
		}
		encrypted = s.vault.Seal(fmt.Sprintf("ai-model:%d", id), []byte(secret))
	} else {
		var savedCapabilities []byte
		if err := tx.QueryRowContext(ctx, "SELECT encrypted_key,reasoning_capabilities,encrypted_proxy FROM ai_models WHERE id=$1 FOR UPDATE", id).Scan(&encrypted, &savedCapabilities, &proxy); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return 0, authz.ErrNotFound
			}
			return 0, err
		}
		if len(capabilitiesJSON) == 0 {
			capabilitiesJSON = savedCapabilities
		}
		if in.APIKey != nil {
			encrypted = s.vault.Seal(fmt.Sprintf("ai-model:%d", id), []byte(*in.APIKey))
		}
	}
	proxy, err = outboundproxy.Update(s.vault, modelProxyBinding(id), proxy, in.Proxy)
	if err != nil {
		return 0, err
	}
	capabilities, err := decodeReasoningCapabilities(capabilitiesJSON)
	if err != nil {
		return 0, err
	}
	if err := validateReasoningCapabilities(in.Protocol, in.EffortFormat, in.MaxOutputTokens, capabilities); err != nil {
		return 0, err
	}
	var storedCapabilities any
	if capabilities != nil {
		raw, err := json.Marshal(capabilities)
		if err != nil {
			return 0, err
		}
		storedCapabilities = string(raw)
	}
	if create {
		_, err = tx.ExecContext(ctx, `INSERT INTO ai_models
(id,name,protocol,base_url,model,system_prompt,max_output_tokens,reasoning,thinking_budget,cache_mode,enabled,encrypted_key,chat_token_limit,max_context_tokens,supports_images,effort_format,reasoning_capabilities,encrypted_proxy,compaction_percent,use_prompt_cache_key,prompt_cache_ttl)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,COALESCE($19,90),COALESCE($20,false),COALESCE($21,''))`, id, in.Name, in.Protocol, in.BaseURL, in.Model, in.SystemPrompt, in.MaxOutputTokens, in.Reasoning, in.ThinkingBudget, in.CacheMode, in.Enabled, encrypted, in.ChatTokenLimit, in.MaxContextTokens, in.SupportsImages, in.EffortFormat, storedCapabilities, proxy, in.CompactionPercent, in.UsePromptCacheKey, in.PromptCacheTTL)
	} else {
		// Every configuration edit deliberately invalidates existing conversation
		// admission. Never splice signed reasoning into a changed prompt/model.
		_, err = tx.ExecContext(ctx, `UPDATE ai_models SET name=$2,protocol=$3,base_url=$4,model=$5,system_prompt=$6,
max_output_tokens=$7,reasoning=$8,thinking_budget=$9,cache_mode=$10,enabled=$11,encrypted_key=$12,chat_token_limit=$13,max_context_tokens=$14,supports_images=$15,effort_format=$16,reasoning_capabilities=$17,encrypted_proxy=$18,compaction_percent=COALESCE($19,compaction_percent),
use_prompt_cache_key=COALESCE($20,protocol=$3 AND use_prompt_cache_key),
prompt_cache_ttl=COALESCE($21,CASE WHEN protocol=$3 THEN prompt_cache_ttl ELSE '' END),
version=version+1 WHERE id=$1`,
			id, in.Name, in.Protocol, in.BaseURL, in.Model, in.SystemPrompt, in.MaxOutputTokens, in.Reasoning, in.ThinkingBudget, in.CacheMode, in.Enabled, encrypted, in.ChatTokenLimit, in.MaxContextTokens, in.SupportsImages, in.EffortFormat, storedCapabilities, proxy, in.CompactionPercent, in.UsePromptCacheKey, in.PromptCacheTTL)
	}
	if err != nil {
		return 0, err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "ai.model.save", fmt.Sprint(id), auth.UserAudit(actor.ID, "succeeded", "")); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *Service) Conversations(ctx context.Context, actor *auth.User) ([]Conversation, error) {
	return s.conversations(ctx, actor, false)
}

func (s *Service) ArchivedConversations(ctx context.Context, actor *auth.User) ([]Conversation, error) {
	return s.conversations(ctx, actor, true)
}

const conversationColumns = `c.id,c.model_id,m.name,c.title,c.updated_at,c.tool_version,c.reasoning,c.thinking_budget,c.title_generated,c.archived`

func scanConversation(row interface{ Scan(...any) error }) (Conversation, error) {
	var item Conversation
	err := row.Scan(&item.ID, &item.ModelID, &item.ModelName, &item.Title, &item.UpdatedAt, &item.ToolVersion, &item.Reasoning, &item.ThinkingBudget, &item.TitleGenerated, &item.Archived)
	return item, err
}

func (s *Service) Conversation(ctx context.Context, actor *auth.User, id idgen.ID) (Conversation, error) {
	if err := s.user(ctx, actor); err != nil {
		return Conversation{}, err
	}
	item, err := scanConversation(s.db.QueryRowContext(ctx, `SELECT `+conversationColumns+`
FROM ai_conversations c JOIN ai_models m ON m.id=c.model_id JOIN users u ON u.id=c.user_id
WHERE c.id=$1 AND u.id=$2 AND u.enabled`, id, actor.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return Conversation{}, authz.ErrNotFound
	}
	return item, err
}

func (s *Service) conversations(ctx context.Context, actor *auth.User, archived bool) ([]Conversation, error) {
	return s.queryConversations(ctx, actor, archived, nil, 0, "", "", 200)
}

const ConversationPageSize = 50

type ConversationPage struct {
	Items      []Conversation `json:"items"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

func (s *Service) ConversationPage(ctx context.Context, actor *auth.User, archived bool, cursor, search, untitledLabel string, limit int) (ConversationPage, error) {
	var before *time.Time
	var beforeID idgen.ID
	if limit < 1 || limit > ConversationPageSize {
		return ConversationPage{}, ErrInvalid
	}
	if cursor != "" {
		if len(cursor) > 100 {
			return ConversationPage{}, ErrInvalid
		}
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		timestamp, id, found := strings.Cut(string(raw), ",")
		updatedAt, timeErr := time.Parse(time.RFC3339Nano, timestamp)
		number, idErr := strconv.ParseInt(id, 10, 64)
		if err != nil || !found || timeErr != nil || idErr != nil || number <= 0 {
			return ConversationPage{}, ErrInvalid
		}
		before = &updatedAt
		beforeID = idgen.ID(number)
	}
	items, err := s.queryConversations(ctx, actor, archived, before, beforeID, strings.TrimSpace(search), untitledLabel, limit+1)
	if err != nil {
		return ConversationPage{}, err
	}
	page := ConversationPage{Items: items}
	if len(items) > limit {
		last := items[limit-1]
		page.Items = items[:limit]
		key := last.UpdatedAt.UTC().Format(time.RFC3339Nano) + "," + strconv.FormatInt(int64(last.ID), 10)
		page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(key))
	}
	return page, nil
}

func (s *Service) queryConversations(ctx context.Context, actor *auth.User, archived bool, before *time.Time, beforeID idgen.ID, search, untitledLabel string, limit int) ([]Conversation, error) {
	if err := s.user(ctx, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+conversationColumns+`
FROM ai_conversations c JOIN ai_models m ON m.id=c.model_id
WHERE c.user_id=$1 AND c.archived=$2
  AND ($3::timestamptz IS NULL OR (c.updated_at,c.id)<($3,$4::bigint))
  AND ($5='' OR strpos(lower(CASE WHEN c.title_generated OR $6='' THEN c.title ELSE $6 END),lower($5))>0)
ORDER BY c.updated_at DESC,c.id DESC LIMIT $7`, actor.ID, archived, before, beforeID, search, untitledLabel, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Conversation{}
	for rows.Next() {
		item, err := scanConversation(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Service) Create(ctx context.Context, actor *auth.User, modelID idgen.ID) (Conversation, error) {
	return s.createConversation(ctx, actor, modelID, false)
}

func (s *Service) CreateAlertDiagnostic(ctx context.Context, actor *auth.User, modelID idgen.ID) (Conversation, error) {
	return s.createConversation(ctx, actor, modelID, true)
}

func (s *Service) createConversation(ctx context.Context, actor *auth.User, modelID idgen.ID, diagnostic bool) (Conversation, error) {
	if err := s.user(ctx, actor); err != nil {
		return Conversation{}, err
	}
	item := Conversation{ID: s.ids.NewID(), ModelID: modelID, Title: "新对话"}
	if s.tools != nil {
		item.ToolVersion = aitools.Version
		if s.execution != nil {
			item.ToolVersion = aitools.LatestExecutionVersion
		}
	}
	if diagnostic {
		if s.tools == nil {
			return Conversation{}, ErrChanged
		}
		item.ToolVersion = aitools.AlertVersion
	}
	err := s.db.QueryRowContext(ctx, `INSERT INTO ai_conversations (id,user_id,model_id,model_version,title,tool_version,reasoning,thinking_budget)
SELECT $1,u.id,m.id,m.version,$4,$5,m.reasoning,m.thinking_budget FROM users u CROSS JOIN ai_models m WHERE u.id=$2 AND u.enabled AND m.id=$3 AND m.enabled
RETURNING updated_at,reasoning,thinking_budget`, item.ID, actor.ID, modelID, item.Title, item.ToolVersion).Scan(&item.UpdatedAt, &item.Reasoning, &item.ThinkingBudget)
	if errors.Is(err, sql.ErrNoRows) {
		return Conversation{}, ErrChanged
	}
	return item, err
}

// CheckConversation verifies ownership and the user's current account status.
func (s *Service) CheckConversation(ctx context.Context, actor *auth.User, conversation idgen.ID) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	if actor == nil || actor.ID <= 0 {
		return authz.ErrDenied
	}
	var enabled, owned bool
	err := s.db.QueryRowContext(ctx, `SELECT u.enabled, EXISTS (SELECT 1 FROM ai_conversations c WHERE c.id=$1 AND c.user_id=u.id)
FROM users u WHERE u.id=$2`, conversation, actor.ID).Scan(&enabled, &owned)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !enabled) {
		return authz.ErrDenied
	}
	if err != nil {
		return err
	}
	if !owned {
		return authz.ErrNotFound
	}
	return nil
}

// ConversationHead is a content-free invalidation signal. Message bodies and
// tool output still go through the normal authorized snapshot and replay paths.
type ConversationHead struct {
	TurnID      idgen.ID   `json:"turn_id,omitempty"`
	Status      string     `json:"status,omitempty"`
	ModeVersion idgen.Long `json:"mode_version"`
}

func (s *Service) ConversationHead(ctx context.Context, actor *auth.User, conversation idgen.ID) (ConversationHead, error) {
	var h ConversationHead
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(t.id,0),COALESCE(t.status,''),c.execution_policy_version
FROM ai_conversations c LEFT JOIN LATERAL (
    SELECT id,status FROM ai_turns WHERE conversation_id=c.id ORDER BY id DESC LIMIT 1
) t ON true WHERE c.id=$1 AND c.user_id=$2 AND NOT c.archived`, conversation, actor.ID).Scan(&h.TurnID, &h.Status, &h.ModeVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return h, authz.ErrNotFound
	}
	return h, err
}

func (s *Service) Turns(ctx context.Context, actor *auth.User, conversation idgen.ID) ([]Turn, error) {
	if err := s.CheckConversation(ctx, actor, conversation); err != nil {
		return nil, err
	}
	turns, err := s.loadTurns(ctx, s.db, conversation, false)
	if err != nil {
		return nil, err
	}
	if len(turns) == 0 {
		return turns, nil
	}
	ids := make([]int64, len(turns))
	byID := make(map[idgen.ID]*Turn, len(turns))
	for i := range turns {
		if turns[i].Status == "running" {
			s.mu.Lock()
			active := s.active[turns[i].ID]
			s.mu.Unlock()
			if active.user == actor.ID && active.display != nil {
				active.display.snapshot(&turns[i])
			}
		}
		ids[i] = int64(turns[i].ID)
		byID[turns[i].ID] = &turns[i]
	}
	messages, err := s.loadUserMessages(ctx, s.db, "applied_turn_id=ANY($1::bigint[]) AND status='included'", ids)
	if err != nil {
		return nil, err
	}
	for _, message := range messages {
		turn := byID[message.AppliedTurnID]
		turn.UserMessages = append(turn.UserMessages, message)
	}
	files, err := s.Library.Groups(ctx, nil, ids)
	if err != nil {
		return nil, err
	}
	tools, err := s.loadToolViewGroups(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range turns {
		displayFiles(&turns[i], files[turns[i].ID])
		turns[i].Tools = tools[turns[i].ID]
		markDeletedDeliveries(turns[i].Tools, files[turns[i].ID])
		if s.execution != nil && turns[i].Status != "running" && hasFileEdit(turns[i].Tools) {
			turns[i].FileChanges, err = s.execution.FileChanges(ctx, actor, conversation, turns[i].ID)
			if err != nil {
				return nil, err
			}
		}
		if s.memory != nil && turns[i].Status != "running" && hasMemoryMutation(turns[i].Tools) {
			turns[i].MemoryChanges, err = s.memory.ChangesForTurn(ctx, actor, conversation, turns[i].ID)
			if err != nil {
				return nil, err
			}
		}
	}
	last := &turns[len(turns)-1]
	record, err := s.manualCompactRecord(ctx, actor.ID, conversation)
	if err != nil {
		return nil, err
	}
	if turn := byID[record.ThroughTurnID]; turn != nil {
		turn.ManualCompactionStatus = &record.ManualCompactionStatus
	}
	s.projectManualCheckpoints(ctx, conversation, ids, byID)
	last.BackgroundPending, err = s.backgroundPending(ctx, conversation)
	if err != nil {
		return nil, err
	}
	if last.ConversationCache == nil {
		cache, err := s.conversationCache(ctx, conversation)
		if err != nil {
			return nil, err
		}
		last.ConversationCache = &cache
	}
	if err := s.CheckConversation(ctx, actor, conversation); err != nil {
		return nil, err
	}
	return turns, nil
}

type turnQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Service) loadTurns(ctx context.Context, query turnQuerier, conversation idgen.ID, native bool, checkpoints ...contextCheckpoint) ([]Turn, error) {
	nativeColumn := "NULL::bytea"
	if native {
		nativeColumn = "encrypted_native"
	}
	var checkpoint contextCheckpoint
	if native && len(checkpoints) > 0 {
		checkpoint = checkpoints[0]
		// Covered recent turns are projected from visible records, even for
		// the same model. Their original native payload can be very large.
		nativeColumn = "CASE WHEN id > $2 THEN encrypted_native END"
	}
	statement := `SELECT id,input,workspace_references,output,status,usage,error,created_at,` + nativeColumn + `,segments,COALESCE(model_id,0),COALESCE(model_version,0),source,COALESCE(trigger_execution_id,0),finished_at,COALESCE(execution_mode,''),COALESCE(execution_mode_version,0) FROM ai_turns WHERE conversation_id=$1`
	args := []any{conversation}
	if native && len(checkpoints) > 0 {
		statement += ` AND (id > $2 OR ($3::bigint > 0 AND id >= $3))`
		args = append(args, checkpoint.Through, checkpoint.RecentStart)
	}
	rows, err := query.QueryContext(ctx, statement+" ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Turn{}
	total := 0
	for rows.Next() {
		var item Turn
		var encrypted, usage, segments, references []byte
		if err := rows.Scan(&item.ID, &item.Input, &references, &item.Output, &item.Status, &usage, &item.Error, &item.CreatedAt, &encrypted, &segments, &item.ModelID, &item.ModelVersion, &item.Source, &item.TriggerExecutionID, &item.FinishedAt, &item.ExecutionMode, &item.ExecutionModeVersion); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(references, &item.References); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(segments, &item.Segments); err != nil {
			return nil, err
		}
		item.restoreDisplay()
		if !native {
			item.presentError()
			item.Phase = terminalPhase(item.Status)
			item.restoreSummaryState()
		}
		if err := json.Unmarshal(usage, &item.Usage); err != nil {
			return nil, err
		}
		if native {
			if item.Status == "running" {
				continue
			}
			if (item.Status == "completed" || item.Status == "cancelled" && len(encrypted) > 0) && item.ID > checkpoint.Through {
				raw, err := s.vault.Open(fmt.Sprintf("ai-turn:%d", item.ID), encrypted)
				if err != nil {
					return nil, err
				}
				item.native = raw
			}
		}
		total += len(item.Input) + len(references) + len(item.Output) + len(item.ReasoningSummary) + len(item.native)
		limit := 64 * 1024 * 1024
		if native {
			limit = 64 * 1024 * 1024
		}
		if total > limit || len(items) >= 200 {
			return nil, ErrLimit
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// An in-turn handoff replaces the earlier input only in this native replay.
// Keep the original rows for display and portable history on model switches.
func replaySuffix(history []Turn, model Model) []Turn {
	for i := len(history) - 1; i >= 0; i-- {
		t := history[i]
		if !t.Usage.Compacted || t.Status != "completed" || t.ModelID != model.ID || t.ModelVersion != model.Version {
			continue
		}
		var meta struct {
			Resumed bool `json:"resumed"`
		}
		if json.Unmarshal(t.native, &meta) == nil && meta.Resumed {
			return history[i:]
		}
	}
	return history
}

// Prepare original roles, steering and tool records for replay or summarization.
func (s *Service) prepareHistory(ctx context.Context, tx *sql.Tx, model Model, history []Turn, checkpoint contextCheckpoint, imageData bool) ([]Turn, error) {
	var err error
	imageBytes := 0
	ids := make([]int64, len(history))
	for i := range history {
		ids[i] = int64(history[i].ID)
	}
	files, err := s.Library.Groups(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	// Portable conversion replaces native items. Retain only the scalar
	// cost from the original encrypted envelope, never its private content.
	if len(history) > 0 {
		last := &history[len(history)-1]
		var meta struct {
			ReplayCost int `json:"replay_cost"`
		}
		if json.Unmarshal(last.native, &meta) == nil {
			last.replayCost = meta.ReplayCost
		}
	}
	for i := range history {
		if err = s.prepareFiles(&history[i], files[history[i].ID], model.SupportsImages, imageData); err != nil {
			return nil, err
		}
		history[i].Images = append(history[i].Images, history[i].libraryImages...)

		history[i].UserMessages, err = s.loadUserMessages(ctx, tx, "applied_turn_id=$1 AND status='included'", history[i].ID)
		if err != nil {
			return nil, err
		}
		if history[i].ID <= checkpoint.Through || history[i].Status != "completed" || history[i].ModelID != model.ID || history[i].ModelVersion != model.Version {
			history[i].Tools, err = s.loadToolViews(ctx, history[i].ID)
			if err != nil {
				return nil, err
			}
			if history[i].ID <= checkpoint.Through {
				history[i] = recentHistoryTurn(history[i])
			} else {
				history[i].native = interruptedHistory(model, history[i])
			}
		}
		for _, img := range history[i].Images {
			imageBytes += len(img.Data)
		}
		if imageBytes > 128*1024*1024 {
			return nil, fmt.Errorf("%w：历史图片体积过大，请新建会话", ErrLimit)
		}
		if imageData && len(history[i].Images) > 0 && !model.SupportsImages {
			return nil, fmt.Errorf("%w：该会话含图片，请选择支持图片的模型", ErrInvalid)
		}
	}
	if checkpoint.Through > 0 {
		if checkpoint.RecentStart > 0 && (len(history) == 0 || history[0].ID != checkpoint.RecentStart) {
			return nil, ErrIncomplete
		}
		history = append([]Turn{checkpoint.turn()}, history...)
	}
	return replaySuffix(history, model), nil
}

func (s *Service) Delete(ctx context.Context, actor *auth.User, conversation idgen.ID) error {
	return s.DeleteConfirmed(ctx, actor, conversation, "")
}

type PinnedWorkspace struct{ Guard string }

func (*PinnedWorkspace) Error() string { return "删除会话将同时删除固定工作区" }

func (s *Service) DeleteConfirmed(ctx context.Context, actor *auth.User, conversation idgen.ID, confirmation string) error {
	if err := s.CheckConversation(ctx, actor, conversation); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id idgen.ID
	if err := tx.QueryRowContext(ctx, "SELECT id FROM ai_conversations WHERE id=$1 AND user_id=$2 FOR UPDATE", conversation, actor.ID).Scan(&id); err != nil {
		return authz.ErrNotFound
	}
	var running bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ai_turns WHERE conversation_id=$1 AND status='running')
OR EXISTS (SELECT 1 FROM execution_operations WHERE conversation_id=$1 AND action IN ('execute_shell','workspace_execute_shell') AND status='running')
OR EXISTS (SELECT 1 FROM ai_execution_notifications WHERE conversation_id=$1 AND status IN ('waiting','pending'))`, conversation).Scan(&running); err != nil {
		return err
	}
	if running {
		return ErrBusy
	}
	var guard string
	err = tx.QueryRowContext(ctx, "SELECT pin_guard FROM ai_workspace_volumes WHERE conversation_id=$1 FOR UPDATE", conversation).Scan(&guard)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if guard != "" && guard != confirmation {
		return &PinnedWorkspace{Guard: guard}
	}
	if confirmation != "" && guard != confirmation {
		return ErrChanged
	}
	if s.Library != nil {
		if err := s.Library.UnlinkChat(ctx, tx, actor.ID, conversation); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM ai_conversations WHERE id=$1 AND user_id=$2", conversation, actor.ID); err != nil {
		return err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "ai.conversation.delete", fmt.Sprint(conversation), auth.UserAudit(actor.ID, "succeeded", "")); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil && s.Library != nil {
		_ = s.Library.Collect(ctx)
	}
	return err
}

type Run struct {
	requestNumber   int
	display         liveDisplay
	service         *Service
	ctx             context.Context
	cancel          context.CancelFunc
	actor           *auth.User
	token           string
	conversation    idgen.ID
	model           Model
	history         []Turn
	summaryThrough  idgen.ID
	manualCompact   bool
	turn            Turn
	once            sync.Once
	toolVersion     int
	executionEvent  *operation.BackgroundExecutionView
	steeringThrough idgen.ID
	webCatalog      webCatalog
	sent            []json.RawMessage
}

func (s *Service) Start(ctx context.Context, actor *auth.User, token string, conversation idgen.ID, input string, options ...SendOptions) (*Run, error) {
	if err := s.CheckConversation(ctx, actor, conversation); err != nil {
		return nil, err
	}
	opt := SendOptions{}
	if len(options) > 0 {
		opt = options[0]
	}
	if opt.queuedMessage != nil {
		opt.References = opt.queuedMessage.References
	}
	if !validWorkspaceInput(input, opt.References, len(opt.Images)+len(opt.LibraryIDs) > 0) {
		return nil, ErrInvalid
	}
	resolved, err := s.audit.ResolveSession(ctx, token)
	if err != nil || resolved.ID != actor.ID {
		return nil, authz.ErrDenied
	}
	if err := s.checkWorkspaceReferences(ctx, actor, opt.References); err != nil {
		return nil, err
	}
	select {
	case s.slots <- struct{}{}:
	default:
		return nil, ErrBusy
	}
	admitted := false
	defer func() {
		if !admitted {
			<-s.slots
		}
	}()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := lockChatAdmission(ctx, tx, actor.ID); err != nil {
		return nil, err
	}
	var enabled, running bool
	if err := tx.QueryRowContext(ctx, "SELECT enabled FROM users WHERE id=$1 FOR SHARE", actor.ID).Scan(&enabled); err != nil {
		return nil, err
	}
	if !enabled {
		return nil, authz.ErrDenied
	}
	// A finishing turn still appears running until its result transaction
	// commits. Reject promptly rather than waiting on its unique index while
	// holding the conversation row that the finisher needs to update.
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM ai_turns WHERE user_id=$1 AND status='running')", actor.ID).Scan(&running); err != nil {
		return nil, err
	}
	if running {
		return nil, ErrBusy
	}
	var modelID idgen.ID
	var version idgen.Long
	var toolVersion int
	var reasoning string
	var budget int
	var mode operation.Mode
	var modeVersion idgen.Long
	if err := tx.QueryRowContext(ctx, "SELECT model_id,model_version,tool_version,reasoning,thinking_budget,execution_mode,execution_policy_version FROM ai_conversations WHERE id=$1 AND user_id=$2 AND NOT archived FOR UPDATE", conversation, actor.ID).Scan(&modelID, &version, &toolVersion, &reasoning, &budget, &mode, &modeVersion); err != nil {
		return nil, authz.ErrNotFound
	}
	if opt.ExpectedModeVersion != nil && *opt.ExpectedModeVersion != modeVersion {
		return nil, operation.ErrModeChanged
	}
	if opt.queuedMessage != nil {
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT m.status='pending' AND m.mode='queue' AND c.execution_auto_resume AND t.status='completed',
COALESCE(m.queued_execution_mode,c.execution_mode),COALESCE(m.queued_execution_mode_version,c.execution_policy_version)
FROM ai_user_messages m JOIN ai_conversations c ON c.id=m.conversation_id JOIN ai_turns t ON t.id=m.target_turn_id
WHERE m.id=$1 AND m.conversation_id=$2 AND m.user_id=$3 AND m.session_hash=$4 FOR UPDATE OF m`,
			opt.queuedMessage.ID, conversation, actor.ID, secrets.Hash(token)).Scan(&pending, &mode, &modeVersion); err != nil || !pending {
			return nil, ErrMessageStale
		}
	} else {
		var pending bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM ai_user_messages WHERE conversation_id=$1 AND mode='queue' AND status='pending')", conversation).Scan(&pending); err != nil {
			return nil, err
		}
		if pending {
			return nil, ErrBusy
		}
	}
	if opt.executionEvent != nil {
		if err := s.execution.CheckBackgroundExecution(ctx, actor, token, conversation, opt.executionEvent.ExecutionID); err != nil {
			return nil, err
		}
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT c.execution_auto_resume AND n.status='pending',o.mode,o.policy_version
FROM ai_execution_notifications n JOIN ai_conversations c ON c.id=n.conversation_id
JOIN execution_operations o ON o.id=n.execution_id AND o.conversation_id=c.id AND o.user_id=n.user_id
WHERE n.execution_id=$1 AND n.conversation_id=$2 AND n.user_id=$3 FOR UPDATE OF n`, opt.executionEvent.ExecutionID, conversation, actor.ID).Scan(&pending, &mode, &modeVersion); err != nil || !pending {
			return nil, ErrChanged
		}
	} else if _, err := tx.ExecContext(ctx, "UPDATE ai_conversations SET execution_auto_resume=true WHERE id=$1", conversation); err != nil {
		return nil, err
	}
	if opt.ModelID != 0 {
		modelID = opt.ModelID
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM ai_turns WHERE conversation_id=$1", conversation).Scan(&count); err != nil {
		return nil, err
	}
	if count >= 100 {
		return nil, ErrLimit
	}
	checkpoint, err := s.checkpoint(ctx, conversation)
	if err != nil {
		return nil, err
	}
	history, err := s.loadTurns(ctx, tx, conversation, true, checkpoint)
	if err != nil {
		return nil, err
	}
	model, encrypted, err := s.scanModel(tx.QueryRowContext(ctx, "SELECT "+modelColumns+" FROM ai_models WHERE id=$1 FOR SHARE", modelID), true)
	if err != nil {
		return nil, err
	}
	if !model.Enabled || (opt.ModelID == 0 && model.Version != version) || (toolVersion != 0 && (s.tools == nil || (toolVersion != aitools.Version && toolVersion != aitools.AlertVersion && (!aitools.IsExecutionVersion(toolVersion) || s.execution == nil)))) {
		return nil, ErrChanged
	}

	if opt.Reasoning != nil {
		reasoning = *opt.Reasoning
	}
	if opt.ThinkingBudget != nil {
		budget = *opt.ThinkingBudget
	}
	model.Reasoning, model.ThinkingBudget = reasoning, budget
	if err := validateSession(model); err != nil {
		return nil, err
	}
	if err := validateImages(opt.Images, model.SupportsImages); err != nil {
		return nil, err
	}
	history, err = s.prepareHistory(ctx, tx, model, history, checkpoint, true)
	if err != nil {
		return nil, err
	}
	plain, err := s.vault.Open(fmt.Sprintf("ai-model:%d", model.ID), encrypted)
	if err != nil {
		return nil, err
	}
	model.key = string(plain)
	clear(plain)
	turn := Turn{ID: s.ids.NewID(), Phase: "waiting", Source: "user", Input: input, References: opt.References, ModelID: model.ID, ModelVersion: model.Version, Images: opt.Images, Status: "running", CreatedAt: time.Now()}
	if opt.executionEvent != nil {
		turn.Source, turn.TriggerExecutionID = "execution", opt.executionEvent.ExecutionID
	}
	model.SystemPrompt = conversationSystemPrompt(model.SystemPrompt, toolVersion, turn.Source) + "\n\n" + historyCheckpointInstructions
	if aitools.IsExecutionVersion(toolVersion) {
		turn.ExecutionMode, turn.ExecutionModeVersion = mode, modeVersion
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ai_turns
(id,conversation_id,user_id,input,status,model_id,model_version,source,trigger_execution_id,execution_mode,execution_mode_version,workspace_references)
VALUES ($1,$2,$3,$4,'running',$5,$6,$7,NULLIF($8::bigint,0),NULLIF($9,''),NULLIF($10::bigint,0),$11)`,
		turn.ID, conversation, actor.ID, input, model.ID, model.Version, turn.Source, turn.TriggerExecutionID, turn.ExecutionMode, turn.ExecutionModeVersion, workspaceReferencesJSON(turn.References))
	if err != nil {
		var state interface{ SQLState() string }
		if errors.As(err, &state) && state.SQLState() == "23505" {
			return nil, ErrBusy
		}
		return nil, err
	}
	if opt.queuedMessage != nil {
		message, err := scanUserMessage(tx.QueryRowContext(ctx, "UPDATE ai_user_messages SET status='included',applied_turn_id=$2,included_at=clock_timestamp() WHERE id=$1 AND status='pending' RETURNING "+userMessageColumns, opt.queuedMessage.ID, turn.ID))
		if err != nil {
			return nil, err
		}
		turn.UserMessages = []UserMessage{message}
	}
	if opt.executionEvent != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE ai_execution_notifications SET status='delivered',turn_id=$2 WHERE execution_id=$1 AND status='pending'", turn.TriggerExecutionID, turn.ID); err != nil {
			return nil, err
		}
	}
	var pending ailibrary.PendingImages
	commitAttempted := false
	defer func() {
		if !commitAttempted {
			s.Library.FinishImages(&pending, false)
		}
	}()
	if err := s.attach(ctx, tx, actor.ID, conversation, &turn, opt.LibraryIDs, model.SupportsImages, &pending); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE ai_conversations SET model_id=$2,model_version=$3,reasoning=$4,thinking_budget=$5 WHERE id=$1", conversation, model.ID, model.Version, reasoning, budget); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE ai_conversations SET updated_at=now() WHERE id=$1", conversation); err != nil {
		return nil, err
	}
	start := auth.UserAudit(actor.ID, "dispatched", fmt.Sprintf("turn=%d model=%d", turn.ID, model.ID))
	start.OperationID = fmt.Sprintf("turn:%d", turn.ID)
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "ai.chat.start", fmt.Sprint(conversation), start); err != nil {
		return nil, err
	}
	// The HTTP request owns admission and observation, not the admitted run.
	// Stop/revocation/runtime shutdown cancel this context explicitly.
	runCtx, cancel := context.WithTimeout(s.backgroundCtx, 30*time.Minute)
	run := &Run{service: s, ctx: runCtx, cancel: cancel, actor: actor, token: token, conversation: conversation, model: model, history: history, summaryThrough: checkpoint.Through, turn: turn, toolVersion: toolVersion, executionEvent: opt.executionEvent}
	// Register before releasing the database admission. Stop cannot miss an
	// admitted run; stop waits for this same mutex before looking it up.
	commitAttempted = true
	s.mu.Lock()
	if err := tx.Commit(); err != nil {
		s.mu.Unlock()
		cancel()
		return nil, err
	}
	run.display.phase = "waiting"
	run.display.runDone = runCtx.Done()
	s.Library.FinishImages(&pending, true)
	s.active[turn.ID] = activeRun{conversation: conversation, user: actor.ID, cancel: cancel, display: &run.display}
	s.mu.Unlock()
	admitted = true
	return run, nil
}

func (r *Run) Execute(emit func(Event) error) Turn {
	r.once.Do(func() { r.execute(emit) })
	return r.turn
}

func (r *Run) execute(emit func(Event) error) {
	s := r.service
	defer func() {
		r.cancel()
		s.mu.Lock()
		delete(s.active, r.turn.ID)
		s.mu.Unlock()
		<-s.slots
		if r.turn.Status == "completed" {
			s.startMessageContinuation(r.conversation)
		} else {
			s.interruptMessages(r.conversation, r.turn.ID, "原轮次未完成，消息未自动发送")
		}
	}()
	go r.watch()
	snapshot := r.turn
	snapshot.Images = imageViews(r.turn.Images)
	_ = emit(Event{Type: "start", TurnID: r.turn.ID, Phase: "waiting", Turn: &snapshot})
	display := &r.display
	progressDirty := false
	saveProgress := func() error {
		if !progressDirty {
			return nil
		}
		segments, err := json.Marshal(display.segments)
		if err != nil {
			return err
		}
		progressCtx, cancel := context.WithTimeout(r.ctx, 3*time.Second)
		defer cancel()
		if _, err := s.db.ExecContext(progressCtx, "UPDATE ai_turns SET segments=$2 WHERE id=$1 AND status='running'", r.turn.ID, string(segments)); err != nil {
			return err
		}
		progressDirty = false
		return nil
	}
	progressCtx, stopProgress := context.WithCancel(r.ctx)
	progressDone := make(chan struct{})
	go func() {
		defer close(progressDone)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-progressCtx.Done():
				return
			case <-ticker.C:
				display.mu.Lock()
				_ = saveProgress()
				display.mu.Unlock()
			}
		}
	}()
	updateDisplay := func(event *Event) (bool, error) {
		display.mu.Lock()
		defer display.mu.Unlock()
		if event.Type == "cache_usage" || event.Type == "context_usage" {
			if event.CacheUsage != nil {
				display.cache = event.CacheUsage
				display.reading = event.CacheUsage.Reading
			} else {
				display.reading = event.Reading
			}
			event.Phase, event.TurnID = display.phase, r.turn.ID
			display.journal.publish(event)
			return true, nil
		}
		if event.Reading != nil {
			display.reading = event.Reading
		}
		phase := event.Phase
		switch event.Type {
		case "compacting":
			display.compacting = true
		case "compacted":
			display.compacting = false
			phase = "waiting"
		case "thinking":
			display.thinking.WriteString(event.Text)
			phase = "reasoning"
		case "thinking_done":
			if display.thinking.Len() == 0 {
				return false, nil
			}
			phase = "waiting"
		case "reasoning":
			if !isPublicSummaryState(event.SummaryState) {
				return false, nil
			}
			if event.SummaryState != "done" {
				phase = "reasoning"
			}
		case "text":
			phase = "output"
		case "tool":
			phase = "tool"
		}
		if event.Type == "phase" && phase == display.phase {
			return false, nil
		}
		if event.Type != "thinking" && !(event.Type == "phase" && phase == "reasoning") {
			display.clearThinking()
		}
		if phase != "" {
			if phase != "reasoning" && display.phase == "reasoning" {
				finishReasoning(display.segments, time.Now())
				progressDirty = true
			}
			display.phase = phase
		}
		event.Phase, event.TurnID = display.phase, r.turn.ID
		newSegment := false
		if event.Type == "text" || event.Type == "reasoning" {
			progressDirty = true
			if event.Type != "reasoning" {
				finishReasoning(display.segments, time.Now())
			}
			newSegment = display.appendText(*event, time.Now())
		} else if event.Type == "web_sources" {
			display.segments = append(display.segments, Segment{Type: event.Type, WebSources: event.WebSources})
			progressDirty = true
			newSegment = true
		} else if event.Type == "compacted" {
			display.segments = append(display.segments, Segment{Type: "compacted"})
			progressDirty = true
			newSegment = true
		} else if event.Type == "summary_done" {
			if segment := latestPublicSummary(display.segments); segment != nil {
				segment.SummaryState = "done"
				finishReasoning(display.segments, time.Now())
				progressDirty = true
			}
		} else if event.Type == "tool" && event.Tool != nil && event.Tool.Status == "running" {
			finishReasoning(display.segments, time.Now())
			display.segments = append(display.segments, Segment{Type: "tool", ToolID: event.Tool.ID})
			progressDirty = true
		} else if event.Type == "user_message" && event.Message != nil {
			finishReasoning(display.segments, time.Now())
			display.segments = append(display.segments, Segment{Type: "user_message", MessageID: event.Message.ID})
			progressDirty = true
		}
		if event.Type == "tool" || event.Type == "user_message" || newSegment {
			if err := saveProgress(); err != nil {
				return false, err
			}
		}
		display.journal.publish(event)
		return true, nil
	}
	var emitMu sync.Mutex
	orderedEmit := func(event Event) error {
		emitMu.Lock()
		defer emitMu.Unlock()
		send, err := updateDisplay(&event)
		if err != nil || !send {
			return err
		}
		return emit(event)
	}
	result, err := r.generate(orderedEmit)
	stopProgress()
	<-progressDone
	display.mu.Lock()
	display.clearThinking()
	finishReasoning(display.segments, time.Now())
	r.turn.Segments = slices.Clone(display.segments)
	display.mu.Unlock()
	r.turn.Output, r.turn.ReasoningSummary, r.turn.Usage = result.output, result.reasoning, result.usage
	r.turn.Status = "completed"
	if err != nil {
		r.turn.Status = "failed"
		r.turn.Error = safeRunError(err)
	}
	if r.ctx.Err() != nil {
		r.turn.Status = "cancelled"
		r.turn.Error = turnStopped
	}
	r.turn.restoreSummaryState()
	var encrypted []byte
	if r.turn.Status == "completed" {
		encrypted = s.vault.Seal(fmt.Sprintf("ai-turn:%d", r.turn.ID), result.native)
	} else if r.turn.Status == "cancelled" && r.model.Protocol == "responses" && len(r.sent) > 0 {
		if prefix, e := json.Marshal(nativeHistory{Version: 1, Items: r.sent}); e == nil && len(prefix) <= outputByteLimit(r.model)*2 {
			encrypted = s.vault.Seal(fmt.Sprintf("ai-turn:%d", r.turn.ID), prefix)
		}
	}
	usage, _ := json.Marshal(r.turn.Usage)
	segments, _ := json.Marshal(r.turn.Segments)
	if r.turn.Segments == nil {
		segments = []byte("[]")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, saveErr := s.db.BeginTx(ctx, nil)
	if saveErr == nil {
		defer tx.Rollback()
		var locked idgen.ID
		saveErr = tx.QueryRowContext(ctx, "SELECT id FROM ai_conversations WHERE id=$1 FOR UPDATE", r.conversation).Scan(&locked)
		if saveErr == nil {
			_, saveErr = tx.ExecContext(ctx, "UPDATE ai_turns SET accepting_inputs=false WHERE id=$1", r.turn.ID)
		}
		if saveErr == nil && r.turn.Status != "completed" {
			_, saveErr = tx.ExecContext(ctx, "UPDATE ai_user_messages SET status='interrupted',error='原轮次未完成，消息未自动发送' WHERE conversation_id=$1 AND status='pending'", r.conversation)
		}
		if saveErr == nil {
			_, saveErr = tx.ExecContext(ctx, "UPDATE ai_tool_calls SET status='interrupted',finished_at=now() WHERE turn_id=$1 AND status='running'", r.turn.ID)
		}
		if saveErr == nil {
			saveErr = tx.QueryRowContext(ctx, `UPDATE ai_turns SET output=$2,reasoning_summary=$3,status=$4,encrypted_native=$5,usage=$6,error=$7,segments=$8,finished_at=now() WHERE id=$1 AND status='running' RETURNING finished_at`,
				r.turn.ID, r.turn.Output, r.turn.ReasoningSummary, r.turn.Status, encrypted, string(usage), r.turn.Error, string(segments)).Scan(&r.turn.FinishedAt)
		}
		if saveErr == nil {
			_, saveErr = tx.ExecContext(ctx, "UPDATE ai_conversations SET updated_at=now() WHERE id=$1", r.conversation)
		}

		if saveErr == nil {
			saveErr = tx.Commit()
		}
	}
	if saveErr != nil {
		// Do not report a durable completion when storage failed. Startup marks
		// the remaining running row interrupted; no implicit replay is possible.
		r.turn.Status, r.turn.Error = "interrupted", turnSaveFailed
		r.turn.FinishedAt = nil
	}
	// Ending audit is best effort after preserving the factual result. Audit
	// failure cannot roll an actual provider response back into running state.
	auditCtx, stopAudit := context.WithTimeout(context.Background(), 3*time.Second)
	finish := auth.CompletionAudit(r.actor.ID, r.turn.Status, fmt.Sprintf("turn=%d status=%s", r.turn.ID, r.turn.Status))
	finish.OperationID = fmt.Sprintf("turn:%d", r.turn.ID)
	_ = s.audit.AuditEvent(auditCtx, r.actor.Username, "ai.chat.finish", fmt.Sprint(r.conversation), finish)
	stopAudit()
	viewCtx, stopViews := context.WithTimeout(context.Background(), 3*time.Second)
	defer stopViews()
	if saveErr == nil {
		if cache, err := s.conversationCache(viewCtx, r.conversation); err == nil {
			r.turn.ConversationCache = &cache
		}
		views, err := s.loadToolViews(viewCtx, r.turn.ID)
		if err == nil {
			r.turn.Tools = views
		}
		r.turn.BackgroundPending, _ = s.backgroundPending(viewCtx, r.conversation)
		if s.execution != nil && hasFileEdit(r.turn.Tools) {
			r.turn.FileChanges, _ = s.execution.FileChanges(viewCtx, r.actor, r.conversation, r.turn.ID)
		}
		if s.memory != nil && hasMemoryMutation(r.turn.Tools) {
			r.turn.MemoryChanges, _ = s.memory.ChangesForTurn(viewCtx, r.actor, r.conversation, r.turn.ID)
		}
	}
	if s.messageSession(viewCtx, r.actor, r.token) != nil {
		r.turn.Output, r.turn.ReasoningSummary, r.turn.Tools = "", "", nil
		r.turn.Segments = nil
		r.turn.FileChanges = nil
		r.turn.MemoryChanges = nil
		r.turn.UserMessages = nil
		r.turn.Error = authz.ErrDenied.Error()
	}
	r.turn.Phase = terminalPhase(r.turn.Status)
	r.turn.restoreSummaryState()
	r.turn.presentError()
	completed := r.turn
	completed.Images = imageViews(r.turn.Images)
	done := Event{Type: "done", Phase: completed.Phase, TurnID: completed.ID, Turn: &completed}
	display.mu.Lock()
	display.phase = completed.Phase
	display.journal.publish(&done)
	display.mu.Unlock()
	if emit(done) == nil && completed.Status == "completed" && saveErr == nil {
		r.startTitle()
	}
}

func (r *Run) watch() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(r.ctx, 3*time.Second)
			valid := r.authorized(ctx) == nil
			cancel()
			if !valid {
				r.cancel()
				return
			}
		}
	}
}

func (s *Service) Stop(ctx context.Context, actor *auth.User, conversation idgen.ID, tokens ...string) error {
	if err := s.CheckConversation(ctx, actor, conversation); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var locked, compactID idgen.ID
	if err := tx.QueryRowContext(ctx, `SELECT id,CASE WHEN compaction_usage->'operation'->>'status'='running'
		THEN (compaction_usage->'operation'->>'operation_id')::bigint ELSE 0 END
		FROM ai_conversations WHERE id=$1 AND user_id=$2 FOR UPDATE`, conversation, actor.ID).Scan(&locked, &compactID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE ai_conversations SET execution_auto_resume=false WHERE id=$1", conversation); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE ai_user_messages SET status='cancelled',error='会话已停止，消息未自动发送' WHERE conversation_id=$1 AND status='pending'", conversation); err != nil {
		return err
	}
	// Leave a durable tombstone for every pre-Stop execution, including one
	// whose completion callback has been selected but has not reached the DB.
	if _, err := tx.ExecContext(ctx, `INSERT INTO ai_execution_notifications(execution_id,conversation_id,user_id,status)
SELECT id,conversation_id,user_id,'cancelled' FROM execution_operations
WHERE conversation_id=$1 AND user_id=$2 AND action IN ('execute_shell','workspace_execute_shell')
ON CONFLICT(execution_id) DO UPDATE SET status='cancelled'
WHERE ai_execution_notifications.status IN ('waiting','pending')`, conversation, actor.ID); err != nil {
		return err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "ai.chat.stop", fmt.Sprint(conversation), auth.UserAudit(actor.ID, "requested", "")); err != nil {
		return err
	}
	var turnID, throughTurn idgen.ID
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(max(id) FILTER(WHERE status='running'),0),COALESCE(max(id),0) FROM ai_turns WHERE conversation_id=$1 AND user_id=$2", conversation, actor.ID).Scan(&turnID, &throughTurn); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.clearMessageSessions(conversation, throughTurn)
	s.mu.Lock()
	if run, ok := s.active[turnID]; ok && run.user == actor.ID {
		run.cancel()
	}
	if cmd := s.compactions[conversation]; cmd != nil && cmd.id == compactID {
		cmd.cancel()
	}
	s.mu.Unlock()
	if len(tokens) > 0 && s.execution != nil {
		return s.execution.CancelConversationExecutions(ctx, actor, tokens[0], conversation)
	}
	return nil
}
