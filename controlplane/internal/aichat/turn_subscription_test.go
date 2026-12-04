package aichat

import (
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func TestTurnJournalSnapshotBoundaryAndWrap(t *testing.T) {
	d := &liveDisplay{}
	sub := TurnSubscription{turn: idgen.ID(42), display: d}
	post := func(kind, text string) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.journal.publish(&Event{TurnID: sub.turn, Type: kind, Text: text})
	}
	var turn Turn
	d.snapshot(&turn)
	_, wake := sub.Read(*turn.Sequence)
	post("text", "a")
	<-wake
	post("reasoning", "b")
	for i := 0; i < 2; i++ {
		got, _ := sub.Read(*turn.Sequence)
		if len(got) != 2 || got[0].Text != "a" || got[1].Sequence != 2 || got[1].Text != "b" {
			t.Fatalf("unexpected replay: %+v", got)
		}
	}
	assertSync := func(cursor uint64) {
		t.Helper()
		got, _ := sub.Read(cursor)
		if len(got) != 1 || got[0].Type != "sync" || got[0].Text != "" || got[0].TurnID != sub.turn {
			t.Fatalf("expected a content-free sync marker for cursor %d", cursor)
		}
	}
	assertSync(20)
	post("approval", "synthetic private detail")
	assertSync(2)
	post("text", strings.Repeat("a", maxDeltaBytes+1))
	assertSync(3)
	for i := 0; i < turnJournalSize; i++ {
		post("text", "x")
	}
	assertSync(3)
	got, _ := sub.Read(4)
	if len(got) != turnJournalSize || got[0].Sequence != 5 {
		t.Fatal("lost oldest retained event")
	}
	post("done", "")
	assertSync(4 + turnJournalSize)
}
