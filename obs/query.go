package obs

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"sort"
	"strings"
	"time"

	"nekodispatch/cards"
	"nekodispatch/session"
)

// TurnView is one persisted turn as returned by the API.
type TurnView struct {
	FailureHandled bool          `json:"failureHandled,omitempty"`
	ID             string        `json:"id"`
	ChatID         string        `json:"chatId"`
	SessionID      string        `json:"sessionId,omitempty"`
	RunID          string        `json:"runId,omitempty"`
	Model          string        `json:"model,omitempty"`
	StartedAt      time.Time     `json:"startedAt"`
	FinishedAt     time.Time     `json:"finishedAt"`
	DurationMS     int64         `json:"durationMs"`
	StepCount      int           `json:"stepCount"`
	StopReason     string        `json:"stopReason"`
	IsError        bool          `json:"isError"`
	Error          string        `json:"error,omitempty"`
	ToolCalls      int           `json:"toolCalls"`
	ToolErrors     int           `json:"toolErrors"`
	Usage          session.Usage `json:"usage"`
	// Always present, so a client can render "no activity" without
	// distinguishing a missing field from an empty list.
	Activities []session.Activity `json:"activities"`
}

// Overview is the dashboard landing payload.
type Overview struct {
	PendingFailedTurns int                   `json:"pendingFailedTurns"`
	From               time.Time             `json:"from"`
	To                 time.Time             `json:"to"`
	GeneratedAt        time.Time             `json:"generatedAt"`
	ActiveTurns        int                   `json:"activeTurns"`
	LiveSessions       int                   `json:"liveSessions"`
	Turns              int                   `json:"turns"`
	FailedTurns        int                   `json:"failedTurns"`
	Tokens             TokenBucket           `json:"tokens"`
	CacheHitRate       float64               `json:"cacheHitRate"`
	P50MS              int64                 `json:"p50Ms"`
	P95MS              int64                 `json:"p95Ms"`
	AvgMS              int64                 `json:"avgMs"`
	ModelCounts        map[string]int        `json:"modelCounts"`
	Buckets            []Bucket              `json:"buckets"`
	PreviousUsage      *UsageRecord          `json:"previousUsage,omitempty"`
	StopReasons        map[string]int        `json:"stopReasons"`
	Tasks              []TaskUsage           `json:"tasks"`
	Slowest            *OverviewTurn         `json:"slowest,omitempty"`
	ToolCalls          int                   `json:"toolCalls"`
	ToolErrors         int                   `json:"toolErrors"`
	PendingTasks       []cards.PendingTask   `json:"pendingTasks,omitempty"`
	FailedDeliveries   []cards.DeliveryIssue `json:"failedDeliveries,omitempty"`
	byRoute            map[string]TaskUsage
}

// TaskUsage combines all conversation routes belonging to the same task.
type TaskUsage struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Turns  int    `json:"turns"`
	Tokens int    `json:"tokens"`
}

// OverviewTurn links a duration back to the recorded execution.
type OverviewTurn struct {
	ID         string `json:"id"`
	Route      string `json:"route"`
	DurationMS int64  `json:"durationMs"`
}

// UsageRecord is a lightweight link to a finished turn with reported tokens.
type UsageRecord struct {
	ID         string    `json:"id"`
	FinishedAt time.Time `json:"finishedAt"`
	Input      int       `json:"input"`
	Output     int       `json:"output"`
}

// TokenBucket are summed token counts over the queried range.
type TokenBucket struct {
	Input     int `json:"input"`
	Cached    int `json:"cached"`
	New       int `json:"new"`
	Output    int `json:"output"`
	Reasoning int `json:"reasoning"`
	Total     int `json:"total"`
}

// Bucket is one time-slice of turn activity for the timeline chart.
type Bucket struct {
	Start  time.Time `json:"start"`
	Turns  int       `json:"turns"`
	Failed int       `json:"failed"`
	Input  int       `json:"input"`
	Cached int       `json:"cached"`
	New    int       `json:"new"`
	Output int       `json:"output"`
}

// Sessions returns every persisted session row, newest activity first.
func (s *Store) Sessions(ctx context.Context) ([]SessionRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT chat_id, session_id, created_at, last_seen, turns, failed,
		tokens_in, tokens_out, model FROM sessions ORDER BY last_seen DESC, chat_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionRow{}
	for rows.Next() {
		var r SessionRow
		var created, seen int64
		if err := rows.Scan(&r.ChatID, &r.SessionID, &created, &seen, &r.Turns, &r.Failed,
			&r.TokensIn, &r.TokensOut, &r.Model); err != nil {
			return nil, err
		}
		r.CreatedAt = time.UnixMilli(created)
		r.LastSeen = time.UnixMilli(seen)
		out = append(out, r)
	}
	return out, rows.Err()
}

// SessionRow is the persisted per-chat aggregate.
type SessionRow struct {
	Card          *cards.Card               `json:"card,omitempty"`
	SnapshotState session.SnapshotFileState `json:"snapshotState,omitempty"`
	ChatID        string                    `json:"chatId"`
	SessionID     string                    `json:"sessionId,omitempty"`
	Model         string                    `json:"model,omitempty"`
	CreatedAt     time.Time                 `json:"createdAt"`
	LastSeen      time.Time                 `json:"lastSeen"`
	Turns         int                       `json:"turns"`
	Failed        int                       `json:"failed"`
	TokensIn      int                       `json:"tokensIn"`
	TokensOut     int                       `json:"tokensOut"`
}

// TurnQuery filters persisted turns.
type TurnQuery struct {
	PendingFailures bool
	FailedOnly      bool
	ChatID          string
	From            time.Time
	To              time.Time
	Limit           int
	Offset          int
}

// Turns returns turns matching the query, newest first.
func (s *Store) Turns(ctx context.Context, q TurnQuery) ([]TurnView, int, error) {
	where, args := q.where()
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM turns`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := q.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	args = append(args, limit, max(q.Offset, 0))
	rows, err := s.db.QueryContext(ctx, selectTurn+where+` ORDER BY finished_at DESC, id DESC LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []TurnView{}
	for rows.Next() {
		v, err := scanTurn(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, v)
	}
	return out, total, rows.Err()
}

// scanTurn decodes one turns row. It accepts anything with Scan, so the same
// code serves a multi-row query and the single-row lookup by id.
func scanTurn(row interface{ Scan(...any) error }) (TurnView, error) {
	var v TurnView
	var started, finished int64
	var isError int
	var acts string
	if err := row.Scan(&v.ID, &v.ChatID, &v.SessionID, &v.RunID, &v.Model, &started, &finished,
		&v.DurationMS, &v.StepCount, &v.StopReason, &isError, &v.Error,
		&v.ToolCalls, &v.ToolErrors, &v.Usage.TurnInput, &v.Usage.TurnCached,
		&v.Usage.TurnNew, &v.Usage.TurnOutput, &v.Usage.TurnReasoning,
		&v.Usage.ContextTokens, &acts, &v.FailureHandled); err != nil {
		return TurnView{}, err
	}
	v.StartedAt = time.UnixMilli(started)
	v.FinishedAt = time.UnixMilli(finished)
	v.IsError = isError != 0
	v.Usage.TurnTotal = v.Usage.TurnInput + v.Usage.TurnOutput
	v.Usage.TurnCacheReported = v.Usage.TurnCached+v.Usage.TurnNew > 0
	_ = json.Unmarshal([]byte(acts), &v.Activities)
	return v, nil
}

const selectTurn = `SELECT turn_id, chat_id, session_id, run_id, model, started_at, finished_at,
 duration_ms, step_count, stop_reason, is_error, error, tool_calls, tool_errors,
 in_tokens, cached, new_tokens, out_tokens, reasoning, ctx_tokens, activities, failure_handled FROM turns`

// Turn fetches one turn by its id. It reports false when no such turn exists.
func (s *Store) Turn(ctx context.Context, id string) (TurnView, bool, error) {
	row := s.db.QueryRowContext(ctx, selectTurn+` WHERE turn_id = ?`, id)
	v, err := scanTurn(row)
	if err == sql.ErrNoRows {
		return TurnView{}, false, nil
	}
	if err != nil {
		return TurnView{}, false, err
	}
	return v, true, nil
}

func (q TurnQuery) where() (string, []any) {
	var conditions []string
	var args []any
	if q.ChatID != "" {
		conditions = append(conditions, "chat_id = ?")
		args = append(args, q.ChatID)
	}
	if !q.From.IsZero() {
		conditions = append(conditions, "finished_at >= ?")
		args = append(args, q.From.UnixMilli())
	}
	if !q.To.IsZero() {
		conditions = append(conditions, "finished_at <= ?")
		args = append(args, q.To.UnixMilli())
	}
	if q.PendingFailures {
		conditions = append(conditions, "failure_handled = 0")
	}
	if q.FailedOnly || q.PendingFailures {
		conditions = append(conditions, "is_error != 0")
	}
	if len(conditions) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conditions, " AND "), args
}

// Overview aggregates completed turns in [from, to) into metrics and time buckets.
func (s *Store) Overview(ctx context.Context, from, to time.Time, buckets int) (Overview, error) {
	if buckets <= 0 {
		buckets = 24
	}
	out := Overview{
		From: from, To: to, byRoute: make(map[string]TaskUsage),
		GeneratedAt: time.Now(),
		ModelCounts: map[string]int{},
		StopReasons: map[string]int{},
		Buckets:     make([]Bucket, buckets),
	}
	span := to.Sub(from)
	if span <= 0 {
		span = time.Hour
	}
	width := span / time.Duration(buckets)
	if width <= 0 {
		width = time.Minute
	}
	for i := range out.Buckets {
		out.Buckets[i].Start = from.Add(time.Duration(i) * width)
	}

	rows, err := s.db.QueryContext(ctx, `SELECT turn_id, chat_id, model, finished_at, duration_ms, stop_reason,
		is_error, failure_handled, in_tokens, cached, new_tokens, out_tokens, reasoning, tool_calls, tool_errors
		FROM turns WHERE finished_at >= ? AND finished_at < ? ORDER BY finished_at, id`,
		from.UnixMilli(), to.UnixMilli())
	if err != nil {
		return out, err
	}
	defer rows.Close()

	var durations []int64
	var durationSum int64
	for rows.Next() {
		var turnID, chatID, model, stop string
		var finished, dur int64
		var isError int
		var handled bool
		var input, cached, fresh, output, reasoning, toolCalls, toolErrors int
		if err := rows.Scan(&turnID, &chatID, &model, &finished, &dur, &stop, &isError, &handled,
			&input, &cached, &fresh, &output, &reasoning, &toolCalls, &toolErrors); err != nil {
			return out, err
		}
		out.Turns++
		task := out.byRoute[chatID]
		task.Turns++
		task.Tokens += input + output
		out.byRoute[chatID] = task
		out.ToolCalls += toolCalls
		out.ToolErrors += toolErrors
		if out.Slowest == nil || dur >= out.Slowest.DurationMS {
			out.Slowest = &OverviewTurn{ID: turnID, Route: chatID, DurationMS: dur}
		}
		if isError != 0 {
			out.FailedTurns++
			if !handled {
				out.PendingFailedTurns++
			}
		}
		out.Tokens.Input += input
		out.Tokens.Cached += cached
		out.Tokens.New += fresh
		out.Tokens.Output += output
		out.Tokens.Reasoning += reasoning
		durations = append(durations, dur)
		durationSum += dur
		if model != "" {
			out.ModelCounts[model]++
		}
		if stop != "" {
			out.StopReasons[stop]++
		}
		idx := int(time.UnixMilli(finished).Sub(from) / width)
		if idx < 0 {
			idx = 0
		}
		if idx >= len(out.Buckets) {
			idx = len(out.Buckets) - 1
		}
		b := &out.Buckets[idx]
		b.Turns++
		if isError != 0 {
			b.Failed++
		}
		b.Input += input
		b.Cached += cached
		b.New += fresh
		b.Output += output
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if out.Tokens.Input == 0 && out.Tokens.Output == 0 {
		var prev UsageRecord
		var finished int64
		err := s.db.QueryRowContext(ctx, `SELECT turn_id, finished_at, in_tokens, out_tokens
			FROM turns WHERE finished_at < ? AND (in_tokens > 0 OR out_tokens > 0)
			ORDER BY finished_at DESC, id DESC LIMIT 1`, from.UnixMilli()).
			Scan(&prev.ID, &finished, &prev.Input, &prev.Output)
		switch err {
		case nil:
			prev.FinishedAt = time.UnixMilli(finished)
			out.PreviousUsage = &prev
		case sql.ErrNoRows:
		default:
			return out, err
		}
	}
	out.Tokens.Total = out.Tokens.Input + out.Tokens.Output
	if cacheable := out.Tokens.Cached + out.Tokens.New; cacheable > 0 {
		out.CacheHitRate = float64(out.Tokens.Cached) / float64(cacheable)
	}
	if len(durations) > 0 {
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		out.AvgMS = durationSum / int64(len(durations))
		out.P50MS = percentile(durations, 0.50)
		out.P95MS = percentile(durations, 0.95)
	}

	live := 0
	active := 0
	if s.Live != nil {
		for _, snap := range s.Live.Snapshots() {
			live++
			if snap.Current != nil {
				active++
			}
		}
	}
	out.LiveSessions = live
	out.ActiveTurns = active
	return out, nil
}

func percentile(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := float64(len(sorted)-1) * p
	lower, upper := int(math.Floor(rank)), int(math.Ceil(rank))
	return sorted[lower] + int64(math.Round(float64(sorted[upper]-sorted[lower])*(rank-float64(lower))))
}

// Events returns the newest lifecycle events.
func (s *Store) Events(ctx context.Context, limit int) ([]EventRecord, error) {
	if limit <= 0 || limit > maxEvents {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT at, kind, chat_id, detail FROM events ORDER BY at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EventRecord{}
	for rows.Next() {
		var at int64
		var e EventRecord
		if err := rows.Scan(&at, &e.Kind, &e.ChatID, &e.Detail); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// SessionDetail combines the persisted aggregate, the live snapshot and the
// most recent turns for one chat.
func (s *Store) SessionDetail(ctx context.Context, chatID string, turnLimit int) (SessionDetail, error) {
	detail := SessionDetail{ChatID: chatID}
	row := s.db.QueryRowContext(ctx, `SELECT session_id, model, created_at, last_seen, turns, failed,
		tokens_in, tokens_out FROM sessions WHERE chat_id = ?`, chatID)
	var created, seen int64
	switch err := row.Scan(&detail.SessionID, &detail.Model, &created, &seen,
		&detail.Turns, &detail.Failed, &detail.TokensIn, &detail.TokensOut); err {
	case nil:
		detail.CreatedAt = time.UnixMilli(created)
		detail.LastSeen = time.UnixMilli(seen)
	case sql.ErrNoRows:
	default:
		return detail, err
	}
	if s.Live != nil {
		if snap, ok := s.Live.Snapshot(chatID); ok {
			detail.Live = &snap
		}
	}
	turns, total, err := s.Turns(ctx, TurnQuery{ChatID: chatID, Limit: turnLimit})
	if err != nil {
		return detail, err
	}
	detail.TurnsList = turns
	detail.TurnTotal = total
	return detail, nil
}

// conversationCompletions uses the insertion sequence so a late-arriving
// recording can still notify a reader who has seen a newer timestamp.
func (s *Store) conversationCompletions(ctx context.Context, conversations []cards.Conversation) (map[string]int64, error) {
	keys := make([]string, len(conversations))
	for i, conversation := range conversations {
		keys[i] = conversation.Key
	}
	payload, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT value, COALESCE((SELECT MAX(id) FROM turns WHERE chat_id=value), 0) FROM json_each(?)`, string(payload))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	completions := make(map[string]int64)
	for rows.Next() {
		var key string
		var sequence int64
		if err := rows.Scan(&key, &sequence); err != nil {
			return nil, err
		}
		completions[key] = sequence
	}
	return completions, rows.Err()
}

// SessionDetail is the per-chat dashboard payload.
type SessionDetail struct {
	ConversationCompletions map[string]int64 `json:"conversationCompletions,omitempty"`

	WorkspacePath             string                    `json:"workspacePath,omitempty"`
	ModelPreference           string                    `json:"modelPreference,omitempty"`
	ReasoningEffortPreference string                    `json:"reasoningEffortPreference,omitempty"`
	RoleModel                 string                    `json:"roleModel,omitempty"`
	RoleSelectionEnabled      bool                      `json:"roleSelectionEnabled,omitempty"`
	ModelSelectionEnabled     bool                      `json:"modelSelectionEnabled,omitempty"`
	CardWriteHint             string                    `json:"cardWriteHint,omitempty"`
	ExternalEnabled           bool                      `json:"externalEnabled,omitempty"`
	PendingExecutions         int                       `json:"pendingExecutions,omitempty"`
	Executions                []cards.ExecutionResult   `json:"executions,omitempty"`
	Conversations             []cards.Conversation      `json:"conversations,omitempty"`
	Card                      *cards.Card               `json:"card,omitempty"`
	CardManagement            bool                      `json:"cardManagement,omitempty"`
	ChatEnabled               bool                      `json:"chatEnabled"`
	SnapshotState             session.SnapshotFileState `json:"snapshotState,omitempty"`
	ChatID                    string                    `json:"chatId"`
	SessionID                 string                    `json:"sessionId,omitempty"`
	Model                     string                    `json:"model,omitempty"`
	CreatedAt                 time.Time                 `json:"createdAt,omitempty"`
	LastSeen                  time.Time                 `json:"lastSeen,omitempty"`
	Turns                     int                       `json:"turns"`
	Failed                    int                       `json:"failed"`
	TokensIn                  int                       `json:"tokensIn"`
	TokensOut                 int                       `json:"tokensOut"`
	Live                      *session.Snapshot         `json:"live,omitempty"`
	TurnTotal                 int                       `json:"turnTotal"`
	TurnsList                 []TurnView                `json:"turnsList"`
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// MetaValue reads one persisted marker. It reports false when the key was
// never written, which is how callers detect a fresh database.
func (s *Store) MetaValue(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

// ResetSyncWatermark is startup-only, before sessions enqueue observations.
// It drops the incremental cursor so the next sync replays
// every recorded run. Used by the repair flag and when a full rescan is wanted.
func (s *Store) ResetSyncWatermark(ctx context.Context) error {
	_, err := s.db.Exec(`DELETE FROM meta WHERE key = ?`, syncWatermarkKey)
	return err
}

// StoredTurnIDs returns the set of turn ids already present. The sync pass uses
// it to tell "already imported" from "seen before but never settled", which a
// watermark alone cannot distinguish.
func (s *Store) StoredTurnIDs(ctx context.Context) (map[string]struct{}, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT turn_id FROM turns`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]struct{}, 256)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = struct{}{}
	}
	return out, rows.Err()
}
