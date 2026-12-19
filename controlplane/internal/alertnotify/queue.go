package alertnotify

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
)

// EnqueueTx performs no I/O outside the supplied event transaction. Missing
// credentials never prevent recording an alert: workers fail safely instead.
func (s *Service) EnqueueTx(ctx context.Context, tx *sql.Tx, event monitoralerts.Event) error {
	if event.Phase == "closed" || event.NotificationSuppressed {
		return nil
	}
	body, err := marshalEvent(event)
	if err != nil {
		return err
	}
	if tx == nil {
		return ErrInvalid
	}
	active, err := monitoralerts.MaintenanceActiveTx(ctx, tx, event.HostID)
	if err != nil {
		return err
	}
	if active {
		return nil
	}
	var enabled bool
	var version idgen.Long
	err = tx.QueryRowContext(ctx, "SELECT enabled,version FROM alert_webhook_config WHERE singleton FOR SHARE").Scan(&enabled, &version)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !enabled) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO alert_webhook_deliveries(event_id,config_version,payload,status)
VALUES($1,$2,$3,'pending') ON CONFLICT(event_id) DO NOTHING`, event.ID, version, body)
	return err
}

type DeliveryPage struct {
	Items      []Delivery `json:"items"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

func (s *Service) ListDeliveries(ctx context.Context, actor *auth.User, limit int, cursor string) (DeliveryPage, error) {
	tx, _, err := s.adminTx(ctx, actor)
	if err != nil {
		return DeliveryPage{}, err
	}
	defer tx.Rollback()
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	query := `SELECT event_id,config_version,status,attempts,code,http_status,
CASE WHEN status='pending' THEN next_attempt_at END,updated_at,delivered_at,created_at
FROM alert_webhook_deliveries`
	args := []any{limit + 1}
	if cursor != "" {
		if len(cursor) > 96 {
			return DeliveryPage{}, ErrInvalid
		}
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil {
			return DeliveryPage{}, ErrInvalid
		}
		stamp, key, _ := strings.Cut(string(raw), "|")
		createdAt, dateErr := time.Parse(time.RFC3339Nano, stamp)
		eventID, idErr := strconv.ParseInt(key, 10, 64)
		if dateErr != nil || idErr != nil || eventID <= 0 {
			return DeliveryPage{}, ErrInvalid
		}
		query += " WHERE (created_at,event_id) < ($2,$3)"
		args = append(args, createdAt, eventID)
	}
	query += " ORDER BY created_at DESC,event_id DESC LIMIT $1"
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return DeliveryPage{}, err
	}
	defer rows.Close()
	page := DeliveryPage{Items: make([]Delivery, 0, limit)}
	var lastCreatedAt time.Time
	for rows.Next() {
		if len(page.Items) == limit {
			key := lastCreatedAt.UTC().Format(time.RFC3339Nano) + "|" + strconv.FormatInt(int64(page.Items[limit-1].EventID), 10)
			page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(key))
			break
		}
		var item Delivery
		if err := rows.Scan(&item.EventID, &item.ConfigVersion, &item.Status, &item.Attempts, &item.Code, &item.HTTPStatus, &item.NextAttemptAt, &item.UpdatedAt, &item.DeliveredAt, &lastCreatedAt); err != nil {
			return DeliveryPage{}, err
		}
		page.Items = append(page.Items, item)
	}
	if err := rows.Close(); err != nil {
		return DeliveryPage{}, err
	}
	if err := rows.Err(); err != nil {
		return DeliveryPage{}, err
	}
	return page, tx.Commit()
}

type deliveryJob struct {
	eventID       idgen.ID
	configVersion idgen.Long
	body          []byte
	attempts      int
	leaseToken    string
}

func (s *Service) claim(ctx context.Context) (deliveryJob, error) {
	if _, err := s.db.ExecContext(ctx, `UPDATE alert_webhook_deliveries
SET status='failed',code='retry_exhausted',lease_token='',lease_until=NULL,updated_at=now()
WHERE status='sending' AND lease_until<=now() AND attempts>=3`); err != nil {
		return deliveryJob{}, err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return deliveryJob{}, ErrUnavailable
	}
	job := deliveryJob{leaseToken: hex.EncodeToString(nonce[:])}
	err := s.db.QueryRowContext(ctx, `WITH candidate AS (
    SELECT d.event_id FROM alert_webhook_deliveries d
    JOIN monitor_alert_events e ON e.id=d.event_id
    WHERE d.attempts<3 AND ((d.status='pending' AND d.next_attempt_at<=now()) OR (d.status='sending' AND d.lease_until<=now()))
    AND NOT EXISTS (
        SELECT 1 FROM alert_webhook_deliveries prior
        JOIN monitor_alert_events firing ON firing.id=prior.event_id
        WHERE e.phase='recovered' AND firing.incident_id=e.incident_id AND firing.phase='firing'
        AND prior.status IN ('pending','sending')
    )
    ORDER BY d.next_attempt_at,d.event_id FOR UPDATE OF d SKIP LOCKED LIMIT 1
)
UPDATE alert_webhook_deliveries d SET status='sending',attempts=d.attempts+1,
    lease_token=$1,lease_until=now()+interval '30 seconds',updated_at=now()
FROM candidate c WHERE d.event_id=c.event_id
RETURNING d.event_id,d.config_version,d.payload,d.attempts`, job.leaseToken).Scan(&job.eventID, &job.configVersion, &job.body, &job.attempts)
	return job, err
}

func (s *Service) sendJob(ctx context.Context, job deliveryJob) deliveryResult {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return deliveryResult{code: "storage_error", retry: true}
	}
	defer tx.Rollback()
	return s.dispatchJob(ctx, tx, job)
}

func (s *Service) dispatchJob(ctx context.Context, tx *sql.Tx, job deliveryJob) deliveryResult {
	requestCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var host idgen.ID
	if err := tx.QueryRowContext(requestCtx, `SELECT host_id FROM monitor_alert_events WHERE id=$1`, job.eventID).Scan(&host); err != nil {
		return deliveryResult{code: "storage_error", retry: true}
	}
	if err := monitoralerts.NotificationGate(requestCtx, tx, host, false); err != nil {
		return deliveryResult{code: "storage_error", retry: true}
	}
	active, err := monitoralerts.MaintenanceActiveTx(requestCtx, tx, host)
	if err != nil {
		return deliveryResult{code: "storage_error", retry: true}
	}
	if active {
		return deliveryResult{code: "maintenance"}
	}
	var enabled bool
	var currentVersion idgen.Long
	var encrypted []byte
	err = tx.QueryRowContext(requestCtx, `SELECT c.enabled,c.version,c.encrypted_config FROM alert_webhook_config c
JOIN alert_webhook_deliveries d ON d.event_id=$1
WHERE c.singleton AND d.status='sending' AND d.lease_token=$2 FOR SHARE OF c`, job.eventID, job.leaseToken).Scan(&enabled, &currentVersion, &encrypted)
	if errors.Is(err, sql.ErrNoRows) {
		return deliveryResult{code: "config_changed"}
	}
	if err != nil {
		return deliveryResult{code: "storage_error", retry: true}
	}
	if currentVersion != job.configVersion {
		return deliveryResult{code: "config_changed"}
	}
	if !enabled {
		return deliveryResult{code: "disabled"}
	}
	dest, err := s.openDestination(encrypted)
	if err != nil {
		return deliveryResult{code: "credential_unavailable"}
	}
	// Configuration updates take the same row's write lock. Keep this read
	// transaction until the bounded request ends, so an old token cannot begin
	// a new send after a disable/rotation has committed.
	return sendWebhook(requestCtx, s.client, dest, job.body, job.eventID)
}

func (s *Service) complete(ctx context.Context, job deliveryJob, result deliveryResult) error {
	return completeDelivery(ctx, s.db, job, result)
}

type deliveryExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func completeDelivery(ctx context.Context, executor deliveryExecutor, job deliveryJob, result deliveryResult) error {
	status := "failed"
	var deliveredAt *time.Time
	next := time.Now().UTC()
	switch result.code {
	case "delivered":
		status = "delivered"
		deliveredAt = &next
	case "config_changed", "disabled", "maintenance":
		status = "cancelled"
	default:
		if result.retry && job.attempts < 3 {
			status = "pending"
			delay := 5 * time.Second
			if job.attempts == 2 {
				delay = 30 * time.Second
			}
			next = next.Add(delay)
		}
	}
	_, err := executor.ExecContext(ctx, `UPDATE alert_webhook_deliveries SET status=$1,code=$2,http_status=$3,
next_attempt_at=$4,lease_token='',lease_until=NULL,updated_at=now(),delivered_at=$5
WHERE event_id=$6 AND status='sending' AND lease_token=$7`, status, result.code, result.httpStatus, next, deliveredAt, job.eventID, job.leaseToken)
	return err
}

func (s *Service) processOne(ctx context.Context) (bool, error) {
	claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	job, err := s.claim(claimCtx)
	cancel()
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// An in-flight send and its completion hold the same shared host gate.
	// Starting maintenance waits for that bounded attempt before cancelling any
	// remaining jobs. A preclaimed job rechecks maintenance before network I/O.
	finishCtx, finish := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer finish()
	tx, err := s.db.BeginTx(finishCtx, nil)
	if err != nil {
		return true, err
	}
	defer tx.Rollback()
	result := s.dispatchJob(ctx, tx, job)
	if err := completeDelivery(finishCtx, tx, job, result); err != nil {
		return true, err
	}
	return true, tx.Commit()
}

const deliveryWorkers = 2

// Wake is an advisory, coalesced hint after the outbox transaction commits.
// PostgreSQL remains authoritative for ordering, retry times and leases.
func (s *Service) Wake() {
	for range deliveryWorkers {
		select {
		case s.wake <- struct{}{}:
		default:
			return
		}
	}
}

// Do not let idle backoff defer a persisted retry or an expired lease. Due
// rows blocked by incident ordering or another worker keep the old 1s poll.
func (s *Service) nextPoll(ctx context.Context, idle time.Duration) time.Duration {
	var seconds sql.NullFloat64
	err := s.db.QueryRowContext(ctx, `SELECT EXTRACT(EPOCH FROM (min(
CASE WHEN status='pending' THEN next_attempt_at ELSE lease_until END)-now()))::double precision
FROM alert_webhook_deliveries WHERE status IN ('pending','sending')`).Scan(&seconds)
	if err != nil || !seconds.Valid {
		return idle
	}
	return min(idle, max(time.Second, time.Duration(seconds.Float64*float64(time.Second))))
}

// Run owns two workers. Claims recover abandoned jobs after restart even
// if the process stopped between committing the event and waking a worker.
func (s *Service) Run(ctx context.Context) {
	var workers sync.WaitGroup
	for range deliveryWorkers {
		workers.Go(func() {
			idle := time.Second
			for ctx.Err() == nil {
				worked, err := s.processOne(ctx)
				if err == nil && worked {
					idle = time.Second
					continue
				}
				delay := idle
				if err == nil && idle > time.Second {
					pollCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
					delay = s.nextPoll(pollCtx, idle)
					cancel()
				}
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-s.wake:
					timer.Stop()
					idle = time.Second
				case <-timer.C:
					idle = min(idle*2, time.Minute)
				}
			}
		})
	}
	workers.Wait()
	s.client.CloseIdleConnections()
}
