package obs

import (
	"context"
	"testing"
	"time"

	"nekodispatch/session"
)

// A persisted turn must carry the conversation it belongs to, otherwise rows
// cannot be traced back to a session after the process is gone.
func TestTurnPersistsSessionID(t *testing.T) {
	store, err := OpenStore(context.Background(), t.TempDir(), NewLive())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now()
	store.EnqueueTurn("chat-1", session.TurnRecord{
		ID: "turn-1", SessionID: "sess-abc", RunID: "run_1",
		StartedAt: now.Add(-time.Second), FinishedAt: now, DurationMS: 1000,
		StopReason: "success",
	})
	if err := store.flushWait(context.Background()); err != nil {
		t.Fatal(err)
	}

	turns, _, err := store.Turns(context.Background(), TurnQuery{ChatID: "chat-1", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 {
		t.Fatalf("turns = %d", len(turns))
	}
	if turns[0].SessionID != "sess-abc" {
		t.Fatalf("session id = %q, want sess-abc", turns[0].SessionID)
	}
}

// Rows written before the column was populated stay readable; they simply have
// no session id. This is the upgrade path for existing databases.
func TestTurnWithoutSessionIDRemainsReadable(t *testing.T) {
	store, err := OpenStore(context.Background(), t.TempDir(), NewLive())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now()
	store.EnqueueTurn("chat-1", session.TurnRecord{
		ID: "turn-legacy", StartedAt: now.Add(-time.Second), FinishedAt: now,
		DurationMS: 500, StopReason: "success",
	})
	if err := store.flushWait(context.Background()); err != nil {
		t.Fatal(err)
	}

	turns, _, err := store.Turns(context.Background(), TurnQuery{ChatID: "chat-1", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 {
		t.Fatalf("turns = %d", len(turns))
	}
	if turns[0].SessionID != "" {
		t.Fatalf("legacy row gained a session id: %q", turns[0].SessionID)
	}
	if turns[0].DurationMS != 500 {
		t.Fatalf("legacy row data changed: %+v", turns[0])
	}
}
