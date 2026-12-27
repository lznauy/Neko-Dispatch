package session

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

// TestRealBinaryEndToEnd drives the installed nekocode binary through the
// session layer exactly as nekodispatch does. It only runs when REAL_NEKOCODE_BIN
// is set; it is a manual end-to-end check, not part of the default suite.
func TestRealBinaryEndToEnd(t *testing.T) {
	bin := os.Getenv("REAL_NEKOCODE_BIN")
	if bin == "" {
		t.Skip("REAL_NEKOCODE_BIN unset")
	}
	var mu sync.Mutex
	var events []string
	note := func(s string) {
		mu.Lock()
		events = append(events, s)
		mu.Unlock()
	}
	obs := &recordingObserver{log: note}
	s := New(Options{Bin: bin, Dir: t.TempDir()}, func(*Stats) Observer { return obs })
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := s.Start(ctx, func(final bool, text string) {
		note(fmt.Sprintf("onFrame final=%v len=%d", final, len(text)))
	}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("u-real", "只回复 OK 两个字，不要使用任何工具"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(110 * time.Second)
	for time.Now().Before(deadline) && s.Snapshot("c").Turns == 0 {
		time.Sleep(100 * time.Millisecond)
	}
	snap := s.Snapshot("c")
	t.Logf("turns=%d state=%s observeMethod=%v", snap.Turns, snap.State, s.Stats().Method("observe.run"))
	if snap.Last != nil {
		t.Logf("last duration=%d tools=%d activities=%d tokens in=%d out=%d",
			snap.Last.DurationMS, snap.Last.ToolCalls, len(snap.Last.Activities),
			snap.Last.Usage.TurnInput, snap.Last.Usage.TurnOutput)
	}
	mu.Lock()
	for _, e := range events {
		if len(e) > 160 {
			e = e[:160]
		}
		t.Log("event:", e)
	}
	mu.Unlock()
	if snap.Turns == 0 {
		t.Fatal("no turn settled from the real binary")
	}
	if !s.Stats().Method("observe.run") {
		t.Fatalf("real binary did not advertise observe.run; methods=%v", s.Stats().Methods())
	}
	if snap.Last == nil || snap.Last.DurationMS == 0 {
		t.Fatalf("turn has no settled data: %+v", snap.Last)
	}
}

type recordingObserver struct{ log func(string) }

func (o *recordingObserver) SessionStarted(int, bool) {}
func (o *recordingObserver) SessionID(id string, init map[string]any) {
	methods, _ := init["methods"].([]any)
	o.log(fmt.Sprintf("SessionID %s methods=%d", id, len(methods)))
	for _, m := range methods {
		if s, ok := m.(string); ok && (s == "observe.run" || s == "context.snapshot") {
			o.log("  method " + s)
		}
	}
}
func (o *recordingObserver) TurnFinished(rec TurnRecord) {
	o.log(fmt.Sprintf("TurnFinished duration=%d tools=%d", rec.DurationMS, rec.ToolCalls))
}
func (o *recordingObserver) SessionExited(err error, expected bool) {
	o.log(fmt.Sprintf("SessionExited err=%v expected=%v", err, expected))
}
