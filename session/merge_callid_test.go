package session

import (
	"encoding/json"
	"testing"
	"time"
)

// A turn may call the same tool more than once. Pairing rows with run-store
// entries by name and position attaches one call's arguments to another's
// duration; the call id is what keeps them straight.
func TestMergeObservedMatchesRepeatedToolByCallID(t *testing.T) {
	t0 := time.Date(2026, 10, 18, 10, 0, 0, 0, time.UTC)
	// Frame order: b then a, no usable timestamps yet.
	base := TurnRecord{
		StartedAt:  t0,
		FinishedAt: t0.Add(10 * time.Second),
		Activities: []Activity{
			{Kind: "tool", Name: "read", CallID: "c2", Detail: "path=/b.go", DurationMS: 7},
			{Kind: "tool", Name: "read", CallID: "c1", Detail: "path=/a.go", DurationMS: 5},
		},
	}
	// Run store reports them the other way round.
	raw := `{"run":{"id":"run_1","state":"done","started_at":"2026-10-18T10:00:00Z","duration_ms":10000,"tools":2},
	        "tools":[
	          {"call_id":"c1","name":"read","status":"done","started_at":"2026-10-18T10:00:01Z","duration_ms":500},
	          {"call_id":"c2","name":"read","status":"done","started_at":"2026-10-18T10:00:02Z","duration_ms":700}]}`
	var obs observedRun
	if err := json.Unmarshal([]byte(raw), &obs); err != nil {
		t.Fatal(err)
	}
	out := mergeObserved(base, obs)

	rows := toolRows(out.Activities)
	if len(rows) != 2 {
		t.Fatalf("tool rows = %d, want 2: %+v", len(rows), rows)
	}
	// Each row must keep its own arguments and take the timing of its own call.
	want := map[string]struct {
		dur   int64
		at    string
		order int
	}{
		"path=/b.go": {700, "10:00:02", 0},
		"path=/a.go": {500, "10:00:01", 1},
	}
	for i, row := range rows {
		w, ok := want[row.Detail]
		if !ok {
			t.Fatalf("unexpected row %+v", row)
		}
		if i != w.order {
			t.Errorf("%s at position %d, want %d", row.Detail, i, w.order)
		}
		if row.DurationMS != w.dur {
			t.Errorf("%s duration = %d, want %d", row.Detail, row.DurationMS, w.dur)
		}
		if got := row.At.UTC().Format("15:04:05"); got != w.at {
			t.Errorf("%s start = %s, want %s", row.Detail, got, w.at)
		}
		if row.CallID == "" {
			t.Errorf("%s lost its call id", row.Detail)
		}
	}
}

// Entries without ids (older run records) still pair by name and position.
func TestMergeObservedFallsBackWithoutCallID(t *testing.T) {
	t0 := time.Date(2026, 10, 18, 10, 0, 0, 0, time.UTC)
	base := TurnRecord{
		StartedAt:  t0,
		FinishedAt: t0.Add(10 * time.Second),
		Activities: []Activity{
			{Kind: "tool", Name: "read", Detail: "path=/a"},
			{Kind: "tool", Name: "grep", Detail: "pattern=x"},
		},
	}
	raw := `{"run":{"id":"run_1","state":"done","started_at":"2026-10-18T10:00:00Z","duration_ms":1000,"tools":2},
	        "tools":[
	          {"name":"read","status":"done","duration_ms":11},
	          {"name":"grep","status":"done","duration_ms":22}]}`
	var obs observedRun
	if err := json.Unmarshal([]byte(raw), &obs); err != nil {
		t.Fatal(err)
	}
	out := mergeObserved(base, obs)
	rows := toolRows(out.Activities)
	if len(rows) != 2 {
		t.Fatalf("tool rows = %d: %+v", len(rows), rows)
	}
	if rows[0].Detail != "path=/a" || rows[0].DurationMS != 11 {
		t.Errorf("first row = %+v", rows[0])
	}
	if rows[1].Detail != "pattern=x" || rows[1].DurationMS != 22 {
		t.Errorf("second row = %+v", rows[1])
	}
}

// A row whose id the run store does not know must not steal another call's
// timing through the name fallback.
func TestMergeObservedUnknownCallIDDoesNotSteal(t *testing.T) {
	t0 := time.Date(2026, 10, 18, 10, 0, 0, 0, time.UTC)
	base := TurnRecord{
		StartedAt:  t0,
		FinishedAt: t0.Add(10 * time.Second),
		Activities: []Activity{
			{Kind: "tool", Name: "read", CallID: "c-unknown", Detail: "path=/x"},
		},
	}
	raw := `{"run":{"id":"run_1","state":"done","started_at":"2026-10-18T10:00:00Z","duration_ms":1000,"tools":1},
	        "tools":[{"call_id":"c1","name":"read","status":"done","duration_ms":99}]}`
	var obs observedRun
	if err := json.Unmarshal([]byte(raw), &obs); err != nil {
		t.Fatal(err)
	}
	out := mergeObserved(base, obs)
	rows := toolRows(out.Activities)
	// The frame row keeps its own (unmatched) data and the run entry is appended.
	if len(rows) != 2 {
		t.Fatalf("tool rows = %d, want the unmatched entry appended: %+v", len(rows), rows)
	}
	if rows[0].Detail != "path=/x" || rows[0].DurationMS != 0 {
		t.Errorf("frame row was overwritten: %+v", rows[0])
	}
}

func toolRows(acts []Activity) []Activity {
	out := make([]Activity, 0, len(acts))
	for _, a := range acts {
		if a.Kind == "tool" || a.Kind == "error" {
			out = append(out, a)
		}
	}
	return out
}

// A frame row carrying a call id can still pair with a run-store entry that has
// none: older run records omit it. Failing to pair would append the observation
// as a second row with no arguments.
func TestMergeObservedOneSidedCallID(t *testing.T) {
	t0 := time.Date(2026, 10, 18, 10, 0, 0, 0, time.UTC)
	base := TurnRecord{
		StartedAt:  t0,
		FinishedAt: t0.Add(9 * time.Second),
		Activities: []Activity{
			{Kind: "tool", Name: "read", CallID: "c1", Detail: "path=/a"},
			{Kind: "tool", Name: "read", CallID: "c2", Detail: "path=/b"},
		},
	}
	raw := `{"run":{"id":"r","state":"done","duration_ms":9000},"tools":[
	          {"name":"read","status":"done","duration_ms":11},
	          {"name":"read","status":"done","duration_ms":22}]}`
	var obs observedRun
	if err := json.Unmarshal([]byte(raw), &obs); err != nil {
		t.Fatal(err)
	}
	rows := toolRows(mergeObserved(base, obs).Activities)
	if len(rows) != 2 {
		t.Fatalf("tool rows = %d, want 2 (duplicates appended): %+v", len(rows), rows)
	}
	if rows[0].Detail != "path=/a" || rows[0].DurationMS != 11 {
		t.Errorf("first row = %+v", rows[0])
	}
	if rows[1].Detail != "path=/b" || rows[1].DurationMS != 22 {
		t.Errorf("second row = %+v", rows[1])
	}
}
