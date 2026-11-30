package session

import (
	"testing"
	"time"
)

// The dashboard renders activity times verbatim, so a zero time would show up
// as the same misleading clock reading on every row.
func TestObservedToolActivitiesUsesReportedStart(t *testing.T) {
	start := time.Date(2026, 10, 17, 10, 0, 0, 0, time.UTC)
	turnStart := start.Add(-time.Minute)
	turnEnd := start.Add(time.Minute)

	tools := []observedTool{
		{Name: "read", Status: "done", StartedAt: start, DurationMS: 12},
		{Name: "shell", Status: "blocked", IsError: true, StartedAt: start.Add(time.Second), DurationMS: 30},
	}
	acts := observedToolActivities(tools, turnStart, turnEnd)
	if len(acts) != 2 {
		t.Fatalf("activities = %+v", acts)
	}
	if !acts[0].At.Equal(start) || !acts[1].At.Equal(start.Add(time.Second)) {
		t.Fatalf("times = %v / %v", acts[0].At, acts[1].At)
	}
	if acts[1].Kind != "error" || !acts[1].IsError {
		t.Fatalf("blocked tool = %+v", acts[1])
	}
}

// Older run records carry no per-tool start time; the turn bounds are used
// instead of leaving the zero time in place.
func TestObservedToolActivitiesFallsBackToTurnBounds(t *testing.T) {
	turnStart := time.Date(2026, 10, 17, 10, 0, 0, 0, time.UTC)
	turnEnd := turnStart.Add(9 * time.Second)

	acts := observedToolActivities([]observedTool{{Name: "read", Status: "done"}}, turnStart, turnEnd)
	if len(acts) != 1 {
		t.Fatalf("activities = %+v", acts)
	}
	if !acts[0].At.Equal(turnStart) {
		t.Fatalf("fallback time = %v, want turn start", acts[0].At)
	}

	// When even the turn has no start, the finish time is the last resort.
	acts = observedToolActivities([]observedTool{{Name: "read", Status: "done"}}, time.Time{}, turnEnd)
	if !acts[0].At.Equal(turnEnd) {
		t.Fatalf("fallback time = %v, want turn finish", acts[0].At)
	}
}

func TestLiveToolSnapshotTracksCurrentTurn(t *testing.T) {
	stats := NewStats()
	stats.Send("one")
	changed := stats.WatchActivity()
	stats.ToolStarted("call", "read", "a.txt")
	select {
	case <-changed:
	default:
		t.Fatal("tool start did not notify activity listeners")
	}
	before := stats.Snapshot("chat")
	changed = stats.WatchActivity()
	stats.ToolFinished("call", false)
	select {
	case <-changed:
	default:
		t.Fatal("tool completion did not notify activity listeners")
	}
	after := stats.Snapshot("chat")
	if len(before.Current.Activities) != 1 || !before.Current.Activities[0].InProgress ||
		len(after.Current.Activities) != 1 || after.Current.Activities[0].InProgress {
		t.Fatal("expected independent running and completed copies of the same tool")
	}
	stats.Finish(TurnRecord{UserUUID: "one"})
	stats.Send("two")
	if snap := stats.Snapshot("chat"); len(snap.Current.Activities) != 0 || len(snap.Last.Activities) != 1 {
		t.Fatal("previous turn activities leaked into the active turn")
	}
}
