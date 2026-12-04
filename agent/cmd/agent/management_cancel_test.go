//go:build linux || darwin

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/agent/internal/aifile"
	"github.com/naluoxi/opscairn/proto/execution"
)

func TestManagementWorkerDoesNotStartAnAlreadyCancelledFileEdit(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		name, wantCode := "cancel", "management_cancelled"
		if deadline {
			name, wantCode = "deadline", "management_deadline_exceeded"
		}
		t.Run(name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "service.cnf")
			if err := os.WriteFile(filename, []byte("original\n"), 0600); err != nil {
				t.Fatal(err)
			}
			snapshot, err := aifile.Read(filename)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			if deadline {
				cancel()
				ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			} else {
				cancel()
			}
			defer cancel()
			receipt := &managementReceipt{ctx: ctx, cancel: cancel, done: make(chan struct{})}
			request := execution.ManagementRequest{ID: "cancelled-file-operation", Kind: "file_edit",
				File: &execution.FileRequest{Path: filename, Expected: snapshot, Content: "must-not-publish\n"}}
			manager := &executionManager{}
			manager.runManagement(receipt, request)
			if !managementDone(receipt) || !receipt.result.OutcomeKnown || receipt.result.Status != "failed" || receipt.result.ErrorCode != wantCode || receipt.result.File != nil {
				t.Fatalf("cancelled worker did not retain a confirmed, unstarted failure: %+v", receipt.result)
			}
			content, err := os.ReadFile(filename)
			if err != nil || string(content) != "original\n" {
				t.Fatal("the cancelled management worker published its file operation")
			}
		})
	}
}
