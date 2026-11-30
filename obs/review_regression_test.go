package obs

import (
	"context"
	"fmt"
	"testing"
	"time"
	"nekodispatch/session"
)

func TestRebuildLargeHistoryDoesNotDropTurns(t *testing.T) {
	root := t.TempDir()
	store := newStore(t)
	ctx := context.Background()
	for i := 1; i <= 2200; i++ {
		writeRun(t, root, "sid", fmt.Sprintf("run_%d", i), []string{`{"type":"run_started","time":"2026-10-18T10:00:00Z"}`, `{"type":"run_done","time":"2026-10-18T10:00:01Z"}`})
	}
	res, err := RebuildTurns(ctx, store, root, map[string]string{"sid": "chat"})
	if err != nil {
		t.Fatal(err)
	}
	_, count, err := store.Turns(ctx, TurnQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if count != 2200 || res.Restored != count {
		t.Fatalf("restored=%d actual=%d, want 2200", res.Restored, count)
	}
}

func TestReplayPreservesKnownDetailsAndLatestSession(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	old := session.TurnRecord{ID: "old/run_1", SessionID: "old", RunID: "run_1", Model: "known", StartedAt: now.Add(-2 * time.Hour), FinishedAt: now.Add(-time.Hour), DurationMS: 1000, StepCount: 7, ToolCalls: 3, ToolErrors: 1, Activities: []session.Activity{{Kind: "tool", CallID: "c1", Name: "bash", Detail: "useful arguments", IsError: true}}}
	store.EnqueueTurn("chat", old)
	store.EnqueueTurn("chat", session.TurnRecord{ID: "new/run_2", SessionID: "new", RunID: "run_2", Model: "new-model", StartedAt: now.Add(-time.Second), FinishedAt: now})
	if err := store.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	replay := session.TurnRecord{ID: old.ID, SessionID: old.SessionID, RunID: old.RunID, StartedAt: old.StartedAt, FinishedAt: old.FinishedAt, Activities: []session.Activity{{Kind: "tool", CallID: "c1", Name: "bash"}}}
	store.EnqueueTurn("chat", replay)
	if err := store.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if replay.Activities[0].Detail != "" {
		t.Fatal("store mutated caller's activity snapshot")
	}
	got, _, err := store.Turn(ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "known" || got.StepCount != 7 || got.ToolCalls != 3 || got.ToolErrors != 1 || got.DurationMS != 1000 || len(got.Activities) != 1 || got.Activities[0].Detail != "useful arguments" || !got.Activities[0].IsError || got.Activities[0].Kind != "error" {
		t.Fatalf("replay erased known data: %+v", got)
	}
	detail, err := store.SessionDetail(ctx, "chat", 10)
	if err != nil {
		t.Fatal(err)
	}
	if detail.SessionID != "new" || detail.Model != "new-model" || !detail.LastSeen.Equal(now) || !detail.CreatedAt.Equal(old.FinishedAt) {
		t.Fatalf("wrong session metadata: %+v", detail)
	}
}

func TestRebuildRestoresSessionIdentity(t *testing.T) {
	store := newStore(t)
	root := t.TempDir()
	writeRun(t, root, "sid", "run_1", []string{`{"type":"run_started","time":"2026-10-18T10:00:00Z","payload":{"model":"recorded-model"}}`, `{"type":"run_done","time":"2026-10-18T10:00:01Z"}`})
	if _, err := RebuildTurns(context.Background(), store, root, map[string]string{"sid": "chat"}); err != nil {
		t.Fatal(err)
	}
	got, err := store.SessionDetail(context.Background(), "chat", 10)
	if err != nil {
		t.Fatal(err)
	}
	if got.SessionID != "sid" || got.Model != "recorded-model" {
		t.Fatalf("identity not restored: session=%q model=%q", got.SessionID, got.Model)
	}
}

func TestFlushReportsWriteFailure(t *testing.T) {
	store := newStore(t)
	if _, err := store.db.Exec("DROP TABLE events"); err != nil {
		t.Fatal(err)
	}
	store.EnqueueEvent("test", "chat", "")
	if err := store.Flush(context.Background()); err == nil {
		t.Fatal("Flush hid database write failure")
	}
}

func TestRebuildWriteFailureDoesNotAdvanceWatermark(t *testing.T) {
	store := newStore(t)
	root := t.TempDir()
	ctx := context.Background()
	writeRun(t, root, "sid", "run_1", []string{`{"type":"run_started","time":"2026-10-18T10:00:00Z"}`, `{"type":"run_done","time":"2026-10-18T10:00:01Z"}`})
	if _, err := store.db.Exec(`CREATE TRIGGER reject_turn BEFORE INSERT ON turns BEGIN SELECT RAISE(FAIL, 'disk unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	result, err := RebuildTurns(ctx, store, root, map[string]string{"sid": "chat"})
	if err == nil || result.Restored != 0 {
		t.Fatalf("restore failure hidden: %+v, %v", result, err)
	}
	if _, found, err := store.MetaValue(ctx, syncWatermarkKey); err != nil || found {
		t.Fatalf("watermark advanced on failed write: found=%v err=%v", found, err)
	}
}
