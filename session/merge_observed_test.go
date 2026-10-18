package session

import (
	"encoding/json"
	"testing"
	"time"
)

// The frame stream carries tool arguments; observe.run carries authoritative
// timing. Merging must keep both, otherwise the feed degrades to bare names.
func TestMergeObservedKeepsFrameArguments(t *testing.T) {
	start := time.Date(2026, 10, 17, 10, 0, 5, 0, time.UTC)
	raw := `{"run":{"id":"run_1","state":"done","started_at":"2026-10-17T10:00:00Z",
	          "finished_at":"2026-10-17T10:00:09Z","duration_ms":9000,"tools":1},
	        "tools":[{"name":"read","status":"done","started_at":"2026-10-17T10:00:05Z","duration_ms":42}]}`
	var obs observedRun
	if err := json.Unmarshal([]byte(raw), &obs); err != nil {
		t.Fatal(err)
	}

	base := TurnRecord{Activities: []Activity{
		{At: start, Kind: "tool", Name: "read", Detail: "path=/tmp/go.mod"},
	}}
	out := mergeObserved(base, obs)

	rows := toolRows(out.Activities)
	if len(rows) != 1 {
		t.Fatalf("tool rows = %+v", rows)
	}
	row := rows[0]
	if row.Detail != "path=/tmp/go.mod" {
		t.Fatalf("argument summary lost: %+v", row)
	}
	if row.DurationMS != 42 {
		t.Fatalf("duration not taken from observation: %+v", row)
	}
	if !row.At.Equal(start) {
		t.Fatalf("start time = %v", row.At)
	}
}

// A frame row that never received its tool_result still appears, and tools the
// frame missed are appended from the observation.
func TestMergeObservedAddsMissingTools(t *testing.T) {
	raw := `{"run":{"id":"run_1","state":"done","started_at":"2026-10-17T10:00:00Z","duration_ms":100},
	        "tools":[{"name":"read","status":"done","duration_ms":5},{"name":"shell","status":"blocked","is_error":true,"duration_ms":7}]}`
	var obs observedRun
	if err := json.Unmarshal([]byte(raw), &obs); err != nil {
		t.Fatal(err)
	}
	base := TurnRecord{Activities: []Activity{{Kind: "tool", Name: "read", Detail: "path=/a"}}}
	out := mergeObserved(base, obs)

	names := map[string]Activity{}
	for _, a := range toolRows(out.Activities) {
		names[a.Name] = a
	}
	if len(names) != 2 {
		t.Fatalf("tool rows = %+v", out.Activities)
	}
	if names["read"].Detail != "path=/a" {
		t.Fatalf("read lost its arguments: %+v", names["read"])
	}
	if names["shell"].Kind != "error" || !names["shell"].IsError {
		t.Fatalf("blocked tool not marked as error: %+v", names["shell"])
	}
}

// Without any frame rows the observation alone still renders.
func TestMergeObservedWithoutFrameRows(t *testing.T) {
	raw := `{"run":{"id":"run_1","state":"done","started_at":"2026-10-17T10:00:00Z","duration_ms":100},
	        "tools":[{"name":"read","status":"done","duration_ms":5}]}`
	var obs observedRun
	if err := json.Unmarshal([]byte(raw), &obs); err != nil {
		t.Fatal(err)
	}
	out := mergeObserved(TurnRecord{}, obs)
	if len(out.Activities) != 1 || out.Activities[0].Name != "read" || out.Activities[0].At.IsZero() {
		t.Fatalf("activities = %+v", out.Activities)
	}
}
