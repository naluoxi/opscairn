package memory

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

const indexInterval = 2 * time.Second

var errEmbeddingProvider = errors.New("memory embedding request failed")
var errEmbeddingDimensions = errors.New("memory embedding returned an unexpected dimension count")

var embeddingClient = &http.Client{
	Timeout:       15 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type embedding struct {
	literal string
	dim     int
}

type embeddingJob struct {
	id      idgen.ID
	version idgen.Long
	claim   idgen.ID
	content string
}

func (s *Service) WithEmbeddings(settings *systemsettings.Service) *Service {
	s.embeddingConfig = settings.MemoryEmbeddingConfig
	s.embeddingChanged = settings.MemoryEmbeddingChanges()
	s.embed = requestEmbedding
	return s
}

func TestEmbedding(ctx context.Context, cfg systemsettings.MemoryEmbeddingConfig) error {
	_, err := requestEmbedding(ctx, cfg, "OpsCairn embedding connection test")
	return err
}

func requestEmbedding(ctx context.Context, cfg systemsettings.MemoryEmbeddingConfig, input string) (embedding, error) {
	body, err := json.Marshal(struct {
		Model          string `json:"model"`
		Input          string `json:"input"`
		EncodingFormat string `json:"encoding_format"`
		Dimensions     int    `json:"dimensions,omitempty"`
	}{cfg.Model, input, "float", cfg.Dimensions})
	if err != nil {
		return embedding{}, errEmbeddingProvider
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.BaseURL+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return embedding{}, errEmbeddingProvider
	}
	if len(cfg.APIKey) != 0 {
		req.Header.Set("Authorization", "Bearer "+string(cfg.APIKey))
	}
	req.Header.Set("Content-Type", "application/json")
	client, closeIdle, err := cfg.Proxy.Client(embeddingClient)
	if err != nil {
		return embedding{}, err
	}
	defer closeIdle()
	resp, err := client.Do(req)
	if err != nil {
		if cfg.Proxy.Configured() && ctx.Err() == nil {
			return embedding{}, outboundproxy.ErrRoute
		}
		return embedding{}, errEmbeddingProvider
	}
	defer resp.Body.Close()
	if cfg.Proxy.Configured() && resp.StatusCode == http.StatusProxyAuthRequired {
		return embedding{}, outboundproxy.ErrRoute
	}
	if resp.StatusCode != http.StatusOK {
		return embedding{}, errEmbeddingProvider
	}
	var value struct {
		Data []struct {
			Vector []float32 `json:"embedding"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&value) != nil || len(value.Data) != 1 {
		return embedding{}, errEmbeddingProvider
	}
	vector := value.Data[0].Vector
	if cfg.Dimensions != 0 && len(vector) != cfg.Dimensions {
		return embedding{}, errEmbeddingDimensions
	}
	if len(vector) == 0 || len(vector) > systemsettings.MaxMemoryEmbeddingDimensions {
		return embedding{}, errEmbeddingProvider
	}
	var literal strings.Builder
	var nonzero bool
	literal.WriteByte('[')
	for i, number := range vector {
		if math.IsNaN(float64(number)) || math.IsInf(float64(number), 0) {
			return embedding{}, errEmbeddingProvider
		}
		nonzero = nonzero || number != 0
		if i != 0 {
			literal.WriteByte(',')
		}
		literal.WriteString(strconv.FormatFloat(float64(number), 'g', -1, 32))
	}
	if !nonzero {
		return embedding{}, errEmbeddingProvider
	}
	literal.WriteByte(']')
	return embedding{literal.String(), len(vector)}, nil
}

func indexContent(summary, body string) string {
	content := summary + "\n" + body
	const maxBytes = 8000
	if len(content) <= maxBytes {
		return content
	}
	end := maxBytes
	for !utf8.RuneStart(content[end]) {
		end--
	}
	return content[:end]
}

// A shared lock fences queue mutations against an administrator changing the configuration.
func lockEmbeddingConfig(ctx context.Context, tx *sql.Tx, version idgen.Long) error {
	var current idgen.Long
	return tx.QueryRowContext(ctx, `SELECT version FROM system_settings WHERE key=$1 AND version=$2
AND value @> '{"enabled":true}' FOR SHARE`, systemsettings.MemoryEmbeddingKey, version).Scan(&current)
}

func (s *Service) claimEmbedding(ctx context.Context, configVersion idgen.Long) (embeddingJob, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return embeddingJob{}, err
	}
	defer tx.Rollback()
	if err := lockEmbeddingConfig(ctx, tx, configVersion); err != nil {
		return embeddingJob{}, err
	}
	claim := s.ids.NewID()
	var job embeddingJob
	var summary, body string
	err = tx.QueryRowContext(ctx, `WITH candidate AS (
 SELECT m.id,m.version,m.summary,m.body FROM memory_entries m
 LEFT JOIN memory_embedding_indexes i ON i.entry_id=m.id
 WHERE m.deleted_at IS NULL AND (i.entry_id IS NULL OR i.entry_version<>m.version OR i.config_version<>$1
   OR i.status='pending' OR (i.status='processing' AND i.lease_until<=now()))
 ORDER BY (i.status='pending' AND i.config_version=$1) DESC NULLS LAST,m.id
 LIMIT 1 FOR NO KEY UPDATE OF m SKIP LOCKED
), claimed AS (
 INSERT INTO memory_embedding_indexes AS i(entry_id,entry_version,config_version,status,claim,lease_until)
 SELECT id,version,$1,'processing',$2,now()+interval '1 minute' FROM candidate
 ON CONFLICT(entry_id) DO UPDATE SET entry_version=excluded.entry_version,config_version=excluded.config_version,
   status='processing',claim=excluded.claim,lease_until=excluded.lease_until,failure_reason=NULL,
   embedding=CASE WHEN i.entry_version=excluded.entry_version AND i.config_version=excluded.config_version THEN i.embedding END,
   dimensions=CASE WHEN i.entry_version=excluded.entry_version AND i.config_version=excluded.config_version THEN i.dimensions END
 WHERE i.entry_version<excluded.entry_version OR i.config_version<excluded.config_version OR i.status='pending'
   OR (i.status='processing' AND i.lease_until<=now())
 RETURNING entry_id
) SELECT c.id,c.version,c.summary,c.body FROM candidate c JOIN claimed i ON i.entry_id=c.id`, configVersion, claim).
		Scan(&job.id, &job.version, &summary, &body)
	if err != nil {
		return embeddingJob{}, err
	}
	job.claim = claim
	job.content = indexContent(summary, body)
	return job, tx.Commit()
}

func (s *Service) finishEmbedding(ctx context.Context, configVersion idgen.Long, job embeddingJob, vector embedding, failure error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockEmbeddingConfig(ctx, tx, configVersion); err != nil {
		return err
	}
	var revision idgen.Long
	if err := tx.QueryRowContext(ctx, `SELECT version FROM memory_entries WHERE id=$1 AND version=$2
AND deleted_at IS NULL FOR SHARE`, job.id, job.version).Scan(&revision); err != nil {
		return err
	}
	reason := ""
	if errors.Is(failure, errEmbeddingDimensions) {
		reason = "dimension_mismatch"
	} else if failure != nil {
		reason = "provider_failed"
	}
	_, err = tx.ExecContext(ctx, `WITH finished AS (
UPDATE memory_embedding_indexes SET claim=NULL,lease_until=NULL,
status=CASE WHEN $5<>'' THEN 'failed' ELSE 'ready' END,
embedding=CASE WHEN $5<>'' THEN embedding ELSE $6 END,
dimensions=CASE WHEN $5<>'' THEN dimensions ELSE $7 END,failure_reason=NULLIF($5,'')
WHERE entry_id=$1 AND entry_version=$2 AND config_version=$3 AND claim=$4
RETURNING entry_id,entry_version,config_version
)
UPDATE memory_embedding_rebuild_targets AS t SET outcome=COALESCE(NULLIF($5,''),'ready')
FROM finished f WHERE t.entry_id=f.entry_id AND t.entry_version=f.entry_version
AND t.config_version=f.config_version AND t.outcome IS NULL`,
		job.id, job.version, configVersion, job.claim, reason, vector.literal, vector.dim)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) wakeEmbeddings() {
	select {
	case s.embeddingWake <- struct{}{}:
	default:
	}
}

// A restarted worker can find a still-valid lease with no new mutation to
// wake it. Do not let backoff postpone recovery until the next full scan.
func (s *Service) embeddingPoll(ctx context.Context, version idgen.Long, idle time.Duration) time.Duration {
	var seconds sql.NullFloat64
	err := s.db.QueryRowContext(ctx, `SELECT EXTRACT(EPOCH FROM (min(i.lease_until)-now()))::double precision
FROM memory_embedding_indexes i JOIN memory_entries m ON m.id=i.entry_id AND m.version=i.entry_version
WHERE i.status='processing' AND i.config_version=$1 AND m.deleted_at IS NULL`, version).Scan(&seconds)
	if err != nil || !seconds.Valid {
		return idle
	}
	return min(idle, max(indexInterval, time.Duration(seconds.Float64*float64(time.Second))))
}

// RunEmbeddings finds missing and outdated indexes even when a writer exits or an older node wrote the revision.
func (s *Service) RunEmbeddings(ctx context.Context) {
	if s.embeddingConfig == nil {
		return
	}
	idle := indexInterval
	for ctx.Err() == nil {
		delay := idle
		cfg, err := s.embeddingConfig(ctx)
		if err == nil && cfg.Version != 0 {
			job, err := s.claimEmbedding(ctx, cfg.Version)
			if err == nil {
				latest, err := s.embeddingConfig(ctx)
				if err == nil && latest.Version == cfg.Version {
					vector, err := s.embed(ctx, cfg, job.content)
					if ctx.Err() == nil {
						_ = s.finishEmbedding(ctx, cfg.Version, job, vector, err)
					}
				}
				idle = indexInterval
				continue
			}
			if idle > indexInterval && errors.Is(err, sql.ErrNoRows) {
				delay = s.embeddingPoll(ctx, cfg.Version, idle)
			}
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.embeddingChanged:
			timer.Stop()
			idle = indexInterval
		case <-s.embeddingWake:
			timer.Stop()
			idle = indexInterval
		case <-timer.C:
			idle = min(2*idle, time.Minute)
		}
	}
}

type EmbeddingCounts struct {
	Pending           idgen.Long `json:"pending"`
	Processing        idgen.Long `json:"processing"`
	Ready             idgen.Long `json:"ready"`
	Failed            idgen.Long `json:"failed"`
	DimensionMismatch idgen.Long `json:"dimension_mismatch"`
}

type EmbeddingRebuildStatus struct {
	ID idgen.ID `json:"id"`
	EmbeddingCounts
}

type EmbeddingIndexStatus struct {
	Version idgen.Long `json:"version"`
	EmbeddingCounts
	Batch *EmbeddingRebuildStatus `json:"batch,omitempty"`
}

// EmbeddingStatus summarizes current work, including revisions the worker has yet to claim.
func (s *Service) EmbeddingStatus(ctx context.Context, actor *auth.User) (EmbeddingIndexStatus, error) {
	current, err := s.currentActor(ctx, s.db, actor, false)
	if err != nil {
		return EmbeddingIndexStatus{}, err
	}
	if current.Role != "admin" {
		return EmbeddingIndexStatus{}, ErrDenied
	}
	var result EmbeddingIndexStatus
	var batch EmbeddingRebuildStatus
	err = s.db.QueryRowContext(ctx, `WITH cfg AS (
 SELECT version FROM system_settings WHERE key=$1 AND value @> '{"enabled":true}'
 AND EXISTS(SELECT 1 FROM pg_extension WHERE extname='vector')
), latest AS (
 SELECT COALESCE(MAX(batch_id),0) AS id FROM memory_embedding_rebuild_targets WHERE config_version=(SELECT version FROM cfg)
), states AS (
 SELECT CASE WHEN i.entry_id IS NULL OR (i.status='processing' AND i.lease_until<=now()) THEN 'pending'
             WHEN i.status='failed' THEN COALESCE(i.failure_reason,'provider_failed') ELSE i.status END AS state,
        t.batch_id,t.outcome
 FROM cfg CROSS JOIN memory_entries m
 LEFT JOIN memory_embedding_indexes i ON i.entry_id=m.id AND i.entry_version=m.version AND i.config_version=cfg.version
 LEFT JOIN memory_embedding_rebuild_targets t ON t.entry_id=m.id AND t.entry_version=m.version
      AND t.config_version=cfg.version AND t.batch_id=(SELECT id FROM latest)
 WHERE m.deleted_at IS NULL
), batch_states AS (
 SELECT state,batch_id,COALESCE(outcome,CASE WHEN state='processing' THEN 'processing' ELSE 'pending' END) AS batch_state
 FROM states
)
SELECT COALESCE((SELECT version FROM cfg),0),(SELECT id FROM latest),
 count(*) FILTER (WHERE state='pending'),
 count(*) FILTER (WHERE state='processing'),
 count(*) FILTER (WHERE state='ready'),
 count(*) FILTER (WHERE state IN ('provider_failed','dimension_mismatch')),
 count(*) FILTER (WHERE state='dimension_mismatch'),
 count(*) FILTER (WHERE batch_id IS NOT NULL AND batch_state='pending'),
 count(*) FILTER (WHERE batch_id IS NOT NULL AND batch_state='processing'),
 count(*) FILTER (WHERE batch_id IS NOT NULL AND batch_state='ready'),
 count(*) FILTER (WHERE batch_id IS NOT NULL AND batch_state IN ('provider_failed','dimension_mismatch')),
 count(*) FILTER (WHERE batch_id IS NOT NULL AND batch_state='dimension_mismatch')
FROM batch_states`, systemsettings.MemoryEmbeddingKey).Scan(&result.Version, &batch.ID, &result.Pending, &result.Processing,
		&result.Ready, &result.Failed, &result.DimensionMismatch,
		&batch.Pending, &batch.Processing, &batch.Ready, &batch.Failed, &batch.DimensionMismatch)
	if batch.ID != 0 {
		result.Batch = &batch
	}
	return result, err
}

type EmbeddingQueueReceipt struct {
	Queued  idgen.Long `json:"queued"`
	BatchID idgen.ID   `json:"batch_id,omitempty"`
}

type EmbeddingRebuildFailure struct {
	ID       idgen.ID `json:"id"`
	Summary  string   `json:"summary"`
	Reason   string   `json:"reason"`
	CanWrite bool     `json:"can_write"`
}

type EmbeddingRebuildFailures struct {
	Items []EmbeddingRebuildFailure `json:"items"`
	Next  idgen.ID                  `json:"next,omitempty"`
}

// RebuildFailures returns only current, readable revisions of the selected batch.
func (s *Service) RebuildFailures(ctx context.Context, actor *auth.User, batch, after idgen.ID) (EmbeddingRebuildFailures, error) {
	current, err := s.currentActor(ctx, s.db, actor, false)
	if err != nil {
		return EmbeddingRebuildFailures{}, err
	}
	if current.Role != "admin" {
		return EmbeddingRebuildFailures{}, ErrDenied
	}
	const limit = 50
	rows, err := s.db.QueryContext(ctx, `SELECT m.id,m.summary,t.outcome,`+writeAccess+`
FROM memory_embedding_rebuild_targets t JOIN memory_entries m ON m.id=t.entry_id AND m.version=t.entry_version
JOIN system_settings cfg ON cfg.key=$2 AND cfg.version=t.config_version AND cfg.value @> '{"enabled":true}'
JOIN users u ON u.id=$1 AND u.role='admin' LEFT JOIN hosts h ON h.id=m.host_id
WHERE t.batch_id=$3 AND t.outcome IN ('provider_failed','dimension_mismatch') AND m.deleted_at IS NULL
AND m.id>$4 AND `+readAccess+` ORDER BY m.id LIMIT $5`, current.ID, systemsettings.MemoryEmbeddingKey, batch, after, limit+1)
	if err != nil {
		return EmbeddingRebuildFailures{}, err
	}
	defer rows.Close()
	page := EmbeddingRebuildFailures{Items: []EmbeddingRebuildFailure{}}
	for rows.Next() {
		if len(page.Items) == limit {
			page.Next = page.Items[limit-1].ID
			break
		}
		var item EmbeddingRebuildFailure
		if err := rows.Scan(&item.ID, &item.Summary, &item.Reason, &item.CanWrite); err != nil {
			return EmbeddingRebuildFailures{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}

// QueueEmbedding schedules a retry or rebuild without modifying memory history or removing an eligible result.
// ID zero denotes a batch rebuild and requires a current administrator.
func (s *Service) QueueEmbedding(ctx context.Context, actor *auth.User, id idgen.ID, retry bool) (EmbeddingQueueReceipt, error) {
	return s.queueEmbedding(ctx, actor, id, retry, 0)
}

func (s *Service) RetryRebuildTarget(ctx context.Context, actor *auth.User, id, batch idgen.ID) (EmbeddingQueueReceipt, error) {
	if id <= 0 || batch <= 0 {
		return EmbeddingQueueReceipt{}, ErrInvalid
	}
	return s.queueEmbedding(ctx, actor, id, false, batch)
}

func (s *Service) queueEmbedding(ctx context.Context, actor *auth.User, id idgen.ID, retry bool, batch idgen.ID) (EmbeddingQueueReceipt, error) {
	if id < 0 || (id == 0 && retry) || s.embeddingConfig == nil {
		return EmbeddingQueueReceipt{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return EmbeddingQueueReceipt{}, err
	}
	defer tx.Rollback()
	current, err := s.currentActor(ctx, tx, actor, true)
	if err != nil {
		return EmbeddingQueueReceipt{}, err
	}
	if (id == 0 || batch != 0) && current.Role != "admin" {
		return EmbeddingQueueReceipt{}, ErrDenied
	}
	var version idgen.Long
	lock := " FOR SHARE"
	if id == 0 || batch != 0 {
		// Serialize explicit batches and keep workers from finishing a target during replacement.
		lock = " FOR NO KEY UPDATE"
	}
	err = tx.QueryRowContext(ctx, `SELECT version FROM system_settings WHERE key=$1 AND value @> '{"enabled":true}'
AND EXISTS(SELECT 1 FROM pg_extension WHERE extname='vector')`+lock, systemsettings.MemoryEmbeddingKey).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return EmbeddingQueueReceipt{}, ErrEmbeddingDisabled
	}
	if err != nil {
		return EmbeddingQueueReceipt{}, err
	}
	if id != 0 {
		entry, err := readEntry(ctx, tx, current.ID, id, true)
		if err != nil {
			return EmbeddingQueueReceipt{}, err
		}
		if !entry.CanWrite {
			return EmbeddingQueueReceipt{}, ErrDenied
		}
		if entry.DeletedAt != nil {
			return EmbeddingQueueReceipt{}, ErrConflict
		}
		if batch != 0 {
			var target idgen.ID
			err = tx.QueryRowContext(ctx, `UPDATE memory_embedding_rebuild_targets SET outcome=NULL
WHERE entry_id=$1 AND entry_version=$2 AND config_version=$3 AND batch_id=$4
AND outcome IN ('provider_failed','dimension_mismatch') RETURNING entry_id`, id, entry.Version, version, batch).Scan(&target)
			if errors.Is(err, sql.ErrNoRows) {
				return EmbeddingQueueReceipt{}, ErrConflict
			}
			if err != nil {
				return EmbeddingQueueReceipt{}, err
			}
		}
	}
	receipt := EmbeddingQueueReceipt{BatchID: batch}
	query := `INSERT INTO memory_embedding_indexes AS i(entry_id,entry_version,config_version,status)
SELECT m.id,m.version,$2,'pending' FROM memory_entries m WHERE ($1::bigint=0 OR m.id=$1) AND m.deleted_at IS NULL
AND (NOT $3 OR EXISTS(SELECT 1 FROM memory_embedding_indexes old WHERE old.entry_id=m.id
 AND old.entry_version=m.version AND old.config_version=$2 AND old.status='failed')) ORDER BY m.id
ON CONFLICT(entry_id) DO UPDATE SET entry_version=excluded.entry_version,config_version=excluded.config_version,
 status='pending',claim=NULL,lease_until=NULL,failure_reason=NULL,
 embedding=CASE WHEN i.entry_version=excluded.entry_version AND i.config_version=excluded.config_version THEN i.embedding END,
 dimensions=CASE WHEN i.entry_version=excluded.entry_version AND i.config_version=excluded.config_version THEN i.dimensions END
WHERE i.entry_version<=excluded.entry_version AND i.config_version<=excluded.config_version AND (NOT $3 OR i.status='failed')`
	args := []any{id, version, retry}
	if id == 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM memory_embedding_rebuild_targets`); err != nil {
			return EmbeddingQueueReceipt{}, err
		}
		receipt.BatchID = s.ids.NewID()
		args = append(args, receipt.BatchID)
		query = `WITH queued AS (` + query + ` RETURNING entry_id,entry_version,config_version)
INSERT INTO memory_embedding_rebuild_targets(entry_id,entry_version,config_version,batch_id)
SELECT entry_id,entry_version,config_version,$4 FROM queued`
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return EmbeddingQueueReceipt{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return EmbeddingQueueReceipt{}, err
	}
	if (retry || batch != 0) && count == 0 {
		return EmbeddingQueueReceipt{}, ErrConflict
	}
	receipt.Queued = idgen.Long(count)
	if count == 0 {
		receipt.BatchID = 0
	}
	if count > 0 {
		if s.audit == nil {
			return EmbeddingQueueReceipt{}, auth.ErrAuditUnavailable
		}
		action := "memory.embedding.rebuild"
		if retry || batch != 0 {
			action = "memory.embedding.retry"
		}
		detail := auth.AuditDetail{ActorType: "user", ActorID: current.ID, Outcome: "succeeded",
			ResourceType: "memory", Revision: version, UpdatedRows: strconv.FormatInt(count, 10)}
		target := strconv.FormatInt(int64(id), 10)
		if id == 0 {
			detail.ResourceType = "system_setting"
			target = systemsettings.MemoryEmbeddingKey
		}
		if err := s.audit.AuditEventInTx(ctx, tx, current.Username, action, target, detail); err != nil {
			return EmbeddingQueueReceipt{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return receipt, err
	}
	if count > 0 {
		s.wakeEmbeddings()
	}
	return receipt, nil
}
