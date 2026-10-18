package session

import (
	"testing"
	"time"
)

// The live path and the rebuild path must agree on a turn's id: one derives it
// from the message uuid, the other from "<session>/<run>". If they diverge the
// same turn is stored twice and every sync re-inserts the recorded copy.
func TestFinishDerivesRunScopedID(t *testing.T) {
	st := NewStats()
	now := time.Now()
	st.Send("865fc567a4ea20bfb06a76e0a4234ea3") // open the live turn
	st.Started("run_6", "m1", "thinking")
	st.SetSession("20261018T072408-126250336", nil)

	rec := st.Finish(TurnRecord{
		ID: "865fc567a4ea20bfb06a76e0a4234ea3", UserUUID: "865fc567a4ea20bfb06a76e0a4234ea3",
		RunID: "run_6", StartedAt: now, FinishedAt: now.Add(5 * time.Second),
	})
	want := "20261018T072408-126250336/run_6"
	if rec.ID != want {
		t.Fatalf("id = %q, want %q (uuid id would duplicate the rebuilt turn)", rec.ID, want)
	}
}

// Without a run id (older runtimes) the uuid id must be left alone.
func TestFinishKeepsUUIDWhenRunUnknown(t *testing.T) {
	st := NewStats()
	st.Send("uuid-1")
	st.SetSession("20261018T072408-126250336", nil)
	rec := st.Finish(TurnRecord{ID: "uuid-1", UserUUID: "uuid-1", StartedAt: time.Now(), FinishedAt: time.Now()})
	if rec.ID != "uuid-1" {
		t.Fatalf("id = %q, want the original uuid id", rec.ID)
	}
}
