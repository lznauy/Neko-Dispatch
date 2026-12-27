package session

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// writeFake runs a shell script as the "nekocode-tui" binary. It echoes the
// frames a real headless process would emit after receiving one user message.
func writeFake(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fake-nekocode")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeInitReply(sessionID, methodsJSON string) string {
	return `read -r _init
_id=$(printf '%s' "$_init" | grep -o '"request_id":"[^"]*"' | head -1 | cut -d'"' -f4)
printf '%s\n' '{"type":"control_response","request_id":"'"$_id"'","ok":true,"result":{"protocol_version":"nekocode-headless/3","version":"v9.9.9","cwd":"/tmp/ws","session_id":"` + sessionID + `","model":{"provider":"openai","model":"test-model"},"methods":` + methodsJSON + `}}'`
}

const initFrame = `{"type":"system","subtype":"init","protocol_version":"nekocode-headless/3","session_id":"sess-1","run_id":"run_1","input_id":"u-1","model":{"provider":"openai","model":"test-model"},"permission_mode":"manual"}`

func TestSessionObservesTurnFrames(t *testing.T) {
	bin := writeFake(t, fakeInitReply("sess-1", `["context.snapshot"]`)+`
read -r _user
echo '`+initFrame+`'
echo '{"type":"event","event":"phase_changed","payload":{"phase":"Reasoning"}}'
echo '{"type":"event","event":"context_updated","payload":{"budget":1000,"used":400,"free":600,"percentUsed":0.4,"segments":[{"key":"system","label":"系统提示","tokens":100,"tone":"muted"},{"key":"free","label":"剩余","tokens":600,"tone":"free"}]}}'
echo '{"type":"tool_use","id":"call_1","name":"read","input":{"path":"/tmp/x"}}'
echo '{"type":"tool_result","tool_use_id":"call_1","is_error":false,"content":"ok"}'
echo '{"type":"assistant","message_id":"m1","kind":"text","text":"done text"}'
echo '{"type":"result","input_id":"u-1","run_id":"run_1","ok":true,"stop_reason":"completed","result":"final","duration_ms":1200,"step_count":3,"usage":{"turnInput":900,"turnCached":800,"turnNew":100,"turnOutput":42,"turnReasoning":7,"turnCacheReported":true,"contextTokens":400,"contextBudget":1000,"compactCount":0}}'
# Stay alive so the session is not marked dead before assertions run.
sleep 5
`)

	s := New(Options{Bin: bin, Dir: t.TempDir()}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var mu sync.Mutex
	var finals []string
	if err := s.Start(ctx, func(final bool, text string) {
		if !final {
			return
		}
		mu.Lock()
		finals = append(finals, text)
		mu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.Send("u-1", "hello"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if snap := s.Snapshot("chat-1"); snap.Turns == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	snap := s.Snapshot("chat-1")
	if snap.Turns != 1 || snap.FailedTurns != 0 {
		t.Fatalf("turns = %d failed = %d", snap.Turns, snap.FailedTurns)
	}
	if snap.Model != "test-model" || snap.SessionID != "sess-1" || snap.CWD != "/tmp/ws" {
		t.Fatalf("metadata = %+v", snap)
	}
	if snap.Tokens.Input != 900 || snap.Tokens.Cached != 800 || snap.Tokens.New != 100 ||
		snap.Tokens.Output != 42 || snap.Tokens.Reasoning != 7 || snap.Tokens.Total != 942 {
		t.Fatalf("tokens = %+v", snap.Tokens)
	}
	if snap.Context == nil || snap.Context.Budget != 1000 || snap.Context.Used != 400 {
		t.Fatalf("context = %+v", snap.Context)
	}
	if len(snap.Context.Segments) != 2 || snap.Context.Segments[0].Percent == 0 {
		t.Fatalf("segments = %+v", snap.Context.Segments)
	}
	last := snap.Last
	if last == nil || last.DurationMS != 1200 || last.StepCount != 3 || last.ToolCalls != 1 || last.StopReason != "completed" {
		t.Fatalf("last = %+v", last)
	}
	if last.Usage.TurnInput != 900 || last.Usage.ContextTokens != 400 {
		t.Fatalf("usage = %+v", last.Usage)
	}
	kinds := map[string]int{}
	for _, a := range last.Activities {
		kinds[a.Kind]++
	}
	// One tool call produces one row: ToolStarted opens it with the argument
	// summary and ToolFinished completes that same row with its duration.
	// "Reasoning" is a status phase, so it stays out of the feed.
	if kinds["tool"] != 1 || kinds["phase"] != 0 {
		t.Fatalf("activities = %+v", last.Activities)
	}
	var toolRow *Activity
	for i := range last.Activities {
		if last.Activities[i].Kind == "tool" {
			toolRow = &last.Activities[i]
		}
	}
	if toolRow == nil || toolRow.Name != "read" || toolRow.Detail != "path=/tmp/x" {
		t.Fatalf("tool row = %+v", toolRow)
	}
	// Completion is not signalled by a non-zero duration: a fast call
	// legitimately reports 0ms, and the row above already proves the call was
	// recorded once with its arguments. Only one tool row may exist, which the
	// kinds check above already asserts.
	mu.Lock()
	got := append([]string(nil), finals...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "final" {
		t.Fatalf("finals = %v", got)
	}
	if s.Stats().State() != StateIdle {
		t.Fatalf("state = %s", s.Stats().State())
	}
}

func TestSessionCountsFailedTurns(t *testing.T) {
	bin := writeFake(t, fakeInitReply("sess-2", `[]`)+`
read -r _user
echo '{"type":"system","subtype":"init","protocol_version":"nekocode-headless/3","session_id":"sess-2","run_id":"run_2","model":{"provider":"openai","model":"m"}}'
echo '{"type":"result","input_id":"u-2","run_id":"run_2","ok":false,"stop_reason":"execution_error","result":"","error":"boom","duration_ms":5}'
sleep 5
`)
	s := New(Options{Bin: bin, Dir: t.TempDir()}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.Start(ctx, nil); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("u-2", "hi"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return s.Snapshot("c").Turns == 1 })
	snap := s.Snapshot("c")
	if snap.FailedTurns != 1 || snap.Last == nil || !snap.Last.IsError || snap.Last.Error != "boom" {
		t.Fatalf("snapshot = %+v last=%+v", snap, snap.Last)
	}
}

func TestSessionSettlesTurnThroughObserveRun(t *testing.T) {
	bin := writeFake(t, `
while read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      id=$(printf '%s' "$line" | grep -o '"request_id":"[^"]*"' | head -1 | cut -d'"' -f4)
      printf '%s\n' '{"type":"control_response","request_id":"'"$id"'","ok":true,"result":{"protocol_version":"nekocode-headless/3","session_id":"sess-obs","model":{"provider":"openai","model":"m"},"methods":["context.snapshot","observe.run"]}}'
      ;;
    *'"method":"observe.run"'*)
      id=$(printf '%s' "$line" | grep -o '"request_id":"[^"]*"' | head -1 | cut -d'"' -f4)
      printf '%s\n' '{"type":"control_response","request_id":"'"$id"'","ok":true,"result":{"run":{"id":"run_obs","state":"done","started_at":"2026-10-17T10:00:00Z","finished_at":"2026-10-17T10:00:09Z","duration_ms":9000,"tools":4,"tool_errors":1,"subagents":2},"tools":[{"name":"read","status":"done","duration_ms":12},{"name":"shell","status":"blocked","is_error":true,"duration_ms":30}]}}'
      ;;
    *'"type":"user"'*)
      printf '%s\n' '{"type":"system","subtype":"init","protocol_version":"nekocode-headless/3","session_id":"sess-obs","run_id":"run_obs","model":{"provider":"openai","model":"m"}}'
      printf '%s\n' '{"type":"result","input_id":"u-obs","run_id":"run_obs","ok":true,"stop_reason":"completed","result":"final text","duration_ms":120,"usage":{"turnInput":500,"turnCached":400,"turnNew":100,"turnOutput":30,"turnCacheReported":true}}'
      ;;
  esac
done
`)
	s := New(Options{Bin: bin, Dir: t.TempDir()}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var mu sync.Mutex
	var finals []string
	collect := func(final bool, text string) {
		if !final {
			return
		}
		mu.Lock()
		finals = append(finals, text)
		mu.Unlock()
	}
	if err := s.Start(ctx, collect); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("u-obs", "hello"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return s.Snapshot("c").Turns == 1 })

	snap := s.Snapshot("c")
	last := snap.Last
	if last == nil {
		t.Fatal("no turn recorded")
	}
	// The run observation wins for timing and tool counts.
	if last.DurationMS != 9000 {
		t.Fatalf("duration = %d, want observed 9000", last.DurationMS)
	}
	if last.ToolCalls != 4 || last.ToolErrors != 1 || last.SubAgents != 2 {
		t.Fatalf("tool stats = %d/%d subagents=%d", last.ToolCalls, last.ToolErrors, last.SubAgents)
	}
	// result.usage stays authoritative for tokens.
	if snap.Tokens.Input != 500 || snap.Tokens.Cached != 400 || snap.Tokens.Output != 30 {
		t.Fatalf("tokens = %+v", snap.Tokens)
	}
	// Observed tools replace the frame-derived activity list.
	if len(last.Activities) != 2 || last.Activities[1].Kind != "error" {
		t.Fatalf("activities = %+v", last.Activities)
	}
	// Activity times must come from the observation, never the zero time:
	// a zero time renders as a fixed clock reading in the dashboard.
	for _, a := range last.Activities {
		if a.At.IsZero() {
			t.Fatalf("activity %q has zero time", a.Name)
		}
	}
	if got := last.Activities[0].At.UTC().Format(time.RFC3339); got != "2026-10-17T10:00:00Z" {
		t.Fatalf("activity time = %s", got)
	}
	// The final text is still delivered exactly once.
	mu.Lock()
	got := append([]string(nil), finals...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "final text" {
		t.Fatalf("finals = %v", got)
	}
	if s.pendingRunCount() != 0 {
		t.Fatalf("pending observations left: %d", s.pendingRunCount())
	}
}

func TestSessionFallsBackWhenObserveRunNeverAnswers(t *testing.T) {
	bin := writeFake(t, fakeInitReply("sess-fb", `["observe.run"]`)+`
read -r _user
echo '{"type":"system","subtype":"init","protocol_version":"nekocode-headless/3","session_id":"sess-fb","run_id":"run_fb","model":{"provider":"openai","model":"m"}}'
echo '{"type":"result","input_id":"u-fb","run_id":"run_fb","ok":true,"stop_reason":"completed","result":"fallback text","duration_ms":321,"step_count":2,"usage":{"turnInput":10,"turnOutput":5}}'
sleep 10
`)
	s := New(Options{Bin: bin, Dir: t.TempDir()}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var mu sync.Mutex
	var finals []string
	collect := func(final bool, text string) {
		if !final {
			return
		}
		mu.Lock()
		finals = append(finals, text)
		mu.Unlock()
	}
	if err := s.Start(ctx, collect); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("u-fb", "hello"); err != nil {
		t.Fatal(err)
	}
	// Settlement must happen after settleWait even without an answer.
	waitForSlow(t, func() bool {
		return s.Snapshot("c").Turns == 1
	}, settleWait+2*time.Second)
	snap := s.Snapshot("c")
	if snap.Turns != 1 || snap.Last == nil || snap.Last.DurationMS != 321 || snap.Last.StepCount != 2 {
		t.Fatalf("fallback snapshot = %+v", snap.Last)
	}
	mu.Lock()
	got := append([]string(nil), finals...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "fallback text" {
		t.Fatalf("finals = %v", got)
	}
}

func TestLateObserveRunResponseIsIgnored(t *testing.T) {
	// Answer observe.run only after settleWait: the turn must already be
	// settled from the frame, and the late payload must change nothing.
	bin := writeFake(t, fakeInitReply("sess-late", `["observe.run"]`)+`
read -r _user
echo '{"type":"system","subtype":"init","protocol_version":"nekocode-headless/3","session_id":"sess-late","run_id":"run_late","model":{"provider":"openai","model":"m"}}'
echo '{"type":"result","input_id":"u-late","run_id":"run_late","ok":true,"stop_reason":"completed","result":"late text","duration_ms":111,"step_count":1,"usage":{"turnInput":7,"turnOutput":3}}'
sleep 1
while read -r line; do
  case "$line" in
    *'"method":"observe.run"'*)
      id=$(printf '%s' "$line" | grep -o '"request_id":"[^"]*"' | head -1 | cut -d'"' -f4)
      printf '%s\n' '{"type":"control_response","request_id":"'"$id"'","ok":true,"result":{"run":{"id":"run_late","duration_ms":99999,"tools":99}}}'
      ;;
  esac
done
`)
	s := New(Options{Bin: bin, Dir: t.TempDir()}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := s.Start(ctx, nil); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("u-late", "hello"); err != nil {
		t.Fatal(err)
	}
	waitForSlow(t, func() bool { return s.Snapshot("c").Turns == 1 }, settleWait+2*time.Second)
	first := s.Snapshot("c").Last
	if first == nil || first.DurationMS != 111 || first.ToolCalls != 0 {
		t.Fatalf("fallback turn = %+v", first)
	}
	if s.pendingRunCount() != 0 {
		t.Fatalf("pending observations left: %d", s.pendingRunCount())
	}
	// Give the late response time to arrive, then confirm it was ignored.
	time.Sleep(900 * time.Millisecond)
	snap := s.Snapshot("c")
	if snap.Turns != 1 {
		t.Fatalf("late response changed turn count: %d", snap.Turns)
	}
	if snap.Last == nil || snap.Last.DurationMS != 111 || snap.Last.ToolCalls != 0 {
		t.Fatalf("late response mutated the settled turn: %+v", snap.Last)
	}
	s.obsMu.Lock()
	markers := len(s.ctxPollIDs)
	s.obsMu.Unlock()
	if markers != 0 {
		t.Fatalf("observation request markers leaked: %d", markers)
	}
}

func waitForSlow(t *testing.T, cond func() bool, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func TestSessionMarksDeadOnExit(t *testing.T) {
	bin := writeFake(t, `read -r _user; exit 3`)
	s := New(Options{Bin: bin, Dir: t.TempDir()}, nil)
	ctx := context.Background()
	if err := s.Start(ctx, nil); err != nil {
		t.Fatal(err)
	}
	_ = s.Send("u-3", "hi")
	waitFor(t, func() bool { return s.Stats().State() == StateDead })
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func TestFinalAnswerAfterToolFailure(t *testing.T) {
	for _, tc := range []struct {
		name, stop, answer, runError string
		ok, wantFailed               bool
	}{
		{"answered", "completed", `"最终结论"`, "", true, false},
		{"run error", "execution_error", `"部分输出"`, "storage failure", false, true},
		{"cancelled", "cancelled", `"部分输出"`, "", false, true},
		{"step limit", "step_limit", `"部分输出"`, "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := New(Options{}, nil)
			s.stats.Send("u")
			s.stats.Started("run", "model", "thinking")
			s.stats.ToolStarted("call", "read", "")
			s.stats.ToolFinished("call", true)
			f := wireFrame{Type: "result", RunID: "run", OK: tc.ok, StopReason: tc.stop, Result: []byte(tc.answer), Error: tc.runError}
			s.observe(&f, nil, nil)
			snap := s.Snapshot("chat")
			if snap.Last.IsError != tc.wantFailed || (snap.FailedTurns > 0) != tc.wantFailed || snap.Last.ToolErrors != 1 {
				t.Fatalf("unexpected turn status: %+v", snap.Last)
			}
		})
	}
}

func TestResultBeforeToolObservation(t *testing.T) {
	for _, tc := range []struct {
		name, stop     string
		ok, wantFailed bool
	}{
		{"completed", "completed", true, false},
		{"execution_error", "execution_error", false, true},
		{"incomplete", "incomplete", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := New(Options{}, nil)
			s.stats.Send("u")
			s.stats.Started("run", "model", "thinking")
			reply := make(chan TurnRecord, 1)
			s.replies = map[string]*replyDestination{"u": {result: reply}}
			s.observe(&wireFrame{Type: "result", InputID: "u", RunID: "run", OK: tc.ok,
				StopReason: tc.stop, Result: []byte(`"最终结论"`)}, nil, nil)
			select {
			case rec := <-reply:
				var observed observedRun
				observed.Run.ToolErrors = 2
				got := mergeObserved(rec, observed)
				if rec.IsError != tc.wantFailed || got.IsError != tc.wantFailed || got.ToolErrors != 2 {
					t.Fatalf("reply=%+v merged=%+v", rec, got)
				}
			default:
				t.Fatal("missing chat reply")
			}
		})
	}
}
