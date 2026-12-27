package session

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestCoordinatorRunKeepsQueuedInputs(t *testing.T) {
	s := New(Options{}, nil)
	s.stdin = discardWriter{}
	for _, id := range []string{"first", "second"} {
		if err := s.Send(id, "hello"); err != nil {
			t.Fatal(err)
		}
	}
	read := func(frames string) {
		t.Helper()
		if err := s.readLoop(t.Context(), strings.NewReader(frames), nil); err != nil {
			t.Fatal(err)
		}
	}
	read(`{"type":"system","subtype":"init","session_id":"sid","run_id":"review","input_id":"review","source":{"kind":"task_completion","id":"plan"}}
{"type":"tool_use","id":"call","name":"read"}`)
	snap := s.Snapshot("chat")
	if snap.State != StateRunning || snap.Current == nil || snap.Current.UserUUID != "review" {
		t.Fatalf("missing coordinator turn: %+v", snap)
	}
	read(`{"type":"result","session_id":"sid","run_id":"review","input_id":"review","ok":true,"stop_reason":"completed","result":"reviewed"}`)
	snap = s.Snapshot("chat")
	if snap.Last == nil || snap.Last.ID != "sid/review" || snap.Last.ToolCalls != 1 ||
		snap.Current == nil || snap.Current.UserUUID != "first" || snap.Current.ToolCalls != 0 {
		t.Fatalf("review consumed or contaminated first input: %+v", snap)
	}
	read(`{"type":"system","subtype":"init","session_id":"sid","run_id":"run_1","input_id":"first"}
{"type":"result","session_id":"sid","run_id":"run_1","input_id":"first","ok":true,"stop_reason":"completed","result":"done"}`)
	snap = s.Snapshot("chat")
	if snap.Last.ID != "sid/run_1" || snap.Last.ToolCalls != 0 || snap.Current == nil || snap.Current.UserUUID != "second" {
		t.Fatalf("user queue out of order: %+v", snap)
	}
}

func TestQueuedTurnsKeepSeparateState(t *testing.T) {
	st := NewStats()
	st.SetSession("session-1", nil)
	st.Send("u1")
	st.Started("run_1", "m1", "thinking")
	st.ToolStarted("call1", "read", "path=/first")
	st.Send("u2")
	if got := st.Snapshot("chat").Current.UserUUID; got != "u1" {
		t.Fatalf("queued send replaced active turn: %s", got)
	}
	first := st.Finish(TurnRecord{UserUUID: "u1", RunID: "run_1"})
	if first.ToolCalls != 1 || len(first.Activities) != 1 {
		t.Fatalf("first turn lost activity: %+v", first)
	}
	snap := st.Snapshot("chat")
	if snap.Current == nil || snap.Current.UserUUID != "u2" || snap.State != StateRunning {
		t.Fatalf("queued turn lost: %+v", snap)
	}
	st.Started("run_2", "m2", "thinking")
	second := st.Finish(TurnRecord{UserUUID: "u2", RunID: "run_2"})
	if second.ToolCalls != 0 || len(second.Activities) != 0 || second.RunID != "run_2" {
		t.Fatalf("second turn inherited first: %+v", second)
	}
}

func TestContextResponseEnvelope(t *testing.T) {
	s := New(Options{}, nil)
	s.obsMu.Lock()
	s.markRequestLocked("obs-ctx-test")
	s.obsMu.Unlock()
	var frame wireFrame
	if err := json.Unmarshal([]byte(`{"type":"control_response","request_id":"obs-ctx-test","ok":true,"result":{"context":{"budget":100,"used":25}}}`), &frame); err != nil {
		t.Fatal(err)
	}
	s.observeControlResponse(&frame)
	if got := s.Stats().Context(); got == nil || got.Budget != 100 || got.Used != 25 {
		t.Fatalf("context response discarded: %+v", got)
	}
}

type checkingWriter struct {
	t *testing.T
	s *Session
}

func (w checkingWriter) Write(p []byte) (int, error) {
	w.t.Helper()
	snap := w.s.Snapshot("chat")
	if snap.Current == nil || snap.Current.UserUUID != "fast" {
		w.t.Error("stdin written before turn state registered")
	}
	return len(p), nil
}
func (checkingWriter) Close() error { return nil }
func TestSendRegistersTurnBeforeWriting(t *testing.T) {
	s := New(Options{}, nil)
	s.stdin = checkingWriter{t, s}
	if err := s.Send("fast", "hello"); err != nil {
		t.Fatal(err)
	}
}

func TestObservationSettlementDoesNotEraseNextTurn(t *testing.T) {
	s, pipe := newBufferedPipeSession(t)
	s.Stats().SetSession("session-1", map[string]any{"methods": []any{"observe.run"}})
	s.Stats().Send("u1")
	s.Stats().Started("run_1", "m1", "thinking")
	s.Stats().ToolStarted("call1", "read", "path=/first")
	s.Stats().Send("u2")
	s.observe(&wireFrame{Type: "result", InputID: "u1", RunID: "run_1", OK: true}, nil, nil)
	s.Stats().Started("run_2", "m2", "thinking")
	s.Stats().ToolStarted("call2", "shell", "command=second")
	id := readObservationRequestID(t, json.NewDecoder(pipe))
	s.applyObservedResponse(id, json.RawMessage(`{"run":{"id":"run_1","tools":1}}`))
	snap := s.Snapshot("chat")
	if snap.Current == nil || snap.Current.RunID != "run_2" || snap.State != StateRunning {
		t.Fatalf("late settlement erased next turn: %+v", snap)
	}
	if snap.Last == nil || snap.Last.Model != "m1" || len(snap.Last.Activities) != 1 || snap.Last.Activities[0].CallID != "call1" {
		t.Fatalf("settlement borrowed next turn state: %+v", snap.Last)
	}
	acts := s.Stats().Activities()
	if len(acts) != 1 || acts[0].CallID != "call2" {
		t.Fatalf("next activities corrupted: %+v", acts)
	}
	s.Stats().Died(nil)
}

func readObservationRequestID(t *testing.T, dec *json.Decoder) string {
	t.Helper()
	var frame wireFrame
	if err := dec.Decode(&frame); err != nil || frame.RequestID == "" {
		t.Fatalf("invalid observation request %q: %v", frame.RequestID, err)
	}
	return frame.RequestID
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return io.Discard.Write(p) }
func (discardWriter) Close() error                { return nil }

func TestContextPollingDoesNotExtendIdleLifetime(t *testing.T) {
	st := NewStats()
	st.Send("u1")
	st.Finish(TurnRecord{})
	before := st.LastActivity()
	st.ContextUpdated(ContextSnapshot{Budget: 100, Used: 25})
	if !st.LastActivity().Equal(before) {
		t.Fatal("read-only context polling extends idle lifetime")
	}
}

func TestDelayedSettlementDoesNotReviveExitedSession(t *testing.T) {
	st := NewStats()
	st.Send("u1")
	rec := st.Capture(TurnRecord{RunID: "run_1"})
	st.Died(nil)
	st.Finish(rec)
	if st.State() != StateDead {
		t.Fatal("settlement revived dead process")
	}
}

func TestWaitDrainsPendingSettlementBeforeExit(t *testing.T) {
	bin := writeFake(t, fakeInitReply("sess", `["observe.run"]`)+`
 read -r user
 echo '{"type":"system","subtype":"init","protocol_version":"nekocode-headless/3","session_id":"sess","run_id":"run_1","model":{"provider":"openai","model":"m"}}'
 echo '{"type":"result","input_id":"u1","run_id":"run_1","ok":true,"stop_reason":"completed","result":"done"}'
 read -r observation
 exit 0`)
	s := New(Options{Bin: bin}, nil)
	var delivered bool
	if err := s.Start(context.Background(), func(final bool, text string) {
		if final {
			delivered = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Send("u1", "hello"); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	if !delivered {
		t.Fatal("Wait returned before final callback")
	}
	if s.Stats().State() != StateDead {
		t.Fatal("settlement revived exited process")
	}
	s.Close()
}
