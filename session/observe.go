package session

import (
	"encoding/json"
	"fmt"
	"time"
)

// observedRun mirrors the observe.run payload. Only fields the host persists
// are modelled; unknown additions stay ignored for forward compatibility.
type observedRun struct {
	Run struct {
		ID         string     `json:"id"`
		StartedAt  time.Time  `json:"started_at"`
		FinishedAt *time.Time `json:"finished_at"`
		DurationMS int64      `json:"duration_ms"`
		Tools      int        `json:"tools"`
		ToolErrors int        `json:"tool_errors"`
		SubAgents  int        `json:"subagents"`
		Error      string     `json:"error"`
	} `json:"run"`
	Tools []observedTool `json:"tools"`
}

// observedTool is one tool invocation as reported by the run store.
type observedTool struct {
	// CallID is the same identifier the frame stream puts on tool_use.id, so
	// it is what pairs an observation with the row that recorded its
	// arguments. Name alone is ambiguous when a turn repeats a tool.
	CallID     string     `json:"call_id"`
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	IsError    bool       `json:"is_error"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	DurationMS int64      `json:"duration_ms"`
}

// settleWait bounds how long a finished turn waits for its observe.run
// response before falling back to the result frame. The read loop keeps
// running during this window because settling happens on its own goroutine.
// This only delays statistics: chat replies are delivered from result frames.
const settleWait = 500 * time.Millisecond

// maxObservationRequests bounds outstanding observation request markers.
const maxObservationRequests = 16

// pendingRun is one observe.run request that has not been settled yet.
type pendingRun struct {
	turn      TurnRecord
	runID     string
	requestID string
	done      chan struct{}
}

// beginRunObservation sends observe.run for a completed turn and schedules the
// fallback. obs.TurnFinished fires exactly once, either with the observed data
// or with the result-frame record after settleWait.
func (s *Session) beginRunObservation(rec TurnRecord, onFrame Handler) {
	rec = s.Stats().Capture(rec)
	// Chat delivery follows the result stream. Observability may settle later
	// or out of order, but must never delay or reorder user-facing replies.
	s.deliver(onFrame, rec)
	if rec.RunID == "" || !s.Stats().Capability("observe.run") {
		s.completeTurn(rec)
		return
	}
	id := fmt.Sprintf("obs-run-%d", time.Now().UnixNano())
	pending := &pendingRun{turn: rec, runID: rec.RunID, requestID: id, done: make(chan struct{})}
	s.settleWG.Add(1)
	s.obsMu.Lock()
	s.registerPendingLocked(pending)
	s.obsMu.Unlock()
	if err := s.send(map[string]any{
		"type": "control_request", "request_id": id,
		"request": map[string]any{"subtype": "observe.run", "run_id": rec.RunID},
	}); err != nil {
		s.settleRun(pending, rec)
		return
	}

	go func() {
		select {
		case <-pending.done:
			return
		case <-s.ctxDone:
			s.settleRun(pending, pending.turn)
			return
		case <-time.After(settleWait):
			// The run may still be settling in the runtime (endRun happens
			// after the terminal event); fall back to what the result frame
			// already told us.
			s.settleRun(pending, pending.turn)
		}
	}()
}

func (s *Session) deliver(onFrame Handler, rec TurnRecord) {
	if onFrame == nil {
		return
	}
	text := rec.ResultText
	if rec.IsError && text == "" {
		text = "执行出错，请稍后重试。"
	}
	onFrame(true, text)
}

// settleRun folds one observation into the session stats and notifies the
// observer. It is idempotent: only the first caller for a run wins. Both
// indexes are dropped here so a late response finds nothing and is ignored.
func (s *Session) settleRun(pending *pendingRun, rec TurnRecord) {
	s.obsMu.Lock()
	current, ok := s.pendingRuns[pending.runID]
	if !ok || current != pending {
		s.obsMu.Unlock()
		return
	}
	delete(s.pendingRuns, pending.runID)
	if s.runByRequest[pending.requestID] == pending {
		delete(s.runByRequest, pending.requestID)
	}
	delete(s.ctxPollIDs, pending.requestID)
	s.obsMu.Unlock()
	defer s.settleWG.Done()
	s.completeTurn(rec)
	close(pending.done) // Only the caller that removed the pending entry reaches here.
}

// registerPendingLocked indexes a pending observation under both its run and
// its request so either correlation path settles exactly once.
func (s *Session) registerPendingLocked(p *pendingRun) {
	s.pendingRuns[p.runID] = p
	s.runByRequest[p.requestID] = p
	s.markRequestLocked(p.requestID)
}

// markRequestLocked registers a host-issued observation request. obsMu guards
// the marker set so response routing and settlement share one lock order
// (obsMu), avoiding nested ctxMu/obsMu acquisition. maxObservationRequests
// bounds the set when a response is lost.
func (s *Session) markRequestLocked(id string) {
	s.ctxPollIDs[id] = struct{}{}
	for len(s.ctxPollIDs) > maxObservationRequests {
		for old := range s.ctxPollIDs {
			if old != id {
				delete(s.ctxPollIDs, old)
				break
			}
		}
	}
}

// completeTurn folds a settled record into stats and notifies the observer.
func (s *Session) completeTurn(rec TurnRecord) TurnRecord {
	final := s.Stats().Finish(rec)
	if s.opts.Observer != nil {
		s.opts.Observer.TurnFinished(final)
	}
	return final
}

// applyObservedResponse merges an observe.run response into the pending turn.
// The payload was decoded from the envelope's inner "response.response" body.
// Correlation uses the request ID rather than the run ID echoed by the runtime.
func (s *Session) applyObservedResponse(requestID string, body json.RawMessage) {
	s.obsMu.Lock()
	pending, ok := s.runByRequest[requestID]
	delete(s.runByRequest, requestID)
	s.obsMu.Unlock()
	if !ok {
		return
	}
	var observed observedRun
	if len(body) == 0 || json.Unmarshal(body, &observed) != nil {
		// A malformed response must not lose the turn: settle from the frame.
		s.settleRun(pending, pending.turn)
		return
	}
	s.settleRun(pending, mergeObserved(pending.turn, observed))
}

// mergeObserved fills a result-frame record with the run store's settled data.
// result.nekocode_usage remains authoritative for tokens (the observation
// carries no per-run token split).
func mergeObserved(base TurnRecord, observed observedRun) TurnRecord {
	out := base
	// The result frame's run_id names this connection's run; the observation
	// is keyed by the same run but is never allowed to rewrite the host's key.
	if out.RunID == "" && observed.Run.ID != "" {
		out.RunID = observed.Run.ID
	}
	if observed.Run.DurationMS > 0 {
		out.DurationMS = observed.Run.DurationMS
	}
	if observed.Run.FinishedAt != nil && observed.Run.FinishedAt.After(out.FinishedAt) {
		out.FinishedAt = *observed.Run.FinishedAt
	}
	if !observed.Run.StartedAt.IsZero() && (out.StartedAt.IsZero() || observed.Run.StartedAt.Before(out.StartedAt)) {
		out.StartedAt = observed.Run.StartedAt
	}
	// run.Tools is the run store's authoritative count for this turn; the
	// frame counter is only a fallback when the observation omits it.
	if observed.Run.Tools > 0 {
		out.ToolCalls = observed.Run.Tools
	}
	if observed.Run.ToolErrors > 0 {
		out.ToolErrors = observed.Run.ToolErrors
	}
	if observed.Run.SubAgents > 0 {
		out.SubAgents = observed.Run.SubAgents
	}
	if observed.Run.Error != "" && out.Error == "" {
		out.Error = observed.Run.Error
	}
	// Tool activities from the run store are authoritative for timing and
	// status, but the frame stream is the only source of argument summaries.
	// Merge them: keep the frame's rows (and their order/detail) and let the
	// observation complete each one. Replacing outright would drop the
	// arguments the user needs to tell one call from another.
	if len(observed.Tools) > 0 {
		out.Activities = mergeToolActivities(out.Activities, observed.Tools, out.StartedAt, out.FinishedAt)
	}
	return out
}

// mergeToolActivities completes frame-derived tool rows with run-store data.
// Rows come from the frame (so arguments survive); the observation supplies
// authoritative start times, durations and error status. Tools the frame never
// saw, or a frame with no tool rows at all, fall back to observation-only rows.
//
// Matching is by call id first: a turn may repeat the same tool, and pairing by
// name and position alone would attach one call's arguments to another's
// duration. The name-and-position pass only runs for entries that carry no id,
// which is what older run records look like.
func mergeToolActivities(base []Activity, tools []observedTool, fallback, fallbackEnd time.Time) []Activity {
	fromRun := observedToolActivities(tools, fallback, fallbackEnd)
	if len(base) == 0 {
		return fromRun
	}
	isToolRow := func(a Activity) bool { return a.Kind == "tool" || a.Kind == "error" }
	used := make([]bool, len(fromRun))
	out := make([]Activity, 0, len(base)+len(fromRun))

	for _, row := range base {
		if !isToolRow(row) {
			out = append(out, row)
			continue
		}
		idx := matchTool(fromRun, used, row)
		if idx >= 0 {
			used[idx] = true
			obs := fromRun[idx]
			if !obs.At.IsZero() {
				row.At = obs.At
			}
			if obs.DurationMS > 0 {
				row.DurationMS = obs.DurationMS
			}
			// The observation knows the final status; the frame row may still
			// be showing "running" when the turn settled.
			if obs.Kind == "error" {
				row.Kind = "error"
				row.IsError = true
			}
			if row.CallID == "" {
				row.CallID = obs.CallID
			}
		}
		out = append(out, row)
	}
	for i, obs := range fromRun {
		if !used[i] {
			out = append(out, obs)
		}
	}
	return out
}

// matchTool finds the run-store entry for one frame row. Call id wins when both
// sides carry one; otherwise the rows pair by name and position, which is what
// older run records look like. An id present on only one side must not strand
// the row: that would append the observation as a duplicate entry.
func matchTool(fromRun []Activity, used []bool, row Activity) int {
	if row.CallID != "" {
		for i, obs := range fromRun {
			if !used[i] && obs.CallID == row.CallID {
				return i
			}
		}
	}
	for i, obs := range fromRun {
		if used[i] || obs.Name != row.Name {
			continue
		}
		// Do not claim an entry that belongs to a different, known call.
		if obs.CallID != "" && row.CallID != "" && obs.CallID != row.CallID {
			continue
		}
		return i
	}
	return -1
}

// observedToolActivities converts run-store tools into dashboard activities.
// The run store reports started_at per tool; when it is missing (older run
// records) the turn bounds are used so the feed never renders a zero time.
func observedToolActivities(tools []observedTool, fallback time.Time, fallbackEnd time.Time) []Activity {
	out := make([]Activity, 0, len(tools))
	for _, tool := range tools {
		kind := "tool"
		isError := tool.IsError || tool.Status == "blocked"
		if isError {
			kind = "error"
		}
		at := tool.StartedAt
		if at.IsZero() {
			at = fallback
		}
		if at.IsZero() {
			at = fallbackEnd
		}
		out = append(out, Activity{At: at, Kind: kind, Name: tool.Name, CallID: tool.CallID,
			DurationMS: tool.DurationMS, IsError: isError})
	}
	return out
}

// pendingRunCount is used by tests to assert settling behavior.
func (s *Session) pendingRunCount() int {
	s.obsMu.Lock()
	defer s.obsMu.Unlock()
	return len(s.pendingRuns)
}
