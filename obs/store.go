// Package obs implements nekodispatch's local observability surface: turn/event
// persistence, live session state, and the read-only dashboard HTTP API.
package obs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"nekodispatch/session"
)

const maxEvents = 500

// Use the same order as the event feed. The ID breaks ties within a millisecond.
const trimEvents = `DELETE FROM events WHERE (at, id) <= (
	SELECT at, id FROM events ORDER BY at DESC, id DESC LIMIT 1 OFFSET ?
)`

const schema = `
CREATE TABLE IF NOT EXISTS sessions (
	chat_id     TEXT PRIMARY KEY,
	session_id  TEXT NOT NULL DEFAULT '',
	created_at  INTEGER NOT NULL,
	last_seen   INTEGER NOT NULL,
	turns       INTEGER NOT NULL DEFAULT 0,
	failed      INTEGER NOT NULL DEFAULT 0,
	tokens_in   INTEGER NOT NULL DEFAULT 0,
	tokens_out  INTEGER NOT NULL DEFAULT 0,
	model       TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS turns (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	turn_id      TEXT NOT NULL UNIQUE,
	chat_id      TEXT NOT NULL,
	session_id   TEXT NOT NULL DEFAULT '',
	run_id       TEXT NOT NULL DEFAULT '',
	model        TEXT NOT NULL DEFAULT '',
	started_at   INTEGER NOT NULL,
	finished_at  INTEGER NOT NULL,
	duration_ms  INTEGER NOT NULL,
	step_count   INTEGER NOT NULL,
	stop_reason  TEXT NOT NULL DEFAULT '',
	is_error     INTEGER NOT NULL DEFAULT 0,
	failure_handled INTEGER NOT NULL DEFAULT 0,
	error        TEXT NOT NULL DEFAULT '',
	tool_calls   INTEGER NOT NULL DEFAULT 0,
	tool_errors  INTEGER NOT NULL DEFAULT 0,
	in_tokens    INTEGER NOT NULL DEFAULT 0,
	cached       INTEGER NOT NULL DEFAULT 0,
	new_tokens   INTEGER NOT NULL DEFAULT 0,
	out_tokens   INTEGER NOT NULL DEFAULT 0,
	reasoning    INTEGER NOT NULL DEFAULT 0,
	ctx_tokens   INTEGER NOT NULL DEFAULT 0,
	activities   TEXT NOT NULL DEFAULT '[]'
);
CREATE INDEX IF NOT EXISTS turns_by_chat ON turns(chat_id, finished_at DESC);
CREATE INDEX IF NOT EXISTS turns_by_chat_sequence ON turns(chat_id, id);
CREATE INDEX IF NOT EXISTS turns_by_time ON turns(finished_at DESC);
CREATE TABLE IF NOT EXISTS events (
	id      INTEGER PRIMARY KEY AUTOINCREMENT,
	at      INTEGER NOT NULL,
	kind    TEXT NOT NULL,
	chat_id TEXT NOT NULL DEFAULT '',
	detail  TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS events_by_time ON events(at DESC);
CREATE TABLE IF NOT EXISTS turn_files (
 turn_id TEXT PRIMARY KEY, chat_id TEXT NOT NULL, finished_at INTEGER NOT NULL, manifest TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

// Store persists turns and lifecycle events. All writes go through one
// goroutine so neither the session read loop nor HTTP handlers block on disk.
type Store struct {
	db             *sql.DB
	writes         chan writeOp
	done           chan struct{}
	attachmentRoot string

	// Live is the in-memory registry of session snapshots. It is optional:
	// when nil, queries only see persisted data.
	Live *Live

	mu       sync.Mutex
	err      string // last write error, for /healthz
	closed   bool
	queued   int // accepted but not yet applied
	accepted int // total accepted writes, the flush watermark
	applied  int // total applied writes
}

type writeOp struct {
	turn    *session.TurnRecord
	chat    string
	event   *EventRecord
	session *sessionRow
	metaKey string
	metaVal string
}

// sessionRow is a queued session-binding upsert.
type sessionRow struct {
	ChatID    string
	SessionID string
	Model     string
	At        int64
}

// EventRecord is one lifecycle observation (session created, exited, ...).
type EventRecord struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	ChatID string    `json:"chatId,omitempty"`
	Detail string    `json:"detail,omitempty"`
}

// OpenStore opens (or creates) the SQLite database under dir. live may be nil.
func OpenStore(ctx context.Context, dir string, live *Live) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	dsn := "file:" + filepath.Join(dir, "obs.db") + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err := db.ExecContext(ctx, schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("obs schema: %w", err)
	}
	var hasHandled bool
	err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('turns') WHERE name='failure_handled')`).Scan(&hasHandled)
	if err == nil && !hasHandled {
		_, err = db.ExecContext(ctx, "ALTER TABLE turns ADD COLUMN failure_handled INTEGER NOT NULL DEFAULT 0")
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate turn handling: %w", err)
	}
	if _, err := db.ExecContext(ctx, trimEvents, maxEvents); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("trim events: %w", err)
	}
	absDir, _ := filepath.Abs(dir)
	var attachRoot string
	if absDir != "" {
		attachRoot = filepath.Join(absDir, "attachments")
	}
	s := &Store{db: db, writes: make(chan writeOp, 512), done: make(chan struct{}), attachmentRoot: attachRoot, Live: live}
	go s.loop(ctx)
	return s, nil
}

func (s *Store) loop(ctx context.Context) {
	defer close(s.done)
	for {
		select {
		case <-ctx.Done():
			// Callers stop accepting writes before cancelling, so draining
			// here cannot race with enqueue.
			for {
				select {
				case op, ok := <-s.writes:
					if !ok {
						return
					}
					s.applyLocked(op)
				default:
					return
				}
			}
		case op, ok := <-s.writes:
			if !ok {
				return
			}
			s.applyLocked(op)
		}
	}
}

func (s *Store) applyLocked(op writeOp) {
	if err := s.apply(op); err != nil {
		s.mu.Lock()
		s.err = err.Error()
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.queued--
	s.applied++
	s.mu.Unlock()
}

// EnqueueTurn persists a finished turn without blocking the caller.
func (s *Store) EnqueueTurn(chatID string, rec session.TurnRecord) {
	s.enqueue(writeOp{turn: &rec, chat: chatID})
}

// EnqueueEvent records one lifecycle observation.
func (s *Store) EnqueueEvent(kind, chatID, detail string) {
	rec := EventRecord{At: time.Now(), Kind: kind, ChatID: chatID, Detail: detail}
	s.enqueue(writeOp{event: &rec})
}

// EnqueueMeta persists one marker through the same writer goroutine as turns,
// so ordering against the rows it describes is preserved.
func (s *Store) EnqueueMeta(key, value string) {
	s.enqueue(writeOp{metaKey: key, metaVal: value})
}

// Flush waits until every queued write has been applied. Callers that must
// observe their own writes immediately (a rebuild before pruning, say) use it
// to close the gap between enqueue and commit.
func (s *Store) Flush(ctx context.Context) error {
	return s.flushWait(ctx)
}

func (s *Store) enqueue(op writeOp) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.queued++
	s.accepted++
	select {
	case s.writes <- op:
	default:
		// Back-pressure is not allowed to reach the read loop. Dropping a
		// write is visible through LastError when the queue stays full.
		//
		// accepted must be rolled back with queued: it is the watermark Flush
		// waits on, and a dropped write will never be applied, so counting it
		// would make every later Flush wait forever.
		s.queued--
		s.accepted--
		s.err = "write queue full; dropped observation"
	}
}

func (s *Store) apply(op writeOp) error {
	switch {
	case op.turn != nil:
		return s.insertTurn(op.chat, *op.turn)
	case op.event != nil:
		return s.insertEvent(*op.event)
	case op.metaKey != "":
		_, err := s.db.Exec(`INSERT INTO meta(key, value) VALUES (?,?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			op.metaKey, op.metaVal)
		return err
	case op.session != nil:
		_, err := s.db.Exec(`INSERT INTO sessions(chat_id, session_id, created_at, last_seen, model)
			VALUES (?,?,?,?,?)
			ON CONFLICT(chat_id) DO UPDATE SET
				session_id = excluded.session_id,
				last_seen = MAX(sessions.last_seen, excluded.last_seen),
				model = CASE WHEN excluded.model <> '' THEN excluded.model ELSE sessions.model END`,
			op.session.ChatID, op.session.SessionID, op.session.At, op.session.At, op.session.Model)
		return err
	}
	return nil
}

func (s *Store) insertEvent(e EventRecord) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO events(at, kind, chat_id, detail) VALUES (?,?,?,?)`,
		e.At.UnixMilli(), e.Kind, e.ChatID, e.Detail); err != nil {
		return err
	}
	if _, err := tx.Exec(trimEvents, maxEvents); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) insertTurn(chatID string, rec session.TurnRecord) error {
	return s.insertTurnContext(context.Background(), chatID, rec)
}

// insertTurnContext is also used synchronously by startup recovery: restoring
// history must not pass through the lossy queue intended for live observations.
func (s *Store) insertTurnContext(ctx context.Context, chatID string, rec session.TurnRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	turnID := rec.ID
	if turnID == "" {
		turnID = fmt.Sprintf("%s-%d", chatID, rec.FinishedAt.UnixNano())
	}
	prev, err := scanTurn(tx.QueryRowContext(ctx, selectTurn+` WHERE turn_id = ?`, turnID))
	hasPrev := err == nil
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if hasPrev {
		if prev.ChatID != chatID {
			return fmt.Errorf("turn %q already belongs to chat %q", turnID, prev.ChatID)
		}
		rec = preserveTurnDetails(rec, prev)
	}
	if err := saveTurnFiles(ctx, tx, chatID, rec); err != nil {
		return err
	}
	usage := rec.Usage
	acts := []byte("[]")
	if len(rec.Activities) > 0 {
		acts, _ = json.Marshal(rec.Activities)
	}

	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO turns(
		turn_id, chat_id, session_id, run_id, started_at, finished_at, duration_ms, step_count,
		stop_reason, is_error, error, tool_calls, tool_errors,
		in_tokens, cached, new_tokens, out_tokens, reasoning, ctx_tokens, model, activities, failure_handled)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		turnID, chatID, rec.SessionID, rec.RunID, rec.StartedAt.UnixMilli(), rec.FinishedAt.UnixMilli(),
		rec.DurationMS, rec.StepCount, rec.StopReason, boolInt(rec.IsError), rec.Error,
		rec.ToolCalls, rec.ToolErrors, usage.TurnInput, usage.TurnCached,
		usage.TurnNew, usage.TurnOutput, usage.TurnReasoning,
		usage.ContextTokens, rec.Model, string(acts), prev.FailureHandled && rec.IsError); err != nil {
		return err
	}

	failed := 0
	if rec.IsError {
		failed = 1
	}
	turns := 1
	if hasPrev {
		// Replacing an existing row is not a new turn; only the delta of the
		// counters changes.
		turns = 0
		if prev.IsError {
			failed--
		}
	}
	inDelta := usage.TurnInput - prev.Usage.TurnInput
	outDelta := usage.TurnOutput - prev.Usage.TurnOutput

	if _, err := tx.ExecContext(ctx, `INSERT INTO sessions(chat_id, session_id, model, created_at, last_seen, turns, failed, tokens_in, tokens_out)
 VALUES (?,?,?,?,?,?,?,?,?)
 ON CONFLICT(chat_id) DO UPDATE SET
  session_id = CASE WHEN excluded.session_id <> '' AND (sessions.session_id = '' OR excluded.last_seen >= sessions.last_seen) THEN excluded.session_id ELSE sessions.session_id END,
  model = CASE WHEN excluded.model <> '' AND (sessions.model = '' OR excluded.last_seen >= sessions.last_seen) THEN excluded.model ELSE sessions.model END,
  created_at = MIN(sessions.created_at, excluded.created_at),
  last_seen = MAX(sessions.last_seen, excluded.last_seen),
  turns = sessions.turns + excluded.turns,
  failed = sessions.failed + excluded.failed,
  tokens_in = sessions.tokens_in + excluded.tokens_in,
  tokens_out = sessions.tokens_out + excluded.tokens_out`,
		chatID, rec.SessionID, rec.Model, rec.FinishedAt.UnixMilli(), rec.FinishedAt.UnixMilli(), turns, failed, inDelta, outDelta); err != nil {
		return err
	}

	return tx.Commit()
}

// UpsertSession records the current session binding and model. It is queued
// like every other write: the session read loop must never wait on disk.
func (s *Store) UpsertSession(chatID, sessionID, model string) {
	s.enqueue(writeOp{session: &sessionRow{
		ChatID: chatID, SessionID: sessionID, Model: model, At: time.Now().UnixMilli(),
	}})
}

// SetAttachmentRoot configures the managed attachment root pruned alongside expired turn_files rows.
func (s *Store) SetAttachmentRoot(dir string) {
	if dir == "" {
		s.attachmentRoot = ""
		return
	}
	if abs, err := filepath.Abs(dir); err == nil {
		s.attachmentRoot = abs
	}
}

// Prune drops turns and events older than keepDays. Recomputing the session
// This maintenance operation is only called during startup, before sessions
// can enqueue new observations. Recomputing the counters afterwards keeps
// sessions.turns/tokens consistent with the rows that
// remain; without it the per-chat totals would keep counting pruned turns.
func (s *Store) Prune(keepDays int) {
	cutoff := time.Now().AddDate(0, 0, -keepDays).UnixMilli()
	expiredBatches := s.collectExpiredAttachmentBatches(cutoff)
	prunedAttachments := false
	for _, q := range []struct {
		what string
		sql  string
	}{
		{"turns", `DELETE FROM turns WHERE finished_at < ?`},
		{"attachments", `DELETE FROM turn_files WHERE finished_at < ?`},
		{"events", `DELETE FROM events WHERE at < ?`},
	} {
		if _, err := s.db.Exec(q.sql, cutoff); err != nil {
			// A failed prune leaves old rows behind; that is recoverable, but it
			// must be visible through LastError instead of silently skipped.
			s.mu.Lock()
			s.err = "prune " + q.what + ": " + err.Error()
			s.mu.Unlock()
		} else if q.what == "attachments" {
			prunedAttachments = true
		}
	}
	if prunedAttachments && len(expiredBatches) > 0 {
		s.removeAttachmentBatches(expiredBatches)
	}
	s.pruneAttachmentFiles(cutoff)
	s.recountSessions()
}

const recountSessionSQL = `UPDATE sessions SET
		turns      = (SELECT COUNT(*)               FROM turns t WHERE t.chat_id = sessions.chat_id),
		failed     = (SELECT COUNT(*)               FROM turns t WHERE t.chat_id = sessions.chat_id AND t.is_error <> 0),
		tokens_in  = (SELECT COALESCE(SUM(in_tokens), 0)  FROM turns t WHERE t.chat_id = sessions.chat_id),
		tokens_out = (SELECT COALESCE(SUM(out_tokens), 0) FROM turns t WHERE t.chat_id = sessions.chat_id)`

// recountSessions rebuilds the aggregate columns from the turns table. The
// counter columns exist to make the dashboard cheap; this is the one place they
// are derived rather than incremented. A failure is surfaced through LastError
// so an inconsistent counter set is visible rather than silent.
func (s *Store) recountSessions() {
	if _, err := s.db.Exec(recountSessionSQL); err != nil {
		s.mu.Lock()
		s.err = "recount sessions: " + err.Error()
		s.mu.Unlock()
	}
}

// LastError returns the most recent write error, if any.
func (s *Store) LastError() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Close drains pending writes and closes the database.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	// Close under the lock: enqueue holds the same lock, so no sender can
	// reach the closed channel after this point.
	close(s.writes)
	s.mu.Unlock()
	<-s.done
	return s.db.Close()
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// flushWait blocks until every write accepted before the call has been applied.
// It waits on the applied counter rather than the queue length: a writer that
// has already dequeued an operation has not committed it yet, so queue
// occupancy alone would report "done" too early.
func (s *Store) flushWait(ctx context.Context) error {
	s.mu.Lock()
	target := s.accepted
	s.mu.Unlock()
	for {
		s.mu.Lock()
		done := s.applied >= target
		writeErr := s.err
		s.mu.Unlock()
		if done {
			if writeErr != "" {
				return errors.New(writeErr)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Millisecond):
		}
	}
}

// preserveTurnDetails merges a partial recorder replay with richer live data.
// Zero counters and empty strings mean the recorder did not report that field.
func preserveTurnDetails(rec session.TurnRecord, prev TurnView) session.TurnRecord {
	if rec.SessionID == "" {
		rec.SessionID = prev.SessionID
	}
	if rec.RunID == "" {
		rec.RunID = prev.RunID
	}
	if rec.Model == "" {
		rec.Model = prev.Model
	}
	if rec.StartedAt.IsZero() {
		rec.StartedAt = prev.StartedAt
	}
	if rec.FinishedAt.IsZero() {
		rec.FinishedAt = prev.FinishedAt
	}
	if rec.DurationMS == 0 {
		rec.DurationMS = prev.DurationMS
	}
	if rec.StepCount == 0 {
		rec.StepCount = prev.StepCount
	}
	if rec.ToolCalls == 0 {
		rec.ToolCalls = prev.ToolCalls
	}
	if rec.ToolErrors == 0 {
		rec.ToolErrors = prev.ToolErrors
	}
	if rec.Error == "" {
		rec.Error = prev.Error
	}
	if rec.StopReason == "" || (prev.IsError && !rec.IsError) {
		rec.StopReason = prev.StopReason
	}
	rec.IsError = rec.IsError || prev.IsError
	current := []*int{&rec.Usage.TurnInput, &rec.Usage.TurnCached, &rec.Usage.TurnNew, &rec.Usage.TurnOutput, &rec.Usage.TurnReasoning, &rec.Usage.ContextTokens}
	prior := []int{prev.Usage.TurnInput, prev.Usage.TurnCached, prev.Usage.TurnNew, prev.Usage.TurnOutput, prev.Usage.TurnReasoning, prev.Usage.ContextTokens}
	for i, v := range current {
		if *v == 0 {
			*v = prior[i]
		}
	}
	if len(rec.Activities) == 0 {
		rec.Activities = prev.Activities
	} else {
		// The caller may retain this slice in a live Stats snapshot.
		rec.Activities = append([]session.Activity(nil), rec.Activities...)
		// Fill missing recorder fields without discarding new tools from a replay.
		known := make(map[string]session.Activity)
		for _, a := range prev.Activities {
			if a.CallID != "" {
				known[a.CallID] = a
			}
		}
		for i := range rec.Activities {
			a := &rec.Activities[i]
			old, ok := known[a.CallID]
			if !ok {
				continue
			}
			if a.Detail == "" {
				a.Detail = old.Detail
			}
			if a.Name == "" {
				a.Name = old.Name
			}
			if a.DurationMS == 0 {
				a.DurationMS = old.DurationMS
			}
			if a.At.IsZero() {
				a.At = old.At
			}
			a.IsError = a.IsError || old.IsError
			if a.IsError && a.Kind == "tool" {
				a.Kind = "error"
			}
		}
		seen := make(map[session.Activity]bool)
		calls := make(map[string]bool)
		for _, a := range rec.Activities {
			seen[a] = true
			if a.CallID != "" {
				calls[a.CallID] = true
			}
		}
		for _, a := range prev.Activities {
			if !seen[a] && (a.CallID == "" || !calls[a.CallID]) {
				rec.Activities = append(rec.Activities, a)
			}
		}
	}
	return rec
}
