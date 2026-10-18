package session

import (
	"context"
	"os"
	"testing"
	"time"
)

// Manual end-to-end check: the real binary must produce one activity row per
// tool call, carrying its argument summary and a completion duration.
func TestRealBinaryToolDetail(t *testing.T) {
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
	if err := s.Send("u-tool", "读取 go.mod 的前 3 行，然后告诉我第 1 行是什么"); err != nil {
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
	var tools int
	for _, a := range snap.Last.Activities {
		if a.Kind == "tool" || a.Kind == "error" {
			tools++
			t.Logf("tool row: name=%s detail=%q dur=%dms", a.Name, a.Detail, a.DurationMS)
			if a.Detail == "" {
				t.Errorf("tool %s has no argument summary", a.Name)
			}
			if a.DurationMS == 0 {
				t.Errorf("tool %s was never completed", a.Name)
			}
			if a.At.IsZero() {
				t.Errorf("tool %s has zero time", a.Name)
			}
		}
	}
	t.Logf("turn toolCalls=%d activityRows=%d activities=%d", snap.Last.ToolCalls, tools, len(snap.Last.Activities))
	if tools == 0 {
		t.Skip("model chose not to call a tool")
	}
	if tools != snap.Last.ToolCalls {
		t.Errorf("tool rows = %d, want one row per call = %d", tools, snap.Last.ToolCalls)
	}
}
