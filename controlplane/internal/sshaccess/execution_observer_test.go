package sshaccess

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/execution"
)

func TestIndependentSSHObservedPartialAndOwnedCancellation(t *testing.T) {
	connection, opened := executionSSHServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	partial := make(chan execution.Result, 8)
	done := make(chan execution.Result, 1)
	go func() {
		result, _ := runIndependentSSHObserved(ctx, connection, secretData{Password: "fixture-password"}, "/", "printf 'before'; printf 'diagnostic' >&2; exec sleep 20", nil, func(result execution.Result) {
			select {
			case partial <- result:
			default:
			}
		})
		done <- result
	}()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case result := <-partial:
			if strings.Contains(result.Stdout, "before") && strings.Contains(result.Stderr, "diagnostic") {
				if result.OutcomeKnown || result.StatePreserved {
					t.Fatal("partial output invented completion/state")
				}
				cancel()
				select {
				case final := <-done:
					if final.OutcomeKnown || final.Stdout != "before" || final.Stderr != "diagnostic" || opened.Load() != 1 {
						t.Fatalf("bad cancelled result: %+v connections=%d", final, opened.Load())
					}
				case <-time.After(3 * time.Second):
					t.Fatal("owned cancellation did not close SSH transport")
				}
				return
			}
		case <-deadline.C:
			t.Fatal("partial SSH output was not observed before completion")
		}
	}
}

func TestIndependentSSHExceedsFormerThirtySecondDeadline(t *testing.T) {
	if testing.Short() {
		t.Skip("real SSH command crosses the former deadline")
	}
	connection, _ := executionSSHServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	result, err := runIndependentSSHObserved(ctx, connection, secretData{Password: "fixture-password"}, "/", "sleep 31; printf 'after-thirty-seconds'", nil, nil)
	if err != nil || !result.OutcomeKnown || result.ExitCode != 0 || result.Stdout != "after-thirty-seconds" {
		t.Fatalf("old hard deadline still interrupts execution: %+v err=%v", result, err)
	}
}
