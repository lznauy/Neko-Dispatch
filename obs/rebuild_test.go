package obs

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeRun lays out one NekoCode run directory with the events the rebuild reads.
// writeRun plants one recorded run under the session's runs/ directory, which
// is the layout the recorder produces: <sessionsRoot>/<session>/runs/<run>/.
func writeRun(t *testing.T, root, sessionID, runID string, lines []string) {
	t.Helper()
	dir := filepath.Join(root, sessionID, runsSubdir, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := ""
	for _, line := range lines {
		body += line + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newStore(t *testing.T) *Store {
	t.Helper()
	store, err := OpenStore(context.Background(), t.TempDir(), NewLive())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

// A deleted database must be rebuildable from NekoCode's recorded runs: that
// log is the record, obs.db is only an index over it.
func TestRebuildFromRecordedRuns(t *testing.T) {
	root := t.TempDir()
	start := "2026-10-18T10:00:00+08:00"
	end := "2026-10-18T10:00:09+08:00"

	writeRun(t, root, "20261018T100000-111111111Z", "run_1", []string{
		`{"type":"run_started","run_id":"run_1","time":"` + start + `","source":{"kind":"headless"}}`,
		`{"type":"tool_started","run_id":"run_1","time":"` + start + `","payload":{"call_id":"c1","name":"read"}}`,
		`{"type":"tool_completed","run_id":"run_1","time":"` + start + `","payload":{"call_id":"c1"}}`,
		`{"type":"tool_started","run_id":"run_1","time":"` + start + `","payload":{"call_id":"c2","name":"shell"}}`,
		`{"type":"tool_completed","run_id":"run_1","time":"` + start + `","payload":{"call_id":"c2","is_error":true}}`,
		`{"type":"run_summary","run_id":"run_1","time":"` + end + `","payload":{"step_count":7,"stop_reason":"success"}}`,
		`{"type":"metrics_updated","run_id":"run_1","time":"` + end + `","payload":{"turnInput":1000,"turnCached":800,"turnNew":200,"turnOutput":50,"turnReasoning":10,"contextTokens":900}}`,
		`{"type":"run_done","run_id":"run_1","time":"` + end + `","payload":{"output":"ok"}}`,
	})

	store := newStore(t)
	res, err := RebuildTurns(context.Background(), store, root, map[string]string{"20261018T100000-222222222": "chat-a"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Restored != 1 {
		t.Fatalf("restored = %d, want 1", res.Restored)
	}

	turns, _, err := store.Turns(context.Background(), TurnQuery{ChatID: "chat-a", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 {
		t.Fatalf("turns = %d", len(turns))
	}
	got := turns[0]
	if got.SessionID != "20261018T100000-111111111Z" || got.RunID != "run_1" {
		t.Errorf("identity = session %q run %q", got.SessionID, got.RunID)
	}
	if got.DurationMS != 9000 {
		t.Errorf("duration = %d, want 9000", got.DurationMS)
	}
	if got.StepCount != 7 || got.StopReason != "success" {
		t.Errorf("summary = steps %d stop %q", got.StepCount, got.StopReason)
	}
	if got.IsError {
		t.Error("recovered tool failure marked completed turn as failed")
	}
	if got.ToolCalls != 2 || got.ToolErrors != 1 {
		t.Errorf("tools = %d/%d", got.ToolCalls, got.ToolErrors)
	}
	if got.Usage.TurnInput != 1000 || got.Usage.TurnCached != 800 ||
		got.Usage.TurnOutput != 50 || got.Usage.ContextTokens != 900 {
		t.Errorf("usage = %+v", got.Usage)
	}
}

// Rebuilding twice must not duplicate rows: the database is an index, and the
// rebuild runs on every start.
func TestRebuildIsIdempotent(t *testing.T) {
	root := t.TempDir()
	writeRun(t, root, "20261018T100000-111111111Z", "run_1", []string{
		`{"type":"run_started","run_id":"run_1","time":"2026-10-18T10:00:00+08:00"}`,
		`{"type":"run_done","run_id":"run_1","time":"2026-10-18T10:00:05+08:00"}`,
	})
	store := newStore(t)
	owners := map[string]string{"20261018T100000-222222222": "chat-a"}

	for i := 0; i < 3; i++ {
		if _, err := RebuildTurns(context.Background(), store, root, owners); err != nil {
			t.Fatal(err)
		}
	}
	turns, total, err := store.Turns(context.Background(), TurnQuery{ChatID: "chat-a", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(turns) != 1 {
		t.Fatalf("turns = %d (total %d), want 1 after three rebuilds", len(turns), total)
	}
}

// Sessions nobody claims (TUI sessions) are skipped: the dashboard groups by
// chat, so there is nowhere to attribute them.
func TestRebuildSkipsUnownedSessions(t *testing.T) {
	root := t.TempDir()
	writeRun(t, root, "tui-session", "run_1", []string{
		`{"type":"run_started","run_id":"run_1","time":"2026-10-18T10:00:00+08:00"}`,
		`{"type":"run_done","run_id":"run_1","time":"2026-10-18T10:00:05+08:00"}`,
	})
	store := newStore(t)

	res, err := RebuildTurns(context.Background(), store, root, map[string]string{"other": "chat-a"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Restored != 0 {
		t.Fatalf("restored = %d, want 0", res.Restored)
	}
}

// A run that never settled has no trustworthy figures and must not be counted.
func TestRebuildSkipsUnfinishedRun(t *testing.T) {
	root := t.TempDir()
	writeRun(t, root, "20261018T100000-111111111Z", "run_1", []string{
		`{"type":"run_started","run_id":"run_1","time":"2026-10-18T10:00:00+08:00"}`,
		`{"type":"tool_started","run_id":"run_1","time":"2026-10-18T10:00:01+08:00","payload":{"call_id":"c1"}}`,
	})
	store := newStore(t)

	res, err := RebuildTurns(context.Background(), store, root, map[string]string{"20261018T100000-222222222": "chat-a"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Restored != 0 {
		t.Fatalf("restored = %d, want 0 for an unfinished run", res.Restored)
	}
}

// A failed run keeps its error and is marked accordingly.
func TestRebuildCapturesFailure(t *testing.T) {
	root := t.TempDir()
	writeRun(t, root, "20261018T100000-111111111Z", "run_1", []string{
		`{"type":"run_started","run_id":"run_1","time":"2026-10-18T10:00:00+08:00"}`,
		`{"type":"run_failed","run_id":"run_1","time":"2026-10-18T10:00:03+08:00","payload":{"error":"boom"}}`,
	})
	store := newStore(t)

	if _, err := RebuildTurns(context.Background(), store, root, map[string]string{"20261018T100000-222222222": "chat-a"}); err != nil {
		t.Fatal(err)
	}
	turns, _, err := store.Turns(context.Background(), TurnQuery{ChatID: "chat-a", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 {
		t.Fatalf("turns = %d", len(turns))
	}
	if !turns[0].IsError || turns[0].StopReason != "error" {
		t.Fatalf("failure not recorded: %+v", turns[0])
	}
}

// A missing run root is not an error: NekoCode may never have run here.
func TestRebuildMissingRoot(t *testing.T) {
	store := newStore(t)
	res, err := RebuildTurns(context.Background(), store, filepath.Join(t.TempDir(), "absent"), map[string]string{"s": "c"})
	if err != nil {
		t.Fatalf("missing root must not fail: %v", err)
	}
	if res.Restored != 0 {
		t.Fatalf("restored = %d", res.Restored)
	}
}

// Rebuild keeps only the newest window: a rebuilt row older than the retention
// cutoff is dropped by Prune like any other.
func TestRebuildThenPrune(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-200 * 24 * time.Hour).Format(time.RFC3339)
	writeRun(t, root, "20261018T100000-111111111Z", "run_old", []string{
		`{"type":"run_started","run_id":"run_old","time":"` + old + `"}`,
		`{"type":"run_done","run_id":"run_old","time":"` + old + `"}`,
	})
	store := newStore(t)
	if _, err := RebuildTurns(context.Background(), store, root, map[string]string{"20261018T100000-222222222": "chat-a"}); err != nil {
		t.Fatal(err)
	}
	if _, total, _ := store.Turns(context.Background(), TurnQuery{ChatID: "chat-a", Limit: 10}); total != 1 {
		t.Fatalf("restored total = %d", total)
	}
	store.Prune(90)
	if _, total, _ := store.Turns(context.Background(), TurnQuery{ChatID: "chat-a", Limit: 10}); total != 0 {
		t.Fatalf("pruned total = %d, want 0", total)
	}
}

// Run ids repeat across sessions (each session numbers its own runs), so the
// record identity must include the session or one row would replace the other.
func TestRebuildKeepsSameRunIDAcrossSessions(t *testing.T) {
	root := t.TempDir()
	for _, session := range []string{"20261018T110000-111111111Z", "20261018T120000-111111111Z"} {
		writeRun(t, root, session, "run_1", []string{
			`{"type":"run_started","run_id":"run_1","time":"2026-10-18T10:00:00+08:00"}`,
			`{"type":"run_done","run_id":"run_1","time":"2026-10-18T10:00:05+08:00"}`,
		})
	}
	store := newStore(t)

	res, err := RebuildTurns(context.Background(), store, root, map[string]string{
		"20261018T110000-222222222": "chat-a", "20261018T120000-222222222": "chat-b",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Restored != 2 {
		t.Fatalf("restored = %d, want 2", res.Restored)
	}
	_, total, err := store.Turns(context.Background(), TurnQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("stored = %d, want both sessions kept", total)
	}
}

// The second pass must only read runs newer than the watermark: that is what
// keeps a restart cheap once the history is large.
func TestRebuildIncrementalSkipsOlderRuns(t *testing.T) {
	root := t.TempDir()
	for _, run := range []string{"run_10", "run_11"} {
		writeRun(t, root, "20261018T100000-111111111Z", run, []string{
			`{"type":"run_started","run_id":"` + run + `","time":"2026-10-18T10:00:00+08:00"}`,
			`{"type":"run_done","run_id":"` + run + `","time":"2026-10-18T10:00:05+08:00"}`,
		})
	}
	store := newStore(t)

	first, err := RebuildTurns(context.Background(), store, root, map[string]string{"20261018T100000-222222222": "chat-a"})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Full || first.Restored != 2 {
		t.Fatalf("first pass: full=%v restored=%d", first.Full, first.Restored)
	}

	// Nothing new on disk: the second pass must not rescan anything.
	second, err := RebuildTurns(context.Background(), store, root, map[string]string{"20261018T100000-222222222": "chat-a"})
	if err != nil {
		t.Fatal(err)
	}
	if second.Full || second.Scanned != 0 || second.Restored != 0 {
		t.Fatalf("second pass rescanned: %+v", second)
	}

	// A new run is picked up, and only it.
	writeRun(t, root, "20261018T100000-111111111Z", "run_12", []string{
		`{"type":"run_started","run_id":"run_12","time":"2026-10-18T11:00:00+08:00"}`,
		`{"type":"run_done","run_id":"run_12","time":"2026-10-18T11:00:05+08:00"}`,
	})
	third, err := RebuildTurns(context.Background(), store, root, map[string]string{"20261018T100000-222222222": "chat-a"})
	if err != nil {
		t.Fatal(err)
	}
	if third.Full || third.Scanned != 1 || third.Restored != 1 {
		t.Fatalf("third pass: %+v", third)
	}
	_, total, _ := store.Turns(context.Background(), TurnQuery{ChatID: "chat-a", Limit: 10})
	if total != 3 {
		t.Fatalf("turns = %d, want 3", total)
	}
}

func TestRebuildRecognizesRunsWithRepeatedSequenceAndDistinctUUIDs(t *testing.T) {
	root := t.TempDir()
	store := newStore(t)
	owners := map[string]string{"sid": "chat"}
	for _, id := range []string{"run_1_72796f96-204b-4876-a050-b4994bd75af3", "run_1_44bc7ba2-e3c7-4917-a0f3-9214cbd17fb8"} {
		writeRun(t, root, "sid", id, []string{
			`{"type":"run_started","time":"2026-10-18T10:00:00Z"}`,
			`{"type":"run_done","time":"2026-10-18T10:00:01Z"}`,
		})
		result, err := RebuildTurns(t.Context(), store, root, owners)
		if err != nil || result.Scanned != 1 || result.Restored != 1 {
			t.Fatalf("new run %s: %+v, %v", id, result, err)
		}
	}
	result, err := RebuildTurns(t.Context(), store, root, owners)
	if err != nil || result.Full || result.Scanned != 0 {
		t.Fatalf("incremental pass: %+v, %v", result, err)
	}
}

// A full rescan is how a partially damaged database gets repaired.
func TestRebuildForceFullRescans(t *testing.T) {
	root := t.TempDir()
	writeRun(t, root, "20261018T100000-111111111Z", "run_1", []string{
		`{"type":"run_started","run_id":"run_1","time":"2026-10-18T10:00:00+08:00"}`,
		`{"type":"run_done","run_id":"run_1","time":"2026-10-18T10:00:05+08:00"}`,
	})
	store := newStore(t)
	owners := map[string]string{"20261018T100000-222222222": "chat-a"}

	if _, err := RebuildTurns(context.Background(), store, root, owners); err != nil {
		t.Fatal(err)
	}
	if err := store.ResetSyncWatermark(context.Background()); err != nil {
		t.Fatal(err)
	}
	res, err := RebuildTurns(context.Background(), store, root, owners)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Full || res.Scanned != 1 {
		t.Fatalf("forced pass: %+v", res)
	}
	// The row is replaced, not duplicated.
	if _, total, _ := store.Turns(context.Background(), TurnQuery{ChatID: "chat-a", Limit: 10}); total != 1 {
		t.Fatalf("turns = %d after forced rescan", total)
	}
}

// A run can be unfinished on one pass and settle later. The watermark must not
// bury it: a run below the watermark that is not stored yet has to be re-read.
func TestRebuildPicksUpLateSettlingRun(t *testing.T) {
	root := t.TempDir()
	owners := map[string]string{"20261018T100000-222222222": "chat-a"}
	store := newStore(t)
	ctx := context.Background()

	// run_10 has not finished yet; run_11 already has.
	writeRun(t, root, "20261018T100000-111111111Z", "run_10", []string{
		`{"type":"run_started","run_id":"run_10","time":"2026-10-18T10:00:00+08:00"}`,
	})
	writeRun(t, root, "20261018T100000-111111111Z", "run_11", []string{
		`{"type":"run_started","run_id":"run_11","time":"2026-10-18T10:01:00+08:00"}`,
		`{"type":"run_done","run_id":"run_11","time":"2026-10-18T10:01:05+08:00"}`,
	})
	first, err := RebuildTurns(ctx, store, root, owners)
	if err != nil {
		t.Fatal(err)
	}
	if first.Restored != 1 {
		t.Fatalf("first pass restored = %d, want 1", first.Restored)
	}

	// run_10 settles afterwards.
	writeRun(t, root, "20261018T100000-111111111Z", "run_10", []string{
		`{"type":"run_started","run_id":"run_10","time":"2026-10-18T10:00:00+08:00"}`,
		`{"type":"run_done","run_id":"run_10","time":"2026-10-18T10:00:05+08:00"}`,
	})
	second, err := RebuildTurns(ctx, store, root, owners)
	if err != nil {
		t.Fatal(err)
	}
	if second.Restored != 1 {
		t.Fatalf("late run was not picked up: %+v", second)
	}
	if _, total, _ := store.Turns(ctx, TurnQuery{ChatID: "chat-a", Limit: 10}); total != 2 {
		t.Fatalf("turns = %d, want both runs", total)
	}

	// Once stored, it is skipped: the fix must not rescan on every start.
	third, err := RebuildTurns(ctx, store, root, owners)
	if err != nil {
		t.Fatal(err)
	}
	if third.Scanned != 0 {
		t.Fatalf("settled runs rescanned: %+v", third)
	}
}

// Replaying a run must not inflate the per-chat aggregate.
func TestRebuildReplayKeepsAggregateStable(t *testing.T) {
	root := t.TempDir()
	owners := map[string]string{"20261018T100000-222222222": "chat-a"}
	store := newStore(t)
	ctx := context.Background()

	writeRun(t, root, "20261018T100000-111111111Z", "run_1", []string{
		`{"type":"run_started","run_id":"run_1","time":"2026-10-18T10:00:00+08:00"}`,
		`{"type":"run_done","run_id":"run_1","time":"2026-10-18T10:00:05+08:00"}`,
	})

	if _, err := RebuildTurns(ctx, store, root, owners); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash between writing the turn and writing the watermark.
	if err := store.ResetSyncWatermark(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := RebuildTurns(ctx, store, root, owners); err != nil {
		t.Fatal(err)
	}

	var turns int
	if err := store.db.QueryRow(`SELECT turns FROM sessions WHERE chat_id='chat-a'`).Scan(&turns); err != nil {
		t.Fatal(err)
	}
	if turns != 1 {
		t.Fatalf("sessions.turns = %d, want 1 after replay", turns)
	}
}

// NekoCode's chat map and its run recorder each take their own time.Now(), so
// the ids differ in the sub-second part. Attribution must match on the second.
func TestRebuildMatchesRecorderIDBySecond(t *testing.T) {
	root := t.TempDir()
	store := newStore(t)
	ctx := context.Background()

	// Directory carries the recorder's id; the map holds the bot session id.
	writeRun(t, root, "20261017T152541-332726342Z", "run_1328", []string{
		`{"type":"run_started","run_id":"run_1328","time":"2026-10-17T23:25:41+08:00"}`,
		`{"type":"run_done","run_id":"run_1328","time":"2026-10-17T23:25:44+08:00"}`,
	})
	owners := map[string]string{"20261017T152541-334860792": "chat-a"}

	res, err := RebuildTurns(ctx, store, root, owners)
	if err != nil {
		t.Fatal(err)
	}
	if res.Restored != 1 {
		t.Fatalf("restored = %d, want 1 (ids sharing a second must match)", res.Restored)
	}
	turns, total, err := store.Turns(ctx, TurnQuery{ChatID: "chat-a", Limit: 10})
	if err != nil || total != 1 {
		t.Fatalf("turns = %d, err = %v", total, err)
	}
	if turns[0].RunID != "run_1328" {
		t.Fatalf("run = %q", turns[0].RunID)
	}
}

// When two chats start in the same second their runs cannot be told apart, so
// neither is attributed instead of one silently stealing the other's history.
func TestRebuildSkipsAmbiguousSecond(t *testing.T) {
	root := t.TempDir()
	store := newStore(t)
	ctx := context.Background()

	writeRun(t, root, "20261017T152541-332726342Z", "run_1", []string{
		`{"type":"run_started","run_id":"run_1","time":"2026-10-17T23:25:41+08:00"}`,
		`{"type":"run_done","run_id":"run_1","time":"2026-10-17T23:25:44+08:00"}`,
	})
	owners := map[string]string{
		"20261017T152541-334860792": "chat-a",
		"20261017T152541-999999999": "chat-b",
	}

	res, err := RebuildTurns(ctx, store, root, owners)
	if err != nil {
		t.Fatal(err)
	}
	if res.Restored != 0 {
		t.Fatalf("restored = %d, want 0 for an ambiguous second", res.Restored)
	}
	for _, chat := range []string{"chat-a", "chat-b"} {
		if _, total, _ := store.Turns(ctx, TurnQuery{ChatID: chat, Limit: 10}); total != 0 {
			t.Fatalf("%s got %d turns from an ambiguous second", chat, total)
		}
	}
}

// A key already reduced to the second still works, so callers may pass either
// the full id or the stamp.
func TestRebuildAcceptsPreReducedStamp(t *testing.T) {
	root := t.TempDir()
	store := newStore(t)
	ctx := context.Background()

	writeRun(t, root, "20261017T152541-332726342Z", "run_1", []string{
		`{"type":"run_started","run_id":"run_1","time":"2026-10-17T23:25:41+08:00"}`,
		`{"type":"run_done","run_id":"run_1","time":"2026-10-17T23:25:44+08:00"}`,
	})
	res, err := RebuildTurns(ctx, store, root, map[string]string{"20261017T152541": "chat-a"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Restored != 1 {
		t.Fatalf("restored = %d, want 1", res.Restored)
	}
}

// The recorded tool events must become an execution trace, not just a count:
// the turn detail page has nothing to show otherwise.
func TestRebuildCapturesToolActivities(t *testing.T) {
	root := t.TempDir()
	store := newStore(t)
	ctx := context.Background()

	writeRun(t, root, "20261018T100000-111111111", "run_1", []string{
		`{"type":"run_started","run_id":"run_1","time":"2026-10-18T10:00:00+08:00"}`,
		`{"type":"tool_started","run_id":"run_1","time":"2026-10-18T10:00:01+08:00","payload":{"tool_name":"tree","call_id":"c1","args":"depth=3"}}`,
		`{"type":"tool_completed","run_id":"run_1","time":"2026-10-18T10:00:03+08:00","payload":{"tool_name":"tree","call_id":"c1"}}`,
		`{"type":"tool_started","run_id":"run_1","time":"2026-10-18T10:00:04+08:00","payload":{"tool_name":"read","call_id":"c2","args":"main.go"}}`,
		`{"type":"tool_completed","run_id":"run_1","time":"2026-10-18T10:00:05+08:00","payload":{"tool_name":"read","call_id":"c2"}}`,
		`{"type":"run_done","run_id":"run_1","time":"2026-10-18T10:00:06+08:00"}`,
	})

	res, err := RebuildTurns(ctx, store, root, map[string]string{"20261018T100000-111111111": "chat-a"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Restored != 1 {
		t.Fatalf("restored = %d", res.Restored)
	}

	turns, _, err := store.Turns(ctx, TurnQuery{ChatID: "chat-a", Limit: 10})
	if err != nil || len(turns) != 1 {
		t.Fatalf("turns = %v, err = %v", turns, err)
	}
	turn := turns[0]
	if turn.ToolCalls != 2 {
		t.Fatalf("toolCalls = %d, want 2", turn.ToolCalls)
	}
	if len(turn.Activities) != 2 {
		t.Fatalf("activities = %d, want one row per call: %+v", len(turn.Activities), turn.Activities)
	}
	first := turn.Activities[0]
	if first.Kind != "tool" || first.Name != "tree" || first.Detail != "depth=3" {
		t.Fatalf("first activity = %+v", first)
	}
	// Duration comes from the event timestamps when the payload omits it.
	if first.DurationMS != 2000 {
		t.Fatalf("first duration = %d, want 2000", first.DurationMS)
	}
	if turn.Activities[1].Name != "read" {
		t.Fatalf("second activity = %+v", turn.Activities[1])
	}
}

// A tool that returns within a millisecond is fast, not unmeasured: the field
// must still be present so the trace shows 0ms instead of a blank.
func TestRebuildKeepsSubMillisecondDuration(t *testing.T) {
	root := t.TempDir()
	store := newStore(t)
	ctx := context.Background()

	writeRun(t, root, "20261018T100000-111111111", "run_1", []string{
		`{"type":"run_started","run_id":"run_1","time":"2026-10-18T10:00:00+08:00"}`,
		// 0.94ms apart: rounds to 0 without the clamp.
		`{"type":"tool_started","run_id":"run_1","time":"2026-10-18T10:00:01.529119600+08:00","payload":{"tool_name":"read","call_id":"c1","args":"x"}}`,
		`{"type":"tool_completed","run_id":"run_1","time":"2026-10-18T10:00:01.530061454+08:00","payload":{"tool_name":"read","call_id":"c1"}}`,
		`{"type":"run_done","run_id":"run_1","time":"2026-10-18T10:00:02+08:00"}`,
	})
	if _, err := RebuildTurns(ctx, store, root, map[string]string{"20261018T100000-111111111": "chat-a"}); err != nil {
		t.Fatal(err)
	}
	turns, _, _ := store.Turns(ctx, TurnQuery{ChatID: "chat-a", Limit: 10})
	if len(turns) != 1 || len(turns[0].Activities) != 1 {
		t.Fatalf("activities = %+v", turns)
	}
	if got := turns[0].Activities[0].DurationMS; got != 0 {
		t.Fatalf("durationMs = %d, want 0 (measured, rounds down)", got)
	}
}

func TestRebuildSkipsConflictedOwnerForLegacyBatch(t *testing.T) {
	root := t.TempDir()
	store := newStore(t)
	const exact = "20261017T152541-123456789"
	const legacy = "20261017T152541-000000001Z"
	for _, id := range []string{exact, legacy} {
		writeRun(t, root, id, "run_1", []string{
			`{"type":"run_started","run_id":"run_1","time":"2026-10-17T15:25:41Z"}`,
			`{"type":"run_done","run_id":"run_1","time":"2026-10-17T15:25:44Z"}`,
		})
	}
	res, err := RebuildTurns(t.Context(), store, root, map[string]string{exact: "unique", "20261017T152541-999999999": ""})
	if err != nil || res.Restored != 1 {
		t.Fatalf("only the exact owner should be restored: %+v, %v", res, err)
	}
}
