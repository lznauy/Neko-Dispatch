package session

import (
	"fmt"
	"sync"
	"time"
)

// State is the observable lifecycle state of one headless subprocess.
type State string

const (
	StateStarting State = "starting"
	StateIdle     State = "idle"
	StateRunning  State = "running"
	StateWaiting  State = "waiting"
	StateDead     State = "dead"
)

// Usage mirrors result.usage (the runtime Metrics snapshot).
//
// Only Turn* fields describe one finished turn, so they are the only values
// safe to sum across turns. ContextTokens is a point-in-time snapshot and must
// never be accumulated.
type Usage struct {
	TurnTotal         int  `json:"turnTotal"`
	TurnInput         int  `json:"turnInput"`
	TurnCached        int  `json:"turnCached"`
	TurnNew           int  `json:"turnNew"`
	TurnOutput        int  `json:"turnOutput"`
	TurnReasoning     int  `json:"turnReasoning"`
	TurnCacheReported bool `json:"turnCacheReported"`
	ContextTokens     int  `json:"contextTokens"`
}

// ContextSegment is one part of the active context window. Segment percentages
// are percentages of the whole budget (free space included) so the stacked bar
// and the budget ring always agree.
type ContextSegment struct {
	Key     string  `json:"key"`
	Label   string  `json:"label"`
	Tokens  int     `json:"tokens"`
	Tone    string  `json:"tone"`
	Percent float64 `json:"percent"`
}

// ContextSnapshot is the payload of context.snapshot / context_updated.
type ContextSnapshot struct {
	Budget              int              `json:"budget"`
	Used                int              `json:"used"`
	Free                int              `json:"free"`
	PercentUsed         float64          `json:"percentUsed"`
	SystemPrompt        int              `json:"systemPrompt"`
	ToolDefTokens       int              `json:"toolDefTokens"`
	TodoText            int              `json:"todoText"`
	SkillList           int              `json:"skillList"`
	MessageTokens       int              `json:"messageTokens"`
	ToolDefCount        int              `json:"toolDefCount"`
	MessageCount        int              `json:"messageCount"`
	UserMessages        int              `json:"userMessages"`
	AssistantMsgs       int              `json:"assistantMsgs"`
	ToolResults         int              `json:"toolResults"`
	Archived            int              `json:"archived"`
	CompactCount        int              `json:"compactCount"`
	CompactionThreshold int              `json:"compactionThreshold"`
	TrimCount           int              `json:"trimCount"`
	CacheHitTokens      int              `json:"cacheHitTokens"`
	CacheMissTokens     int              `json:"cacheMissTokens"`
	CacheHitRatio       float64          `json:"cacheHitRatio"`
	SubCount            int              `json:"subCount"`
	SubTokens           int              `json:"subTokens"`
	SubCacheHit         int              `json:"subCacheHit"`
	SubCacheMiss        int              `json:"subCacheMiss"`
	Segments            []ContextSegment `json:"segments"`
}

// Activity is one observable step inside a turn. Only structured summaries
// are recorded: never prompts, tool arguments or model output.
type Activity struct {
	InProgress bool      `json:"inProgress,omitempty"` // set only on a live copy of an open tool call
	At         time.Time `json:"at"`
	Kind       string    `json:"kind"` // tool / thinking / phase / error / notice
	Name       string    `json:"name,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	// CallID links this row to the run store's tool entry so a repeated tool
	// name cannot swap arguments between rows when observations merge in.
	CallID string `json:"callId,omitempty"`
	// DurationMS is always present: a tool that returns within a millisecond is
	// fast, not unmeasured, and omitting the zero would make the two
	// indistinguishable on the dashboard.
	DurationMS int64 `json:"durationMs"`
	IsError    bool  `json:"isError,omitempty"`
}

// TurnRecord is one user turn: Send(uuid) until the matching result frame.
type TurnRecord struct {
	// captured marks a result-frame snapshot; asynchronous settlement must not
	// read or reset whichever turn is active by then.
	captured   bool
	ID         string     `json:"id"`
	RunID      string     `json:"run_id,omitempty"`
	SessionID  string     `json:"sessionId,omitempty"`
	UserUUID   string     `json:"userUuid"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt time.Time  `json:"finishedAt"`
	DurationMS int64      `json:"durationMs"`
	StepCount  int        `json:"stepCount"`
	StopReason string     `json:"stopReason"`
	IsError    bool       `json:"isError"`
	Error      string     `json:"error,omitempty"`
	ToolCalls  int        `json:"toolCalls"`
	ToolErrors int        `json:"toolErrors"`
	SubAgents  int        `json:"subAgents"`
	Model      string     `json:"model,omitempty"`
	Usage      Usage      `json:"usage"`
	Activities []Activity `json:"activities,omitempty"`
	// ResultText is the final user-facing text. It is never persisted or sent
	// to the dashboard; it only carries the result frame to the delivery
	// callback in result-frame order, independently of observation settlement.
	ResultText  string             `json:"-"`
	Attachments []StoredAttachment `json:"-"`
	// UserInput and AssistantReply carry one turn's conversation for the
	// dashboard detail view. They are set from the recorded event stream when a
	// turn is rebuilt, and from the live frame path for in-flight turns.
	UserInput      string `json:"userInput,omitempty"`
	AssistantReply string `json:"assistantReply,omitempty"`
}

// TokenTotals are monotonic sums derived from per-turn usage.
type TokenTotals struct {
	Input     int `json:"input"`
	Cached    int `json:"cached"`
	New       int `json:"new"`
	Output    int `json:"output"`
	Reasoning int `json:"reasoning"`
	Total     int `json:"total"`
}

// TurnLive is the in-flight turn projection used by the live dashboard.
type TurnLive struct {
	Interruptible bool       `json:"interruptible,omitempty"`
	Activities    []Activity `json:"activities,omitempty"`
	UserUUID      string     `json:"userUuid"`
	RunID         string     `json:"run_id,omitempty"`
	StartedAt     time.Time  `json:"startedAt"`
	Phase         string     `json:"phase"`
	ToolCalls     int        `json:"toolCalls"`
	ToolErrors    int        `json:"toolErrors"`
}

// Snapshot summarizes one session. It never contains user content.
type Snapshot struct {
	SnapshotState   SnapshotFileState `json:"snapshotState,omitempty"` // set by the dashboard when checking the session root
	ChatID          string            `json:"chatId"`
	SessionID       string            `json:"sessionId"`
	Pid             int               `json:"pid"`
	State           State             `json:"state"`
	Model           string            `json:"model"`
	ReasoningEffort string            `json:"reasoningEffort,omitempty"`
	CWD             string            `json:"cwd"`
	Version         string            `json:"nekocodeVersion,omitempty"`
	StartedAt       time.Time         `json:"startedAt"`
	LastActivity    time.Time         `json:"lastActivityAt"`
	Restarts        int               `json:"restarts"`
	Turns           int               `json:"turns"`
	FailedTurns     int               `json:"failedTurns"`
	Tokens          TokenTotals       `json:"tokens"`
	Context         *ContextSnapshot  `json:"context,omitempty"`
	Current         *TurnLive         `json:"current,omitempty"`
	Last            *TurnRecord       `json:"last,omitempty"`
	ExitError       string            `json:"exitError,omitempty"`
}

const maxActivities = 64

// Stats is the concurrency-safe observation state of one Session. Sending,
// frame processing and settlement update it; dashboard readers take copies.
type Stats struct {
	mu sync.RWMutex

	state           State
	startedAt       time.Time
	lastActivity    time.Time
	restarts        int
	resumed         bool
	sessionID       string
	model           string
	reasoningEffort string
	cwd             string
	version         string
	pid             int
	methods         []string
	exitError       string

	turns       int
	failedTurns int
	totals      TokenTotals

	context         *ContextSnapshot
	current         *TurnLive
	queued          []TurnLive
	last            *TurnRecord
	actLog          []Activity
	activityChanged chan struct{}

	toolStarted    map[string]time.Time
	toolNames      map[string]string
	toolActivity   map[string]int // call id -> index in actLog
	reasoningChars int
}

// NewStats returns a Stats in the starting state.
func NewStats() *Stats {
	return &Stats{
		state:        StateStarting,
		toolStarted:  make(map[string]time.Time),
		toolNames:    make(map[string]string),
		toolActivity: make(map[string]int),
	}
}

// Start marks the subprocess as launched.
func (s *Stats) Start(pid int, resumed bool, restarts int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.startedAt, s.lastActivity = now, now
	s.pid, s.resumed, s.restarts = pid, resumed, restarts
	s.state = StateStarting
	s.exitError = ""
	s.toolStarted = make(map[string]time.Time)
	s.toolNames = make(map[string]string)
}

// State returns the current lifecycle state.
func (s *Stats) State() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state
}

// RoutingState reads the binding and its lifecycle together. A fresh running
// turn can announce a session before the first snapshot has been written.
func (s *Stats) RoutingState() (state State, id string, established bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state, s.sessionID, s.resumed || (s.last != nil && s.last.SessionID == s.sessionID)
}

// LastActivity returns the time of the most recent observable activity.
func (s *Stats) LastActivity() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastActivity
}

// StartedAt returns when the subprocess was launched (zero before Start).
func (s *Stats) StartedAt() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.startedAt
}

// SetSession records the bound session id and the init frame metadata.
func (s *Stats) SetSession(id string, init map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != "" {
		s.sessionID = id
	}
	s.lastActivity = time.Now()
	if init != nil {
		if v, ok := init["model"].(string); ok && v != "" {
			s.model = v
		}
		if v, ok := init["reasoning_effort"].(string); ok {
			s.reasoningEffort = v
		}
		if v, ok := init["cwd"].(string); ok && v != "" {
			s.cwd = v
		}
		if v, ok := init["version"].(string); ok {
			s.version = v
		}
		if raw, ok := init["methods"].([]any); ok {
			methods := make([]string, 0, len(raw))
			for _, item := range raw {
				if value, ok := item.(string); ok {
					methods = append(methods, value)
				}
			}
			s.methods = methods
		}
	}
	if s.state == StateStarting {
		s.state = StateIdle
	}
}

// BoundSession records the acknowledged binding before a user turn is submitted.
func (s *Stats) BoundSession(id string, resumed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessionID, s.resumed = id, resumed
	s.state = StateIdle
	s.lastActivity = time.Now()
}

// Method reports whether the subprocess advertised a callable control method.
func (s *Stats) Method(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.methods {
		if m == name {
			return true
		}
	}
	return false
}

// Methods returns the callable control methods advertised by the subprocess.
func (s *Stats) Methods() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.methods...)
}

// CurrentPhase returns the phase of the turn in flight, including status
// phases such as "Thinking" that never reach the activity feed.
func (s *Stats) CurrentPhase() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.current == nil {
		return ""
	}
	return s.current.Phase
}

// Model returns the model reported by the subprocess init frame.
func (s *Stats) Model() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.model
}

// ReasoningEffort returns the effective reasoning effort reported by the subprocess.
func (s *Stats) ReasoningEffort() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.reasoningEffort
}

// Send marks the start of a turn.
func (s *Stats) Send(uuid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	turn := TurnLive{UserUUID: uuid, StartedAt: now, Phase: "queued"}
	if s.current != nil {
		s.queued = append(s.queued, turn)
		s.lastActivity = now
		return
	}
	s.state = StateRunning
	s.lastActivity = now
	s.current = &turn
	s.resetTurnLocked()
}

func (s *Stats) resetTurnLocked() {
	s.notifyActivityLocked()
	s.actLog = s.actLog[:0]
	s.toolStarted = make(map[string]time.Time)
	s.toolNames = make(map[string]string)
	// Indices refer to this turn's actLog; a leftover entry would let a late
	// tool_result rewrite a row belonging to the new turn.
	s.toolActivity = make(map[string]int)
	s.reasoningChars = 0
}

// Reject removes only the input named by a non-fatal protocol error. Rejected
// inputs never produce result frames, and must not occupy the active slot or
// shift the FIFO projection of subsequently accepted turns.
func (s *Stats) Reject(uuid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current != nil && s.current.UserUUID == uuid {
		s.advanceTurnLocked()
		s.lastActivity = time.Now()
		return true
	}
	for i, turn := range s.queued {
		if turn.UserUUID == uuid {
			s.queued = append(s.queued[:i], s.queued[i+1:]...)
			s.lastActivity = time.Now()
			return true
		}
	}
	return false
}

func (s *Stats) advanceTurnLocked() {
	s.current = nil
	s.resetTurnLocked()
	if s.state == StateDead {
		return
	}
	s.state = StateIdle
	if len(s.queued) > 0 {
		next := s.queued[0]
		s.queued = s.queued[1:]
		s.current = &next
		s.state = StateRunning
	}
}

// Started records the run id once system/init is observed.
func (s *Stats) Started(runID, model, phase string) {
	s.startRun(runID, model, phase, false, false)
}

func (s *Stats) startRun(runID, model, phase string, coordinator, interruptible bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if coordinator {
		// Headless can start a task review ahead of a submitted user message.
		// Return the waiting input to the head of the FIFO until the review settles.
		if s.current != nil {
			s.queued = append([]TurnLive{*s.current}, s.queued...)
		}
		s.current = &TurnLive{UserUUID: runID, StartedAt: time.Now()}
		s.resetTurnLocked()
	}
	if s.current == nil {
		return
	}
	s.notifyActivityLocked()
	if runID != "" {
		s.current.RunID = runID
		s.current.Interruptible = interruptible && !coordinator
	}
	if model != "" {
		s.model = model
	}
	if phase != "" {
		s.current.Phase = phase
	}
	s.state = StateRunning
	s.lastActivity = time.Now()
}

// recordLocked appends one activity, evicting the oldest when the ring is
// full, and returns the index the activity ended up at.
func (s *Stats) recordLocked(a Activity) int {
	s.notifyActivityLocked()
	if len(s.actLog) >= maxActivities {
		copy(s.actLog, s.actLog[1:])
		s.actLog = s.actLog[:maxActivities-1]
		// Every stored index shifts down by one with the eviction.
		for id, idx := range s.toolActivity {
			if idx == 0 {
				delete(s.toolActivity, id)
				continue
			}
			s.toolActivity[id] = idx - 1
		}
	}
	s.actLog = append(s.actLog, a)
	return len(s.actLog) - 1
}

// ToolStarted records the opening side of a tool_use block. detail carries a
// short argument summary (e.g. "read startLine=1,path=/x") so the feed shows
// what the tool is doing instead of only its name.
func (s *Stats) ToolStarted(id, name, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if id != "" {
		s.toolStarted[id] = now
		s.toolNames[id] = name
	}
	if s.current != nil {
		s.current.ToolCalls++
	}
	s.lastActivity = now
	idx := s.recordLocked(Activity{At: now, Kind: "tool", Name: name, Detail: detail, CallID: id})
	if id != "" {
		s.toolActivity[id] = idx
	}
}

// ToolFinished records the tool_result and its elapsed time. It completes the
// activity opened by ToolStarted instead of appending a second row, so each
// call appears once with both its arguments and its duration.
func (s *Stats) ToolFinished(id string, isError bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, known := s.toolNames[id]; !known {
		// A tool_result for an id this turn never opened: a stale frame from a
		// replaced process, or one that arrived after the turn was reset.
		// Counting or recording it would corrupt the new turn.
		return
	}
	now := time.Now()
	name := s.toolNames[id]
	var dur int64
	if started, ok := s.toolStarted[id]; ok {
		dur = now.Sub(started).Milliseconds()
		delete(s.toolStarted, id)
	}
	if isError && s.current != nil {
		s.current.ToolErrors++
	}
	s.lastActivity = now
	kind := "tool"
	if isError {
		kind = "error"
	}
	if idx, ok := s.toolActivity[id]; ok && idx < len(s.actLog) {
		delete(s.toolActivity, id)
		s.actLog[idx].Kind = kind
		s.actLog[idx].DurationMS = dur
		s.actLog[idx].IsError = isError
		s.notifyActivityLocked()
		return
	}
	// The opening row was evicted from the ring: record the completion alone so
	// the call is not lost from the feed.
	s.recordLocked(Activity{At: now, Kind: kind, Name: name, DurationMS: dur, IsError: isError})
}

// Phase records a phase_changed event.
//
// Phases are status, not work: the agent emits at least one per step
// ("Thinking", "Reasoning", "Waiting", "Ready", "done", a subagent profile
// name), and "Running <tool>" merely announces a tool call that already reaches
// the feed as a row with its arguments, exact duration and outcome. Recording
// them would either bury the real work or duplicate it with a misleading span
// (the phase lasts until the next signal, which includes model latency). The
// current phase stays visible in the session header.
func (s *Stats) Phase(phase string) {
	if phase == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current != nil && s.current.Phase != phase {
		s.notifyActivityLocked()
		s.current.Phase = phase
	}
	s.lastActivity = time.Now()
}

// Reasoning accumulates reasoning deltas and emits one activity per burst.
// Only the character count is kept so the feed can show progress without
// retaining model output.
//
// The headless stream carries no reasoning deltas, so nothing calls this today;
// it stays for hosts that do receive them. The "thinking" row it produces is a
// real content signal, unlike the "Thinking" status phase the agent emits once
// per step.
func (s *Stats) Reasoning(delta string) {
	if len(delta) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.reasoningChars += len(delta)
	s.lastActivity = now
	last := len(s.actLog) - 1
	if last >= 0 && s.actLog[last].Kind == "thinking" {
		s.notifyActivityLocked()
		s.actLog[last].Detail = formatChars(s.reasoningChars)
		s.actLog[last].DurationMS = now.Sub(s.actLog[last].At).Milliseconds()
		return
	}
	s.reasoningChars = len(delta)
	s.recordLocked(Activity{At: now, Kind: "thinking", Detail: formatChars(s.reasoningChars)})
}

// Notice records a non-tool event worth showing (session switch, fatal error).
func (s *Stats) Notice(kind, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.lastActivity = now
	s.recordLocked(Activity{At: now, Kind: kind, Detail: detail})
}

// ContextUpdated replaces the live context composition and derives segment
// percentages so the UI does not have to guess.
func (s *Stats) ContextUpdated(ctx ContextSnapshot) {
	if ctx.Budget > 0 {
		for i := range ctx.Segments {
			ctx.Segments[i].Percent = float64(ctx.Segments[i].Tokens) * 100 / float64(ctx.Budget)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.context = ptr(cloneContext(ctx))
}

// Context returns a copy of the last known composition.
func (s *Stats) Context() *ContextSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneContextPtr(s.context)
}

// Capture freezes the result frame's live data before another init can replace
// it. Observation replies can arrive later, even after the next turn starts.
func (s *Stats) Capture(rec TurnRecord) TurnRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.captureLocked(rec)
}

func (s *Stats) captureLocked(rec TurnRecord) TurnRecord {
	if rec.captured {
		return rec
	}
	rec.captured = true
	now := time.Now()
	if s.current != nil {
		if rec.UserUUID == "" {
			rec.UserUUID = s.current.UserUUID
		}
		if rec.ID == "" {
			rec.ID = s.current.UserUUID
		}
		if rec.RunID == "" {
			rec.RunID = s.current.RunID
		}
		if rec.StartedAt.IsZero() {
			rec.StartedAt = s.current.StartedAt
		}
		// Bind the turn to the conversation it belongs to; without it the
		// stored row cannot be traced back to a session.
		if rec.SessionID == "" {
			rec.SessionID = s.sessionID
		}
		// One conversation, one id. The rebuild path derives turn ids from the
		// recorded events as "<session>/<run>", so the live path must match:
		// otherwise the same turn is stored twice under two ids (a message uuid
		// and the run path) and every sync re-inserts the recorded copy.
		if rec.SessionID != "" && rec.RunID != "" {
			rec.ID = rec.SessionID + "/" + rec.RunID
		}
		// Keep an already-settled count (e.g. from observe.run) unless the
		// live turn has real tool activity to contribute.
		if s.current.ToolCalls > 0 && rec.ToolCalls == 0 {
			rec.ToolCalls = s.current.ToolCalls
		}
		if s.current.ToolErrors > 0 && rec.ToolErrors == 0 {
			rec.ToolErrors = s.current.ToolErrors
		}
		if s.model != "" {
			rec.Model = s.model
		}
	}
	if rec.FinishedAt.IsZero() {
		rec.FinishedAt = now
	}
	if rec.DurationMS == 0 && !rec.StartedAt.IsZero() {
		rec.DurationMS = rec.FinishedAt.Sub(rec.StartedAt).Milliseconds()
	}
	// A settled record may already carry observed tool activity; the live log
	// only fills the gap when the observation had none.
	if len(rec.Activities) == 0 {
		rec.Activities = append([]Activity(nil), s.actLog...)
	}
	s.advanceTurnLocked()
	s.lastActivity = now
	return rec
}

// Finish folds one frozen result (possibly enriched by observe.run) into the
// totals. It never changes a newer turn's state or revives an exited process.
func (s *Stats) Finish(rec TurnRecord) TurnRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec = s.captureLocked(rec)

	s.notifyActivityLocked()
	s.turns++
	if rec.IsError {
		s.failedTurns++
	}
	s.totals.Input += rec.Usage.TurnInput
	s.totals.Cached += rec.Usage.TurnCached
	s.totals.New += rec.Usage.TurnNew
	s.totals.Output += rec.Usage.TurnOutput
	s.totals.Reasoning += rec.Usage.TurnReasoning
	s.totals.Total = s.totals.Input + s.totals.Output
	if rec.Usage.ContextTokens > 0 && s.context != nil && s.context.Used == 0 {
		s.context.Used = rec.Usage.ContextTokens
	}

	if s.last == nil || !rec.FinishedAt.Before(s.last.FinishedAt) {
		s.last = &rec
	}
	return rec
}

// Died marks the subprocess as gone.
func (s *Stats) Died(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notifyActivityLocked()
	s.state = StateDead
	if err != nil {
		s.exitError = err.Error()
	}
	s.current = nil
	s.queued = nil
	s.lastActivity = time.Now()
}

// Snapshot builds the immutable projection consumed by the dashboard.
func (s *Stats) Snapshot(chatID string) Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := Snapshot{
		ChatID: chatID, SessionID: s.sessionID, Pid: s.pid, State: s.state,
		Model: s.model, ReasoningEffort: s.reasoningEffort, CWD: s.cwd, Version: s.version, StartedAt: s.startedAt,
		LastActivity: s.lastActivity, Restarts: s.restarts,
		Turns: s.turns, FailedTurns: s.failedTurns, Tokens: s.totals,
		Context: cloneContextPtr(s.context), ExitError: s.exitError,
	}
	if s.current != nil {
		c := *s.current
		c.Activities = append([]Activity(nil), s.actLog...)
		for _, index := range s.toolActivity {
			c.Activities[index].InProgress = true
		}
		out.Current = &c
	}
	if s.last != nil {
		l := *s.last
		l.Activities = append([]Activity(nil), s.last.Activities...)
		out.Last = &l
	}
	return out
}

// WatchActivity returns a one-shot broadcast for turn or trace changes.
// Subscribe before taking a snapshot so a concurrent update cannot be missed.
func (s *Stats) WatchActivity() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activityChanged == nil {
		s.activityChanged = make(chan struct{})
	}
	return s.activityChanged
}

func (s *Stats) notifyActivityLocked() {
	if s.activityChanged != nil {
		close(s.activityChanged)
		s.activityChanged = nil
	}
}

// Activities returns a copy of the current turn's recent activity.
func (s *Stats) Activities() []Activity {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Activity(nil), s.actLog...)
}

func cloneContext(c ContextSnapshot) ContextSnapshot {
	if c.Segments != nil {
		c.Segments = append([]ContextSegment(nil), c.Segments...)
	}
	return c
}

func cloneContextPtr(c *ContextSnapshot) *ContextSnapshot {
	if c == nil {
		return nil
	}
	v := cloneContext(*c)
	return &v
}

func ptr[T any](v T) *T { return &v }

func formatChars(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d 字符", n)
	case n < 1_000_000:
		return fmt.Sprintf("%.1fk 字符", float64(n)/1000)
	default:
		return fmt.Sprintf("%.1fM 字符", float64(n)/1_000_000)
	}
}
