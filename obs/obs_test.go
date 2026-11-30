package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekodispatch/session"
)

func newTestStore(t *testing.T) (*Store, *Live) {
	t.Helper()
	live := NewLive()
	store, err := OpenStore(context.Background(), t.TempDir(), live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, live
}

func sampleTurn(id string, at time.Time, err bool) session.TurnRecord {
	rec := session.TurnRecord{
		ID: id, UserUUID: id, RunID: "run_" + id, StartedAt: at.Add(-2 * time.Second),
		FinishedAt: at, DurationMS: 2000, StepCount: 4, StopReason: "success",
		ToolCalls: 3, ToolErrors: 1, Model: "m1",
		Usage:      session.Usage{TurnInput: 1000, TurnCached: 800, TurnNew: 200, TurnOutput: 50, TurnReasoning: 10, ContextTokens: 700},
		Activities: []session.Activity{{At: at, Kind: "tool", Name: "read", DurationMS: 3}},
	}
	if err {
		rec.IsError = true
		rec.Error = "boom"
		rec.StopReason = "execution_error"
	}
	return rec
}

func TestStorePersistsTurnsAndAggregates(t *testing.T) {
	store, _ := newTestStore(t)
	now := time.Now()
	store.EnqueueTurn("chat-a", sampleTurn("t1", now.Add(-time.Hour), false))
	store.EnqueueTurn("chat-a", sampleTurn("t2", now.Add(-30*time.Minute), true))
	store.EnqueueTurn("chat-b", sampleTurn("t3", now.Add(-10*time.Minute), false))
	store.EnqueueEvent("session_started", "chat-a", "new")
	if err := store.flushWait(context.Background()); err != nil {
		t.Fatal(err)
	}

	turns, total, err := store.Turns(context.Background(), TurnQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(turns) != 3 {
		t.Fatalf("turns = %d/%d", len(turns), total)
	}
	if turns[0].ID != "t3" {
		t.Fatalf("newest first: %s", turns[0].ID)
	}
	if turns[0].Usage.TurnTotal != 1050 || len(turns[0].Activities) != 1 {
		t.Fatalf("turn view = %+v", turns[0])
	}

	ov, err := store.Overview(context.Background(), now.Add(-2*time.Hour), now.Add(time.Minute), 24)
	if err != nil {
		t.Fatal(err)
	}
	if ov.Turns != 3 || ov.FailedTurns != 1 {
		t.Fatalf("overview = %+v", ov)
	}
	if ov.Tokens.Input != 3000 || ov.Tokens.Output != 150 || ov.Tokens.Total != 3150 {
		t.Fatalf("tokens = %+v", ov.Tokens)
	}
	if got := ov.CacheHitRate; got < 0.79 || got > 0.81 {
		t.Fatalf("cache hit = %v", got)
	}
	if ov.ModelCounts["m1"] != 3 {
		t.Fatalf("models = %v", ov.ModelCounts)
	}

	rows, err := store.Sessions(context.Background())
	if err != nil || len(rows) != 2 {
		t.Fatalf("sessions = %v err=%v", rows, err)
	}

	detail, err := store.SessionDetail(context.Background(), "chat-a", 10)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Turns != 2 || detail.Failed != 1 || detail.TurnTotal != 2 {
		t.Fatalf("detail = %+v", detail)
	}

	events, err := store.Events(context.Background(), 10)
	if err != nil || len(events) != 1 || events[0].Kind != "session_started" {
		t.Fatalf("events = %v err=%v", events, err)
	}
}

func TestLiveRegistryAndSessionDetail(t *testing.T) {
	store, live := newTestStore(t)
	stats := session.NewStats()
	stats.Start(1234, true, 0)
	stats.SetSession("sess-x", map[string]any{"model": "m2", "cwd": "/w", "nekocode_version": "v1"})
	stats.ContextUpdated(session.ContextSnapshot{
		Budget: 1000, Used: 250, Segments: []session.ContextSegment{{Key: "system", Label: "系统提示", Tokens: 200, Tone: "muted"}},
	})
	live.Register("chat-z", stats)

	snaps := live.Snapshots()
	if len(snaps) != 1 || snaps[0].SessionID != "sess-x" || snaps[0].Pid != 1234 {
		t.Fatalf("snapshot = %+v", snaps)
	}
	if snaps[0].Context.Segments[0].Percent != 20 {
		t.Fatalf("segment percent = %v", snaps[0].Context.Segments[0].Percent)
	}
	if n, running := live.Counts(); n != 1 || running != 0 {
		t.Fatalf("counts = %d/%d", n, running)
	}
	detail, err := store.SessionDetail(context.Background(), "chat-z", 5)
	if err != nil || detail.Live == nil || detail.Live.Model != "m2" {
		t.Fatalf("detail = %+v err=%v", detail, err)
	}
	live.Forget("chat-z")
	if _, ok := live.Snapshot("chat-z"); ok {
		t.Fatal("forget did not remove the session")
	}
}

func TestUpsertSessionIsQueued(t *testing.T) {
	store, _ := newTestStore(t)
	// The call returns without touching SQLite; the row appears only after
	// the writer goroutine applies it.
	store.UpsertSession("chat-q", "sess-q", "m9")
	if err := store.flushWait(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, err := store.Sessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].SessionID != "sess-q" || rows[0].Model != "m9" {
		t.Fatalf("rows = %+v", rows)
	}
	// A later upsert without a model keeps the previous model.
	store.UpsertSession("chat-q", "sess-q2", "")
	if err := store.flushWait(context.Background()); err != nil {
		t.Fatal(err)
	}
	detail, err := store.SessionDetail(context.Background(), "chat-q", 1)
	if err != nil {
		t.Fatal(err)
	}
	if detail.SessionID != "sess-q2" || detail.Model != "m9" {
		t.Fatalf("detail = %+v", detail)
	}
}

func TestHTTPAPI(t *testing.T) {
	store, live := newTestStore(t)
	now := time.Now()
	store.EnqueueTurn("chat-a", sampleTurn("t1", now.Add(-time.Minute), false))
	if err := store.flushWait(context.Background()); err != nil {
		t.Fatal(err)
	}
	stats := session.NewStats()
	stats.Start(42, false, 0)
	stats.SetSession("sess-a", map[string]any{"model": "m1"})
	live.Register("chat-a", stats)

	srv := NewServer(store, live, &Conn{}, "secret", "", nil)
	h := srv.Handler()
	get := func(path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := get("/api/overview", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d", rec.Code)
	}
	if rec := get("/healthz", ""); rec.Code != http.StatusOK {
		t.Fatalf("healthz status = %d", rec.Code)
	}

	rec := get("/api/sessions", "secret")
	if rec.Code != http.StatusOK {
		t.Fatalf("sessions status = %d body=%s", rec.Code, rec.Body)
	}
	var sessions struct {
		Sessions []struct {
			ChatID string            `json:"chatId"`
			Live   *session.Snapshot `json:"live"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sessions); err != nil {
		t.Fatal(err)
	}
	if len(sessions.Sessions) != 1 || sessions.Sessions[0].Live == nil {
		t.Fatalf("sessions = %s", rec.Body)
	}

	rec = get("/api/sessions/chat-a?turns=5", "secret")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"turnsList"`) {
		t.Fatalf("detail = %d %s", rec.Code, rec.Body)
	}
	if rec := get("/api/sessions/missing", "secret"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing status = %d", rec.Code)
	}

	rec = get("/metrics", "secret")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "wecom_bot_sessions_live 1") {
		t.Fatalf("metrics = %d %s", rec.Code, rec.Body)
	}
}

// The turn detail endpoint returns the stored turn plus its conversation,
// read from the recorded events on demand.
func TestHandleTurnDetail(t *testing.T) {
	root := filepath.Join(t.TempDir(), "sessions")
	store, err := OpenStore(context.Background(), t.TempDir(), NewLive())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	os.MkdirAll(filepath.Join(root, "20261018T100000-111111111", "runs", "run_1"), 0o755)
	body := `{"type":"run_started","run_id":"run_1","time":"2026-10-18T10:00:00+08:00"}` + "\n" +
		`{"type":"input_accepted","run_id":"run_2","payload":{"content":"另一轮问题"}}` + "\n" +
		`{"type":"input_accepted","run_id":"run_1","time":"2026-10-18T10:00:01+08:00","payload":{"content":"你好"}}` + "\n" +
		`{"type":"assistant_message","run_id":"run_1","time":"2026-10-18T10:00:03+08:00","payload":{"content":"你好，喵。"}}` + "\n" +
		`{"type":"assistant_message","run_id":"run_1","session_id":"another-session","payload":{"content":"另一段对话的回复"}}` + "\n" +
		`{"type":"run_done","run_id":"run_1","time":"2026-10-18T10:00:03+08:00"}` + "\n"
	if err := os.WriteFile(filepath.Join(root, "20261018T100000-111111111", "runs", "run_1", "events.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RebuildTurns(context.Background(), store, root, map[string]string{"20261018T100000-111111111": "chat-a"}); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, nil, &Conn{}, "secret", root, nil)
	h := srv.Handler()

	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/turns/20261018T100000-111111111%2Frun_1", nil)
	req.Header.Set("Authorization", "Bearer secret")
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var payload struct {
		Turn           TurnView `json:"turn"`
		UserInput      string   `json:"userInput"`
		AssistantReply string   `json:"assistantReply"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.UserInput != "你好" || payload.AssistantReply != "你好，喵。" {
		t.Fatalf("conversation = %q / %q", payload.UserInput, payload.AssistantReply)
	}
	if payload.Turn.RunID != "run_1" || payload.Turn.ChatID != "chat-a" {
		t.Fatalf("turn = %+v", payload.Turn)
	}
}

func TestLegacyRecordingIdentity(t *testing.T) {
	const batch = "20261017T152541-000000001Z"
	const chat = "20261017T152541-199999999"
	if !matchesRecording(batch, "run_1", chat, "run_1") || !matchesRecording(batch, "run_1", "", "") {
		t.Fatal("old batch or unlabelled events were discarded")
	}
	if matchesRecording(chat, "run_1", "20261017T152541-199999998", "run_1") {
		t.Fatal("mixed two contemporary sessions started in the same second")
	}
}

// An unknown turn id is a 404, and a turn whose recording is gone still
// answers — with empty messages rather than an error.
func TestHandleTurnDetailEdgeCases(t *testing.T) {
	root := t.TempDir()
	store, err := OpenStore(context.Background(), t.TempDir(), NewLive())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	store.EnqueueTurn("chat-a", session.TurnRecord{
		ID: "20261018T100000-111111111/run_9", RunID: "run_9", SessionID: "20261018T100000-111111111",
		StartedAt: time.Now(), FinishedAt: time.Now(),
	})
	if err := store.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, nil, &Conn{}, "secret", root, nil)
	h := srv.Handler()

	// Missing recording: still 200 with empty strings.
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/turns/20261018T100000-111111111%2Frun_9", nil)
	req.Header.Set("Authorization", "Bearer secret")
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if !bytes.Contains(w.Body.Bytes(), []byte(`"userInput":""`)) {
		t.Fatalf("expected empty user input, got %s", w.Body.String())
	}

	// Unknown id: 404.
	w = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/api/turns/nope%2Frun_404", nil)
	req.Header.Set("Authorization", "Bearer secret")
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d", w.Code)
	}
}
