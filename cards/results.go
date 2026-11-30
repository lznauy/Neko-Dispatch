package cards

import (
	"context"
	"database/sql"
	"strings"
	"unicode/utf8"
)

// ExecutionResult is the task-facing projection. Queue inputs and callback
// addresses never cross this boundary. Cursor orders legacy rows without dates.
type ExecutionResult struct {
	SimulatedAt     int64             `json:"simulatedAt,omitempty"`
	Destination     *PrivateRecipient `json:"destination,omitempty"`
	ID              string            `json:"id"`
	Event           string            `json:"event_id"`
	Instance        string            `json:"instance"`
	Ticket          string            `json:"ticket_id"`
	CardID          string            `json:"card_id"`
	Source          string            `json:"source"`
	Trigger         string            `json:"trigger"`
	EventType       string            `json:"event_type,omitempty"`
	Definition      string            `json:"definition,omitempty"`
	Version         int               `json:"version,omitempty"`
	At              int64             `json:"at,omitempty"`
	Status          string            `json:"status"`
	Result          string            `json:"result,omitempty"`
	Delivery        string            `json:"delivery"`
	DeliveryError   string            `json:"delivery_error,omitempty"`
	Turn            string            `json:"turn_id,omitempty"`
	Key             string            `json:"card_key"`
	ConversationKey string            `json:"conversationKey,omitempty"`
	Review          string            `json:"review,omitempty"`
	ReviewedAt      int64             `json:"reviewed_at,omitempty"`
	Cursor          int64             `json:"cursor"`
}

const pendingResult = "(e.delivery='failed' OR (e.status='interrupted' AND COALESCE(m.reviewed_at,0)=0))"

const resultConversationAvailable = `(c.route=e.route OR conv.route IS NOT NULL) AND COALESCE(conv.title,'initial')<>'' AND NOT EXISTS(SELECT 1 FROM deleting_conversations dc WHERE dc.route=e.route)`

func resultQuery(body string) string {
	return `SELECT e.id,e.event,e.instance,e.ticket,e.card_id,CASE WHEN t.execution IS NOT NULL THEN 'trial' WHEN h.execution_id IS NOT NULL THEN 'handoff' ELSE COALESCE(d.trigger_kind,o.kind,CASE WHEN e.instance='$schedule' THEN 'schedule' ELSE 'external' END) END,
 CASE WHEN h.execution_id IS NOT NULL THEN a.name WHEN e.instance='$schedule' THEN COALESCE(s.title,td.title,'') ELSE e.instance END,
 COALESCE(m.event_type,''),COALESCE(td.title,''),COALESCE(d.version,0),
 COALESCE(NULLIF(m.accepted_at,0),d.created_at,CASE WHEN e.instance='$schedule' THEN unixepoch(substr(e.event,instr(e.event,'/')+1)) END,0),
 e.status,` + body + `,e.delivery,e.delivery_error,COALESCE(dest.bot,''),COALESCE(dest.recipient,''),
 CASE WHEN ` + resultConversationAvailable + ` THEN e.turn ELSE '' END,
 CASE WHEN ` + resultConversationAvailable + ` THEN e.route ELSE '' END,
 e.route,COALESCE(m.review,''),COALESCE(m.reviewed_at,0),e.rowid,COALESCE(t.at,0)
 FROM executions e JOIN cards c ON c.id=e.card_id LEFT JOIN execution_details m ON m.execution_id=e.id
 LEFT JOIN schedule_trials t ON t.execution=e.id LEFT JOIN execution_destinations dest ON dest.execution=e.id LEFT JOIN execution_handoffs h ON h.execution_id=e.id LEFT JOIN agent_roles a ON a.id=h.role_id
 LEFT JOIN definition_runs d ON d.execution_id=e.id LEFT JOIN task_definitions td ON td.id=d.definition_id AND td.version=d.version
 LEFT JOIN task_origins o ON o.card_id=e.card_id LEFT JOIN schedules s ON e.instance='$schedule' AND s.id=e.ticket
 LEFT JOIN conversations conv ON conv.card_id=e.card_id AND conv.route=e.route
 WHERE c.deleting=0 AND e.card_id=? AND e.status<>'deleted' `
}

func scanResult(row interface{ Scan(...any) error }) (ExecutionResult, error) {
	var e ExecutionResult
	var dest PrivateRecipient
	err := row.Scan(&e.ID, &e.Event, &e.Instance, &e.Ticket, &e.CardID, &e.Source, &e.Trigger, &e.EventType, &e.Definition, &e.Version, &e.At, &e.Status, &e.Result, &e.Delivery, &e.DeliveryError, &dest.Bot, &dest.User, &e.Turn, &e.ConversationKey, &e.Key, &e.Review, &e.ReviewedAt, &e.Cursor, &e.SimulatedAt)
	if dest.Bot != "" {
		e.Destination = &dest
	}
	return e, err
}

func (r *Registry) resultRows(ctx context.Context, suffix string, args ...any) ([]ExecutionResult, error) {
	rows, err := r.db.QueryContext(ctx, resultQuery("substr(e.result,1,180)")+suffix, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExecutionResult{}
	for rows.Next() {
		e, err := scanResult(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (r *Registry) CardExecutions(ctx context.Context, cardID string) ([]ExecutionResult, error) {
	return r.resultRows(ctx, "AND ("+pendingResult+" OR e.rowid IN (SELECT rowid FROM executions WHERE card_id=? ORDER BY rowid DESC LIMIT 30)) ORDER BY "+pendingResult+" DESC,e.rowid DESC", cardID, cardID)
}

// LatestResult keeps periodic detail refreshes small even when old issues accumulate.
func (r *Registry) LatestResult(ctx context.Context, cardID string) ([]ExecutionResult, int, error) {
	rows, err := r.resultRows(ctx, "ORDER BY e.rowid DESC LIMIT 1", cardID)
	if err != nil || len(rows) == 0 {
		return rows, 0, err
	}
	var count int
	err = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM executions e LEFT JOIN execution_details m ON m.execution_id=e.id WHERE e.card_id=? AND `+pendingResult, cardID).Scan(&count)
	return rows, count, err
}

const ResultPageSize = 30

func (r *Registry) ExecutionHistory(ctx context.Context, cardID string, before int64, pending bool) ([]ExecutionResult, error) {
	filter := ""
	if pending {
		filter = "AND " + pendingResult
	}
	return r.resultRows(ctx, filter+" AND (?=0 OR e.rowid<?) ORDER BY e.rowid DESC LIMIT ?", cardID, before, before, ResultPageSize+1)
}
func (r *Registry) ExecutionResult(ctx context.Context, cardID, id string) (ExecutionResult, error) {
	return scanResult(r.db.QueryRowContext(ctx, resultQuery("e.result")+" AND e.id=?", cardID, id))
}

// A review records a human observation without changing a worker or delivery outcome.
func (r *Registry) ReviewInterruption(ctx context.Context, cardID, id, note string) error {
	note = strings.TrimSpace(note)
	if note == "" || utf8.RuneCountInString(note) > 500 {
		return ErrConflict
	}
	var saved string
	err := r.db.QueryRowContext(ctx, `INSERT INTO execution_details(execution_id,review,reviewed_at)
 SELECT e.id,?,unixepoch() FROM executions e JOIN cards c ON c.id=e.card_id WHERE e.card_id=? AND e.id=? AND e.status='interrupted' AND c.deleting=0
 ON CONFLICT(execution_id) DO UPDATE SET review=excluded.review,reviewed_at=CASE WHEN reviewed_at=0 THEN excluded.reviewed_at ELSE reviewed_at END
 WHERE reviewed_at=0 OR review=excluded.review RETURNING review`, note, cardID, id).Scan(&saved)
	if err == sql.ErrNoRows {
		return ErrConflict
	}
	return err
}
