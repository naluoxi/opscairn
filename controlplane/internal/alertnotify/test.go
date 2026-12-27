package alertnotify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// Test sends one explicit, saved-configuration probe. It cannot accept a second
// URL or token, does not retry, and is distinct from a real monitoring event.
func (s *Service) Test(ctx context.Context, actor *auth.User, expectedVersion idgen.Long) (TestResult, error) {
	tx, username, err := s.adminTx(ctx, actor)
	if err != nil {
		return TestResult{}, err
	}
	defer tx.Rollback()
	var enabled bool
	var version idgen.Long
	var encrypted []byte
	err = tx.QueryRowContext(ctx, "SELECT enabled,version,encrypted_config FROM alert_webhook_config WHERE singleton FOR SHARE").Scan(&enabled, &version, &encrypted)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (expectedVersion <= 0 || version != expectedVersion)) {
		return TestResult{}, ErrConflict
	}
	if err != nil {
		return TestResult{}, err
	}
	if !enabled {
		return TestResult{}, ErrInvalid
	}
	_, err = s.openDestination(encrypted)
	if err != nil {
		return TestResult{}, err
	}
	if s.ids == nil || s.audit == nil {
		return TestResult{}, ErrUnavailable
	}
	eventID := s.ids.NewID()
	body, err := marshalTestEvent(eventID, time.Now().UTC())
	if err != nil {
		return TestResult{}, err
	}
	detail := auth.AuditDetail{OperationID: fmt.Sprintf("alert.webhook.test:%d", eventID), ActorType: "user", ActorID: actor.ID, ResourceType: "system_setting", ResourceName: "告警 Webhook", Revision: version, Outcome: "requested"}
	if err := s.audit.AuditEventInTx(ctx, tx, username, "alert.webhook.test.requested", "alerts.webhook", detail); err != nil {
		return TestResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return TestResult{}, err
	}
	result, sendErr := s.sendTest(ctx, actor, expectedVersion, body, eventID)
	view := TestResult{Status: "failed", Code: result.code, HTTPStatus: result.httpStatus}
	detail.Outcome = "failed"
	if result.code == "delivered" {
		view.Status = "delivered"
		detail.Outcome = "succeeded"
	}
	// Store an attempt result after a client disconnect, without retaining any
	// receiver response or HTTP error that could contain the protected URL.
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	resultTx, err := s.db.BeginTx(auditCtx, nil)
	if err != nil {
		return TestResult{}, auth.ErrAuditUnavailable
	}
	defer resultTx.Rollback()
	if err := s.audit.AuditEventInTx(auditCtx, resultTx, username, "alert.webhook.test.result", "alerts.webhook", detail); err != nil {
		return TestResult{}, err
	}
	if err := resultTx.Commit(); err != nil {
		return TestResult{}, auth.ErrAuditUnavailable
	}
	if sendErr != nil {
		return TestResult{}, sendErr
	}
	return view, nil
}

func (s *Service) sendTest(ctx context.Context, actor *auth.User, expectedVersion idgen.Long, body []byte, eventID idgen.ID) (deliveryResult, error) {
	requestCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	tx, _, err := s.adminTx(requestCtx, actor)
	if err != nil {
		return deliveryResult{code: "storage_error"}, err
	}
	defer tx.Rollback()
	var enabled bool
	var version idgen.Long
	var encrypted []byte
	err = tx.QueryRowContext(requestCtx, "SELECT enabled,version,encrypted_config FROM alert_webhook_config WHERE singleton FOR SHARE").Scan(&enabled, &version, &encrypted)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && version != expectedVersion) {
		return deliveryResult{code: "config_changed"}, ErrConflict
	}
	if err != nil {
		return deliveryResult{code: "storage_error"}, err
	}
	if !enabled {
		return deliveryResult{code: "disabled"}, ErrInvalid
	}
	dest, err := s.openDestination(encrypted)
	if err != nil {
		return deliveryResult{code: "credential_unavailable"}, err
	}
	return sendWebhook(requestCtx, s.client, dest, body, eventID), nil
}
