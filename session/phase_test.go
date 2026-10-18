package session

import (
	"testing"
)

// The execution feed lists work, not status. The agent emits a phase per step
// ("Thinking", "Reasoning", "Waiting", ...) and "Running <tool>" only announces
// a tool call that already has its own row, so no phase becomes a feed row.
func TestPhasesStayOutOfFeed(t *testing.T) {
	s := NewStats()
	s.Send("u1")
	s.Started("run_1", "m", "Thinking")

	for _, phase := range []string{
		"Thinking", "Reasoning", "Waiting", "Ready", "done", "explore",
		"Running grep", "Running read",
	} {
		s.Phase(phase)
	}

	if rows := s.Activities(); len(rows) != 0 {
		t.Fatalf("phase produced feed rows: %+v", rows)
	}
}

// The current phase is still tracked even though it never reaches the feed.
func TestPhaseUpdatesCurrentPhase(t *testing.T) {
	s := NewStats()
	s.Send("u1")
	s.Started("run_1", "m", "Thinking")

	s.Phase("Reasoning")
	if got := s.CurrentPhase(); got != "Reasoning" {
		t.Fatalf("current phase = %q", got)
	}
	s.Phase("Running grep")
	if got := s.CurrentPhase(); got != "Running grep" {
		t.Fatalf("current phase = %q", got)
	}
}

// Tool calls are the feed content; a phase signal between them must not add a
// row or disturb the tool row that a later tool_result completes.
func TestPhaseDoesNotDisturbToolRows(t *testing.T) {
	s := NewStats()
	s.Send("u1")
	s.Started("run_1", "m", "Thinking")

	s.Phase("Thinking")
	s.ToolStarted("c1", "read", "path=/tmp/x")
	s.Phase("Running read")
	s.ToolFinished("c1", false)
	s.Phase("Reasoning")

	rows := s.Activities()
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want only the tool row: %+v", len(rows), rows)
	}
	if rows[0].Kind != "tool" || rows[0].Detail != "path=/tmp/x" {
		t.Fatalf("tool row = %+v", rows[0])
	}
	// A sub-millisecond call reports 0ms; what matters is that the phase did
	// not replace the tool row.
	if rows[0].Name != "read" {
		t.Fatalf("tool row was replaced: %+v", rows[0])
	}
}

// Phase signals must not consume the activity ring.
func TestPhasesDoNotEvictTools(t *testing.T) {
	s := NewStats()
	s.Send("u1")
	s.Started("run_1", "m", "Thinking")
	s.ToolStarted("c1", "read", "path=/tmp/x")
	s.ToolFinished("c1", false)
	for i := 0; i < maxActivities*2; i++ {
		s.Phase("Thinking")
		s.Phase("Reasoning")
		s.Phase("Running grep")
	}
	tools := len(toolRows(s.Activities()))
	if tools != 1 {
		t.Fatalf("tool rows = %d, want the tool to survive: %+v", tools, s.Activities())
	}
}
