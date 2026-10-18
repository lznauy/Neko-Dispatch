package session

import (
	"context"
	"os"
	"testing"
	"time"
)

// Manual end-to-end: repeated same-name tools must keep their own arguments and
// timings after the observe.run merge.
func TestRealBinaryRepeatedToolCallID(t *testing.T) {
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
	// Force several distinct reads so the same tool name repeats.
	if err := s.Send("u-repeat", "分别读取 go.mod 的第 1 行、第 2 行、第 3 行，逐个读，不要用一次读三行"); err != nil {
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
	seen := map[string]bool{}
	var rows int
	for _, a := range snap.Last.Activities {
		if a.Kind != "tool" && a.Kind != "error" {
			continue
		}
		rows++
		t.Logf("row: %-6s detail=%-30q dur=%-5d callID=%s", a.Name, a.Detail, a.DurationMS, a.CallID)
		if a.CallID == "" {
			t.Errorf("row %q has no call id", a.Detail)
		}
		if seen[a.CallID] {
			t.Errorf("call id %q reused across rows", a.CallID)
		}
		seen[a.CallID] = true
		if a.At.IsZero() {
			t.Errorf("row %q has zero time", a.Detail)
		}
		if a.DurationMS == 0 {
			t.Errorf("row %q was never completed", a.Detail)
		}
	}
	if rows != snap.Last.ToolCalls {
		t.Errorf("rows = %d, want one per call = %d", rows, snap.Last.ToolCalls)
	}
	t.Logf("toolCalls=%d rows=%d uniqueCallIDs=%d", snap.Last.ToolCalls, rows, len(seen))
}
