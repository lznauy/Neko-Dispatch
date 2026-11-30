package router

import (
	"testing"

	"nekodispatch/obs"
	"nekodispatch/session"
)

// A late callback from a replaced process must not evict the session that
// took its place.
func TestOldSessionExitDoesNotForgetNewSession(t *testing.T) {
	live := obs.NewLive()
	r := New(Options{}, nil)

	oldStats := session.NewStats()
	oldObs := r.newObserver("chat", live, oldStats)

	// The slot is replaced by a fresh subprocess.
	newStats := session.NewStats()
	newObs := r.newObserver("chat", live, newStats)
	_ = newObs

	// The old process finally exits and reports it.
	oldObs.SessionExited(nil, true)

	if _, ok := live.Snapshot("chat"); !ok {
		t.Fatal("the replacement session was evicted from the live registry")
	}
	if got, ok := live.Stats("chat"); !ok || got != newStats {
		t.Fatalf("live registry points at the wrong session: %+v", got)
	}
}
