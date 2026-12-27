package session

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRejectedInputDoesNotLeaveRunningTurn(t *testing.T) {
	s := New(Options{}, nil)
	s.stdin = discardWriter{}
	if err := s.Send("bad", "   "); err != nil {
		t.Fatal(err)
	}
	var frame wireFrame
	if err := json.Unmarshal([]byte(`{"type":"system","subtype":"error","error":"empty user message","input_id":"bad"}`), &frame); err != nil {
		t.Fatal(err)
	}
	var notice string
	s.observe(&frame, nil, func(final bool, text string) {
		if final {
			notice = text
		}
	})
	if s.Stats().State() != StateIdle {
		t.Fatalf("rejected turn still %s", s.Stats().State())
	}
	if !strings.Contains(notice, "empty user message") {
		t.Fatalf("no rejection delivered: %q", notice)
	}
	if s.Snapshot("chat").Turns != 0 {
		t.Fatal("rejected input counted as executed turn")
	}
	s.seenMu.Lock()
	seen := s.seen["bad"]
	s.seenMu.Unlock()
	if seen {
		t.Fatal("rejected UUID cannot be retried")
	}
}

func TestRejectedQueuedInputDoesNotCorruptRunningTurn(t *testing.T) {
	s := New(Options{}, nil)
	s.stdin = discardWriter{}
	for _, id := range []string{"running", "rejected", "accepted"} {
		if err := s.Send(id, "hello"); err != nil {
			t.Fatal(err)
		}
	}
	s.Stats().Started("run_1", "m", "thinking")
	s.Stats().ToolStarted("call1", "read", "path=/first")
	var frame wireFrame
	json.Unmarshal([]byte(`{"type":"system","subtype":"error","error":"input queue full","input_id":"rejected"}`), &frame)
	s.observe(&frame, nil, nil)
	s.Stats().Finish(TurnRecord{UserUUID: "running", RunID: "run_1"})
	snap := s.Snapshot("chat")
	if snap.Current == nil || snap.Current.UserUUID != "accepted" {
		t.Fatalf("wrong next turn: %+v", snap.Current)
	}
	if snap.Last.ToolCalls != 1 {
		t.Fatal("rejection cleared current activity")
	}
}

func TestFinalRepliesDoNotWaitForObservation(t *testing.T) {
	s, pipe := newBufferedPipeSession(t)
	requests := json.NewDecoder(pipe)
	defer s.Close()
	s.Stats().SetSession("s", map[string]any{"methods": []any{"observe.run"}})
	var replies []string
	handler := func(final bool, text string) {
		if final {
			replies = append(replies, text)
		}
	}
	s.Stats().Send("u1")
	s.Stats().Started("run_1", "m", "thinking")
	s.observe(&wireFrame{Type: "result", RunID: "run_1", OK: true, Result: json.RawMessage(`"first"`)}, nil, handler)
	if len(replies) != 1 || replies[0] != "first" {
		t.Fatalf("first reply delayed by observation: %v", replies)
	}
	s.Stats().Send("u2")
	// Host observation requests remain distinct even if the runtime repeats a run ID.
	s.Stats().Started("run_1", "m", "thinking")
	s.observe(&wireFrame{Type: "result", RunID: "run_1", OK: true, Result: json.RawMessage(`"second"`)}, nil, handler)
	first := readObservationRequestID(t, requests)
	second := readObservationRequestID(t, requests)
	if first == second || s.pendingRunCount() != 2 {
		t.Fatalf("expected two independent requests, got %s and %s", first, second)
	}
	s.applyObservedResponse(second, json.RawMessage(`{"run":{"id":"run_1"}}`))
	s.applyObservedResponse(first, json.RawMessage(`{"run":{"id":"run_1"}}`))
	if s.pendingRunCount() != 0 || s.Snapshot("chat").Turns != 2 {
		t.Fatal("both observations must settle exactly once")
	}
	s.settleWG.Wait()
	if strings.Join(replies, ",") != "first,second" {
		t.Fatalf("reply order/duplicates: %v", replies)
	}
}

func TestMissingMessageIDGetsCorrelatableWireUUID(t *testing.T) {
	s, pr := newBufferedPipeSession(t)
	if err := s.Send("", "hello"); err != nil {
		t.Fatal(err)
	}
	frames := readAllFramesAfterClose(t, s, pr)
	var frame struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(frames[0], &frame); err != nil {
		t.Fatal(err)
	}
	if frame.ID == "" {
		t.Fatal("missing msgid left input uncorrelatable")
	}
	rejection := wireFrame{Type: "system", Subtype: "error", InputID: frame.ID, Error: "queue full"}
	s.observe(&rejection, nil, nil)
	if s.Stats().State() != StateIdle {
		t.Fatal("generated UUID did not clear rejected turn")
	}
}
