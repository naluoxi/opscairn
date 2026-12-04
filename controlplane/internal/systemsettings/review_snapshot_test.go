package systemsettings

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func TestApprovalReviewSnapshotBinding(t *testing.T) {
	db := settingsTestDB(t)
	ctx := context.Background()
	if _, err := db.Exec(`
INSERT INTO users (id,username,password_hash,role) VALUES (101,'snapshot-admin','unused','admin');
INSERT INTO ai_models (id,name,protocol,base_url,model,system_prompt,cache_mode,encrypted_key,max_output_tokens)
VALUES (201,'review','responses','https://example.invalid','review-model','','default',''::bytea,1000)`); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(2)
	if err != nil {
		t.Fatal(err)
	}
	service := New(db, auth.NewService(db, time.Hour, 4, ids))
	admin := &auth.User{ID: 101}
	check := func(snapshot ApprovalReviewConfig, expected error) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := service.CheckApprovalReview(ctx, tx, snapshot); !errors.Is(err, expected) {
			t.Fatalf("snapshot %+v error=%v want=%v", snapshot, err, expected)
		}
	}
	check(ApprovalReviewConfig{}, ErrConflict)
	if _, err := service.Put(ctx, admin, ApprovalReviewModelID, json.RawMessage(`"201"`), 0); err != nil {
		t.Fatal(err)
	}
	first, err := service.ApprovalReview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	check(first, nil)
	check(ApprovalReviewConfig{ModelID: 202, Version: first.Version}, ErrConflict)
	check(ApprovalReviewConfig{ModelID: first.ModelID, Version: first.Version + 1}, ErrConflict)
	if _, err := service.Put(ctx, admin, ApprovalReviewModelID, json.RawMessage(`"201"`), first.Version); err != nil {
		t.Fatal(err)
	}
	check(first, ErrConflict)
	current, err := service.ApprovalReview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := service.CheckApprovalReview(ctx, tx, current); err != nil {
		t.Fatal(err)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	_, writeErr := service.Put(writeCtx, admin, ApprovalReviewModelID, json.RawMessage("null"), current.Version)
	if writeErr == nil || !errors.Is(writeCtx.Err(), context.DeadlineExceeded) {
		t.Fatalf("configuration changed before execution decision committed: %v", writeErr)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Put(ctx, admin, ApprovalReviewModelID, json.RawMessage("null"), current.Version); err != nil {
		t.Fatal(err)
	}
	check(current, ErrConflict)
	cleared, err := service.ApprovalReview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	check(cleared, ErrConflict)
}
