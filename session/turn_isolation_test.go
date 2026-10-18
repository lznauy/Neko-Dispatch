package session

import "testing"

// A new turn must not inherit index mappings from the previous one.
func TestSendClearsToolActivityIndex(t *testing.T) {
	s := NewStats()
	s.Send("u1")
	s.Started("run_1", "m", "Thinking")
	s.ToolStarted("id-1", "read", "path=/a")
	// Turn ends without a tool_result (e.g. the frame was dropped).
	s.Finish(TurnRecord{ID: "u1"})

	// New turn: a different tool occupies actLog[0].
	s.Send("u2")
	s.Started("run_2", "m", "Thinking")
	s.ToolStarted("id-2", "grep", "pattern=x")

	// A late tool_result for the OLD id must not rewrite the new row.
	s.ToolFinished("id-1", true)

	rows := s.Activities()
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1: %+v", len(rows), rows)
	}
	if rows[0].Name != "grep" || rows[0].IsError {
		t.Fatalf("new turn's row was corrupted by a stale id: %+v", rows[0])
	}
}
