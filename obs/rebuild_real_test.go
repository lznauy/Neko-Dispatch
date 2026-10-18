package obs

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Manual check against the real NekoCode run log: rebuild from whatever is on
// disk and report what came back.
func TestRebuildRealRuns(t *testing.T) {
	root := realRunsDir(t)

	// Every session directory that has runs is attributed to a synthetic chat,
	// so the test measures the decoder rather than the session map.
	owners := map[string]string{}
	entries, err := readDirNames(root)
	if err != nil {
		t.Skipf("no run log at %s: %v", root, err)
	}
	for _, name := range entries {
		owners[name] = "chat-" + name
	}
	if len(owners) == 0 {
		t.Skip("run log is empty")
	}

	store := newStore(t)
	res, err := RebuildTurns(context.Background(), store, root, owners)
	if err != nil {
		t.Fatal(err)
	}
	if res.Restored == 0 {
		t.Skip("no settled runs recorded on disk")
	}
	t.Logf("restored %d turns from %s (full=%v)", res.Restored, root, res.Full)

	turns, total, err := store.Turns(context.Background(), TurnQuery{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("query reports total=%d", total)
	var withTokens, withTools, zeroTime int
	for _, turn := range turns {
		t.Logf("  run=%s session=%s dur=%dms tools=%d/%d in=%d out=%d steps=%d stop=%s",
			turn.RunID, turn.SessionID, turn.DurationMS, turn.ToolCalls, turn.ToolErrors,
			turn.Usage.TurnInput, turn.Usage.TurnOutput, turn.StepCount, turn.StopReason)
		if turn.Usage.TurnInput > 0 {
			withTokens++
		}
		if turn.ToolCalls > 0 {
			withTools++
		}
		if turn.StartedAt.IsZero() || turn.FinishedAt.IsZero() {
			zeroTime++
		}
	}
	if zeroTime > 0 {
		t.Errorf("%d rebuilt turns have zero timestamps", zeroTime)
	}
	if withTokens == 0 {
		t.Error("no rebuilt turn carried token usage")
	}
}

// realRunsDir locates NekoCode's run log under the current home directory.
func realRunsDir(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no home directory: %v", err)
	}
	return filepath.Join(home, ".nekocode", "runs")
}

// readDirNames lists the directory entries, skipping files.
func readDirNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names, nil
}
