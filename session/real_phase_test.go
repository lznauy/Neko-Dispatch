package session

import (
	"context"
	"os"
	"testing"
	"time"
)

// Manual end-to-end check: a real multi-step turn must produce one row per tool
// call and no phase rows.
func TestRealBinaryPhaseCollapse(t *testing.T) {
	bin := os.Getenv("REAL_NEKOCODE_BIN")
	if bin == "" {
		t.Skip("REAL_NEKOCODE_BIN unset")
	}
	s := New(Options{Bin: bin, Dir: t.TempDir()}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	if err := s.Start(ctx, nil); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("u-phase", "用 grep 找出 go.mod 里的 module 行，再用 read 读一次，然后告诉我结果"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(150 * time.Second)
	for time.Now().Before(deadline) && s.Snapshot("c").Turns == 0 {
		time.Sleep(200 * time.Millisecond)
	}
	snap := s.Snapshot("c")
	if snap.Last == nil {
		t.Fatal("no turn settled")
	}
	for _, a := range snap.Last.Activities {
		t.Logf("row: %-8s %-14s detail=%q dur=%dms", a.Kind, a.Name, a.Detail, a.DurationMS)
		// Phases are status; the feed lists work.
		if a.Kind == "phase" {
			t.Errorf("phase leaked into the feed: %+v", a)
		}
	}
	tools := len(toolRows(snap.Last.Activities))
	t.Logf("toolCalls=%d activities=%d toolRows=%d", snap.Last.ToolCalls, len(snap.Last.Activities), tools)
	if tools != snap.Last.ToolCalls {
		t.Errorf("tool rows = %d, want one per call = %d", tools, snap.Last.ToolCalls)
	}
}
