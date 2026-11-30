package obs

import (
	"context"
	"testing"
	"time"

	"nekodispatch/session"
)

// Pruning must also rebuild the per-session counters, otherwise they keep
// counting turns that no longer exist.
func TestPruneRecountsSessions(t *testing.T) {
	store, err := OpenStore(context.Background(), t.TempDir(), NewLive())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now()
	// Two recent turns and one old one for the same chat.
	for i, finished := range []time.Time{now.Add(-time.Hour), now.Add(-2 * time.Hour), now.Add(-100 * 24 * time.Hour)} {
		store.EnqueueTurn("chat-1", session.TurnRecord{
			ID:         "turn-" + string(rune('a'+i)),
			StartedAt:  finished.Add(-time.Second),
			FinishedAt: finished,
			DurationMS: 1000,
			StopReason: "success",
			IsError:    i == 1,
			Usage:      session.Usage{TurnInput: 10, TurnOutput: 5},
		})
	}
	if err := store.flushWait(context.Background()); err != nil {
		t.Fatal(err)
	}

	before, err := store.SessionDetail(context.Background(), "chat-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if before.Turns != 3 {
		t.Fatalf("turns before prune = %d, want 3", before.Turns)
	}
	if before.Failed != 1 {
		t.Fatalf("failed before prune = %d, want 1", before.Failed)
	}
	if before.TokensIn != 30 {
		t.Fatalf("tokens_in before prune = %d, want 30", before.TokensIn)
	}

	// Drop everything older than 90 days: exactly the third turn.
	store.Prune(90)

	after, err := store.SessionDetail(context.Background(), "chat-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if after.Turns != 2 {
		t.Fatalf("turns after prune = %d, want 2", after.Turns)
	}
	if after.Failed != 1 {
		t.Fatalf("failed after prune = %d, want the remaining failed turn", after.Failed)
	}
	if after.TokensIn != 20 {
		t.Fatalf("tokens_in after prune = %d, want 20", after.TokensIn)
	}
	if after.TokensOut != 10 {
		t.Fatalf("tokens_out after prune = %d, want 10", after.TokensOut)
	}
	if store.LastError() != "" {
		t.Fatalf("prune recorded an error: %s", store.LastError())
	}
}

// A chat whose turns are all pruned ends up with zeroed counters, not stale ones.
func TestPruneZerosFullyPrunedSession(t *testing.T) {
	store, err := OpenStore(context.Background(), t.TempDir(), NewLive())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	old := time.Now().Add(-200 * 24 * time.Hour)
	store.EnqueueTurn("chat-old", session.TurnRecord{
		ID: "ancient", StartedAt: old.Add(-time.Second), FinishedAt: old,
		DurationMS: 100, StopReason: "success", Usage: session.Usage{TurnInput: 7, TurnOutput: 3},
	})
	if err := store.flushWait(context.Background()); err != nil {
		t.Fatal(err)
	}
	store.Prune(90)

	detail, err := store.SessionDetail(context.Background(), "chat-old", 10)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Turns != 0 || detail.TokensIn != 0 || detail.TokensOut != 0 {
		t.Fatalf("pruned session still has counters: %+v", detail)
	}
}

func TestEventRetentionOnOpenAndWrite(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	legacy, err := OpenStore(ctx, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Old versions can have more than the cap, even at the same timestamp.
	_, err = legacy.db.Exec(`WITH RECURSIVE seq(n) AS (
		VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<503
	) INSERT INTO events(at,kind,detail) SELECT 1000,'old',n FROM seq`)
	legacy.Close()
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(ctx, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	check := func(first, last string) {
		t.Helper()
		var count int
		if err := store.db.QueryRow("SELECT COUNT(*) FROM events").Scan(&count); err != nil || count != 500 {
			t.Fatalf("stored %d events, want 500: %v", count, err)
		}
		events, err := store.Events(ctx, 500)
		if err != nil || len(events) != 500 {
			t.Fatalf("read %d events: %v", len(events), err)
		}
		if events[0].Detail != first || events[499].Detail != last {
			t.Fatalf("newest/oldest = %q/%q; want %q/%q", events[0].Detail, events[499].Detail, first, last)
		}
	}
	check("503", "4")
	store.EnqueueEvent("new", "other-chat", "newest")
	store.enqueue(writeOp{event: &EventRecord{At: time.UnixMilli(999), Kind: "late"}})
	if err := store.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if msg := store.LastError(); msg != "" {
		t.Fatal(msg)
	}
	check("newest", "5")
}
