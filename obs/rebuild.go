package obs

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"nekodispatch/session"
)

// runEvent is the subset of one line in a NekoCode run's events.jsonl that the
// rebuild needs. NekoCode owns that format; this decoder stays deliberately
// narrow so unrelated event additions cannot break the restore.
type runEvent struct {
	Sequence uint64          `json:"sequence"`
	Type     string          `json:"type"`
	Session  string          `json:"session_id"`
	RunID    string          `json:"run_id"`
	Time     time.Time       `json:"time"`
	Payload  json.RawMessage `json:"payload"`
}

// Recording writes can finish out of sequence. Keep only the earliest input
// and latest answer change, with an explicit terminal output taking priority.
type recordedMessages struct {
	user, assistant              string
	inputSequence, replySequence uint64
	final                        bool
}

func (m *recordedMessages) apply(ev runEvent) {
	if ev.Type == "input_accepted" {
		var input struct {
			Content string `json:"content"`
		}
		if (m.user == "" || ev.Sequence < m.inputSequence) && json.Unmarshal(ev.Payload, &input) == nil && input.Content != "" {
			m.user, m.inputSequence = input.Content, ev.Sequence
		}
		return
	}
	switch ev.Type {
	case "run_done", "run_failed", "run_aborted":
		var result struct {
			Output *string `json:"output"`
		}
		if (!m.final || ev.Sequence >= m.replySequence) && json.Unmarshal(ev.Payload, &result) == nil && result.Output != nil {
			m.assistant, m.replySequence, m.final = *result.Output, ev.Sequence, true
		}
		return
	}
	if m.final || ev.Sequence < m.replySequence {
		return
	}
	var reply string
	switch ev.Type {
	case "assistant_message":
		var message struct {
			Content string `json:"content"`
		}
		if json.Unmarshal(ev.Payload, &message) != nil {
			return
		}
		reply = message.Content
	case "tool_started", "tool_blocked":
		var tool struct {
			SubagentID string `json:"subagent_id"`
		}
		if json.Unmarshal(ev.Payload, &tool) != nil || tool.SubagentID != "" {
			return
		}
	case "assistant_reset":
	default:
		return
	}
	m.assistant, m.replySequence = reply, ev.Sequence
}

// metricsPayload mirrors the fields of metrics_updated the dashboard tracks.
type metricsPayload struct {
	TurnInput     int    `json:"turnInput"`
	TurnCached    int    `json:"turnCached"`
	TurnNew       int    `json:"turnNew"`
	TurnOutput    int    `json:"turnOutput"`
	TurnReasoning int    `json:"turnReasoning"`
	ContextTokens int    `json:"contextTokens"`
	CompactCount  int    `json:"compactCount"`
	Duration      string `json:"duration"`
}

// summaryPayload mirrors the fields of run_summary the dashboard tracks.
type summaryPayload struct {
	StepCount  int    `json:"step_count"`
	StopReason string `json:"stop_reason"`
}

// RebuildTurns reconstructs turn rows from NekoCode's recorded runs.
//
// The observability database is derived data: the authoritative record lives in
// NekoCode's run log. Deleting obs.db therefore only loses the index, and this
// restores it by replaying those run files. It is idempotent — rows are keyed by
// (chat, run) so re-running never duplicates them.
//
// baseDir is NekoCode's run root (usually ~/.nekocode/runs). sessionIDs maps a
// NekoCode session directory prefix to the chat that owns it; runs from
// sessions nobody claims are skipped, because a chat is what the dashboard
// groups by.
// runsSubdir is where a session keeps its recorded runs:
// <sessionsRoot>/<session>/runs/<run>/events.jsonl.
const runsSubdir = "runs"

// syncWatermarkKey stores the highest NekoCode run id already folded into the
// database. It turns a full replay into an incremental one: only runs above the
// watermark are parsed on subsequent starts.
const syncWatermarkKey = "sync.run_watermark"

// SyncResult reports what one synchronisation pass did.
type SyncResult struct {
	// Scanned is how many run directories were considered after the watermark.
	Scanned int
	// Restored is how many settled runs produced a row.
	Restored int
	// Full is true when the database had no watermark and everything was read.
	Full bool
}

// RebuildTurns folds NekoCode's recorded runs into the observability store.
// It is startup-only, before live sessions enqueue observations. Recovery writes
// commit synchronously and report failures; only live writes use the lossy queue.
//
// Two cases drive the design:
//
//   - The database was lost. There is no watermark, so every recorded run is
//     replayed and the index is rebuilt from scratch.
//   - Runs happened while we were not watching (another client, a restart).
//     The watermark names the last run we folded in, so only newer runs are
//     parsed.
//
// A run's numeric sequence can repeat after a restart. Only the full stored
// session/run key identifies a turn; clearing the watermark forces a full rescan.
//
// The watermark alone is not enough to decide what to skip: a run can be
// unfinished when it is first seen (a crash, or a turn still streaming) and only
// reach a terminal state later. Skipping everything at or below the watermark
// would bury it forever, because nothing ever lowers the watermark. So a run
// below the watermark is skipped only when its turn is already stored; the rest
// are re-examined, which costs a directory scan but no file read for the common
// case.
func RebuildTurns(ctx context.Context, store *Store, baseDir string, sessionIDs map[string]string) (SyncResult, error) {
	var result SyncResult
	if baseDir == "" {
		return result, nil
	}
	sessionDirs, err := os.ReadDir(baseDir)
	if os.IsNotExist(err) {
		return result, nil
	}
	if err != nil {
		return result, err
	}

	watermark, hasWatermark, err := store.MetaValue(ctx, syncWatermarkKey)
	if err != nil {
		return result, err
	}
	from := 0
	if hasWatermark {
		// The stored form is the bare number (11), while directory names carry
		// the "run_" prefix; the parser accepts either.
		from = parseRunNumber(watermark)
	}
	result.Full = !hasWatermark

	if err := store.Flush(ctx); err != nil {
		return result, err
	}

	// stored holds the turn ids already in the database, so a run below the
	// watermark is skipped only when it is genuinely there.
	stored, err := store.StoredTurnIDs(ctx)
	if err != nil {
		return result, err
	}

	// Owners may arrive keyed by a full session id. The exact map answers the
	// common case — a session directory is named after its id — while the stamp
	// map covers ids recorded under the older timestamp-batch layout.
	byChat := make(map[string]string, len(sessionIDs))
	byStamp := make(map[string]string, len(sessionIDs))
	for key, chatID := range sessionIDs {
		byChat[key] = chatID
		stamp := sessionStamp(key)
		if stamp == "" {
			continue
		}
		if existing, seen := byStamp[stamp]; seen && existing != chatID {
			// Two chats claim the same second; their runs cannot be told
			// apart, so neither is attributed.
			byStamp[stamp] = ""
			continue
		}
		byStamp[stamp] = chatID
	}

	highest := from
	for _, sd := range sessionDirs {
		if !sd.IsDir() {
			continue
		}
		sessionID := sd.Name()
		// The session directory is named after the session id, so ownership is
		// an exact lookup.
		chatID, exact := byChat[sessionID]
		if !exact && isRecorderBatch(sessionID) {
			// A recorder batch from before the layout moved: it was named after
			// the moment the process started, not after the session, so only the
			// UTC second can link it. Restricting the fallback to that name
			// shape keeps it from attributing a real session that merely
			// started in the same second as one the map knows.
			chatID = byStamp[sessionStamp(sessionID)]
		}
		if chatID == "" {
			// No chat owns it (a TUI session), or it cannot be attributed.
			continue
		}
		runsDir := filepath.Join(baseDir, sessionID, runsSubdir)
		runDirs, err := os.ReadDir(runsDir)
		if err != nil {
			continue
		}
		for _, rd := range runDirs {
			if !rd.IsDir() {
				continue
			}
			runID := rd.Name()
			num := parseRunNumber(runID)
			_, recorded := stored[sessionID+"/"+runID]
			// Below the watermark and already recorded: nothing to do. A run
			// below the watermark that is *not* recorded was unfinished last
			// time and has to be looked at again.
			if num > 0 && num <= from && recorded {
				continue
			}
			result.Scanned++
			rec, ok := readRunRecord(baseDir, sessionID, runID)
			if !ok {
				continue
			}
			if err := store.insertTurnContext(ctx, chatID, rec); err != nil {
				return result, err
			}
			result.Restored++
			if num > highest {
				highest = num
			}
		}
	}

	if highest > from {
		if _, err := store.db.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, syncWatermarkKey, strconv.Itoa(highest)); err != nil {
			return result, err
		}
	}
	return result, nil
}

// sessionStampLen is the length of the UTC second prefix that both of
// NekoCode's session id forms share: "20261017T152541-334860792" (the chat map)
// and "20261017T152541-332726342Z" (the run recorder's directory).
const sessionStampLen = len("20060102T150405")

// sessionStamp reduces a session id to the UTC second it started in, the only
// part the two forms have in common. Each side takes its own time.Now(), so the
// sub-second parts differ and the ids must never be compared whole.
func sessionStamp(sessionID string) string {
	if len(sessionID) < sessionStampLen {
		return ""
	}
	stamp := sessionID[:sessionStampLen]
	for i := 0; i < len(stamp); i++ {
		if c := stamp[i]; (c < '0' || c > '9') && c != 'T' {
			return ""
		}
	}
	return stamp
}

// isRecorderBatch reports whether a directory name is one the recorder used to
// generate: its own startup timestamp, ending in "Z" because the format keeps
// the UTC zone designator. Real session ids have the same second prefix but end
// in a bare nanosecond counter, so the suffix tells them apart.
func isRecorderBatch(name string) bool {
	return strings.HasSuffix(name, "Z")
}

// Older recordings may omit these IDs or use a separately generated batch
// directory. The session and its batch share a timestamp to the second.
func matchesRecording(sessionID, runID, eventSession, eventRun string) bool {
	if eventRun != "" && eventRun != runID {
		return false
	}
	if eventSession == "" || eventSession == sessionID {
		return true
	}
	stamp := sessionStamp(sessionID)
	return isRecorderBatch(sessionID) && stamp != "" && sessionStamp(eventSession) == stamp
}

// parseRunNumber extracts the numeric part of a run identifier, accepting
// a legacy run_1422, a current run_1422_<uuid>, or a bare stored watermark.
func parseRunNumber(name string) int {
	if seq, ok := strings.CutPrefix(name, "run_"); ok {
		name, _, _ = strings.Cut(seq, "_")
	}
	n, err := strconv.Atoi(name)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// readRunRecord folds one events.jsonl into a turn record. It reports false when
// the file is missing or never reached a terminal state — an unfinished run has
// no settled figures and would only skew the aggregate.
func readRunRecord(baseDir, sessionID, runID string) (session.TurnRecord, bool) {
	f, err := openTurnRecording(baseDir, sessionID, runID)
	if err != nil {
		return session.TurnRecord{}, false
	}
	defer f.Close()

	// run ids are unique within a session, not across sessions, so the record id
	// must carry the session too — otherwise two sessions' run_1417 collide and
	// one silently replaces the other.
	rec := session.TurnRecord{ID: sessionID + "/" + runID, RunID: runID, SessionID: sessionID}
	var messages recordedMessages
	var started, finished time.Time
	var lastMetrics *metricsPayload
	toolCalls := 0
	toolErrors := 0
	settled := false

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || !strings.ContainsRune(string(line[:min(len(line), 40)]), '{') {
			continue
		}
		var ev runEvent
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		if !matchesRecording(sessionID, runID, ev.Session, ev.RunID) {
			continue
		}
		if started.IsZero() && !ev.Time.IsZero() {
			started = ev.Time
		}
		if !ev.Time.IsZero() {
			finished = ev.Time
		}
		messages.apply(ev)
		switch ev.Type {
		case "run_started":
			var p struct {
				Model string `json:"model"`
			}
			if json.Unmarshal(ev.Payload, &p) == nil {
				rec.Model = p.Model
			}
		case "metrics_updated":
			var m metricsPayload
			if json.Unmarshal(ev.Payload, &m) == nil {
				lastMetrics = &m
			}
		case "run_summary":
			var s summaryPayload
			if json.Unmarshal(ev.Payload, &s) == nil {
				rec.StepCount = s.StepCount
				rec.StopReason = s.StopReason
			}
		case "tool_started":
			toolCalls++
			// Record the call so the dashboard can show the execution trace,
			// not just a count. The matching completion fills in the outcome.
			var t struct {
				Name   string `json:"tool_name"`
				CallID string `json:"call_id"`
				Args   string `json:"args"`
			}
			_ = json.Unmarshal(ev.Payload, &t)
			rec.Activities = append(rec.Activities, session.Activity{
				At:     ev.Time,
				Kind:   "tool",
				Name:   t.Name,
				Detail: t.Args,
				CallID: t.CallID,
			})
		case "tool_completed":
			// The recorder writes args/input/output but no outcome fields, so
			// is_error and duration_ms are usually absent; the duration is then
			// derived from the two event timestamps, and success is assumed
			// because nothing indicates otherwise.
			var t struct {
				CallID     string `json:"call_id"`
				IsError    bool   `json:"is_error"`
				DurationMS int64  `json:"duration_ms"`
			}
			_ = json.Unmarshal(ev.Payload, &t)
			if t.IsError {
				toolErrors++
			}
			// Close the matching start row in place, so the trace reads in call
			// order with each call's outcome attached to it.
			for i := len(rec.Activities) - 1; i >= 0; i-- {
				a := &rec.Activities[i]
				if a.Kind != "tool" || a.CallID != t.CallID {
					continue
				}
				a.IsError = t.IsError
				if t.DurationMS > 0 {
					a.DurationMS = t.DurationMS
				} else if !a.At.IsZero() && !ev.Time.IsZero() {
					// A sub-millisecond call rounds to 0 and shows as "0ms": the
					// field is always present now, so zero reads as fast rather
					// than missing.
					a.DurationMS = ev.Time.Sub(a.At).Milliseconds()
				}
				break
			}
		case "run_done":
			settled = true
		case "run_aborted", "run_failed":
			if ev.Type == "run_aborted" {
				rec.StopReason = "cancelled"
			}
			settled = true
			rec.IsError = true
			if ev.Type == "run_failed" {
				var p struct {
					Error string `json:"error"`
				}
				_ = json.Unmarshal(ev.Payload, &p)
				rec.Error = p.Error
			}
		}
	}
	if !settled || started.IsZero() {
		return session.TurnRecord{}, false
	}

	rec.UserInput, rec.AssistantReply = messages.user, messages.assistant
	rec.StartedAt = started
	rec.FinishedAt = finished
	rec.DurationMS = finished.Sub(started).Milliseconds()
	if rec.DurationMS < 0 {
		rec.DurationMS = 0
	}
	rec.ToolCalls = toolCalls
	rec.ToolErrors = toolErrors
	if lastMetrics != nil {
		rec.Usage = session.Usage{
			TurnInput:     lastMetrics.TurnInput,
			TurnCached:    lastMetrics.TurnCached,
			TurnNew:       lastMetrics.TurnNew,
			TurnOutput:    lastMetrics.TurnOutput,
			TurnReasoning: lastMetrics.TurnReasoning,
			ContextTokens: lastMetrics.ContextTokens,
		}
	}
	if rec.StopReason == "" {
		if rec.IsError {
			rec.StopReason = "error"
		} else {
			rec.StopReason = "success"
		}
	}
	return rec, true
}
