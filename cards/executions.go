package cards

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"
)

const External = "external"

const executionSchema = `
CREATE TABLE IF NOT EXISTS tickets (
	instance TEXT NOT NULL, ticket TEXT NOT NULL, card_id TEXT NOT NULL UNIQUE, workspace TEXT NOT NULL,
	PRIMARY KEY(instance,ticket)
);
CREATE TABLE IF NOT EXISTS executions (
	id TEXT PRIMARY KEY, instance TEXT NOT NULL, event TEXT NOT NULL, ticket TEXT NOT NULL, fingerprint TEXT NOT NULL,
	card_id TEXT NOT NULL, route TEXT NOT NULL, prompt TEXT NOT NULL, callback TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'queued', result TEXT NOT NULL DEFAULT '', turn TEXT NOT NULL DEFAULT '',
	delivery TEXT NOT NULL, delivery_error TEXT NOT NULL DEFAULT '',
	UNIQUE(instance,event)
);
CREATE INDEX IF NOT EXISTS executions_by_card ON executions(card_id);
CREATE INDEX IF NOT EXISTS executions_by_status ON executions(instance,status);
CREATE INDEX IF NOT EXISTS executions_running_route ON executions(route) WHERE status='running';
CREATE INDEX IF NOT EXISTS executions_running_task ON executions(card_id) WHERE status='running';
CREATE TABLE IF NOT EXISTS execution_details (
 execution_id TEXT PRIMARY KEY, accepted_at INTEGER NOT NULL DEFAULT 0,
 event_type TEXT NOT NULL DEFAULT '', review TEXT NOT NULL DEFAULT '', reviewed_at INTEGER NOT NULL DEFAULT 0
);
CREATE TRIGGER IF NOT EXISTS note_execution_acceptance AFTER INSERT ON executions
 BEGIN INSERT INTO execution_details(execution_id,accepted_at) VALUES(NEW.id,unixepoch()); END;
CREATE TRIGGER IF NOT EXISTS forget_execution_details AFTER UPDATE OF status ON executions WHEN NEW.status='deleted'
 BEGIN DELETE FROM execution_details WHERE execution_id=NEW.id; END;
CREATE INDEX IF NOT EXISTS executions_by_delivery ON executions(instance,delivery);
`

var ErrUnmatchedEvent = errors.New("事件类型与激活规则不匹配")
var ErrConflict = errors.New("事件内容或执行状态冲突")
var ErrDeleted = errors.New("对应任务已删除")

type Execution struct {
	Policy        RolePolicy `json:"-"`
	ID            string     `json:"id"`
	Instance      string     `json:"instance"`
	Event         string     `json:"event_id"`
	Ticket        string     `json:"ticket_id"`
	CardID        string     `json:"card_id"`
	Key           string     `json:"card_key"`
	Status        string     `json:"status"`
	Turn          string     `json:"turn_id,omitempty"`
	Result        string     `json:"result,omitempty"`
	Delivery      string     `json:"delivery"`
	DeliveryError string     `json:"delivery_error,omitempty"`
	Prompt        string     `json:"-"`
	Callback      string     `json:"-"`
}

const executionColumns = "id,instance,event,ticket,card_id,route,status,turn,result,delivery,delivery_error,prompt,callback"

func scanExecution(row interface{ Scan(...any) error }) (Execution, error) {
	var e Execution
	err := row.Scan(&e.ID, &e.Instance, &e.Event, &e.Ticket, &e.CardID, &e.Key, &e.Status, &e.Turn, &e.Result, &e.Delivery, &e.DeliveryError, &e.Prompt, &e.Callback)
	return e, err
}

func (r *Registry) Execution(ctx context.Context, instance, id string) (Execution, error) {
	return scanExecution(r.db.QueryRowContext(ctx, "SELECT "+executionColumns+" FROM executions WHERE instance=? AND id=?", instance, id))
}

// AcceptTicket binds a ticket and reserves its event in one transaction. A replay
// cannot create a second card, including after the original card was deleted.
func (r *Registry) AcceptTicket(ctx context.Context, instance, event, ticket, prompt, callback, workspace string) (Execution, bool, error) {
	return r.acceptEvent(ctx, instance, event, ticket, prompt, prompt, callback, workspace, External, WebhookRoute{Matched: true})
}

// Fingerprint the received event independently of editable activation instructions.
func (r *Registry) AcceptWebhook(ctx context.Context, instance, event, subject, prompt, payload, callback, workspace, definitionID string, matchesRule bool) (Execution, bool, error) {
	return r.RouteWebhook(ctx, instance, event, subject, prompt, payload, callback, workspace, WebhookRoute{DefinitionID: definitionID, Matched: matchesRule})
}

type WebhookRoute struct {
	EventType       string
	WorkspaceID     string
	DefinitionID    string
	Matched         bool
	NewConversation bool
}

func (r *Registry) RouteWebhook(ctx context.Context, instance, event, subject, prompt, payload, callback, workspace string, rule WebhookRoute) (Execution, bool, error) {
	return r.acceptEvent(ctx, instance, event, subject, prompt, payload, callback, workspace, "webhook", rule)
}

func (r *Registry) AcceptA2A(ctx context.Context, instance, event, conversation, text, workspace, workspaceID, definitionID string) (Execution, bool, error) {
	return r.acceptEvent(ctx, instance, event, conversation, text, text, "", workspace, "a2a", WebhookRoute{Matched: true, WorkspaceID: workspaceID, DefinitionID: definitionID})
}

func (r *Registry) acceptEvent(ctx context.Context, instance, event, ticket, prompt, identity, callback, workspace, origin string, rule WebhookRoute) (Execution, bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Execution{}, false, err
	}
	defer tx.Rollback()
	plan, err := planEvent(ctx, tx, instance, event, ticket, identity, workspace, rule)
	if err != nil && plan.Outcome != "" {
		return plan.previous, false, &AdmissionError{Outcome: plan.Outcome, Cause: err}
	}
	if err != nil || plan.Outcome == "duplicate" {
		return plan.previous, false, err
	}
	cardID, key := plan.cardID, plan.CardKey
	if plan.Conversation == "initial" {
		cardID = uuid.NewString()
		key = "ticket-" + cardID
		if _, err = tx.ExecContext(ctx, "INSERT INTO cards(route,id,source,title,workspace_id) VALUES(?,?,?,?,?)", key, cardID, External, ticket, rule.WorkspaceID); err != nil {
			return Execution{}, false, err
		}
		if origin != External {
			if _, err = tx.ExecContext(ctx, "INSERT INTO task_origins(card_id,kind) VALUES(?,?)", cardID, origin); err != nil {
				return Execution{}, false, err
			}
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO tickets(instance,ticket,card_id,workspace) VALUES(?,?,?,?)", instance, ticket, cardID, workspace); err != nil {
			return Execution{}, false, err
		}
	} else if plan.Conversation == "new" {
		key = "dialog-" + uuid.NewString()
		if _, err = tx.ExecContext(ctx, "INSERT INTO conversations(route,card_id,title) VALUES(?,?,?)", key, cardID, event); err != nil {
			return Execution{}, false, err
		}
	}
	delivery := "none"
	if callback != "" {
		delivery = "waiting"
	}
	id := uuid.NewString()
	if d := plan.definition; d != nil {
		err := pinDefinition(ctx, tx, *d, id, origin, instance)
		if err != nil {
			return Execution{}, false, err
		}
		prompt = d.prompt()
		if origin == "a2a" {
			prompt += "\n\n用户消息：\n" + identity
		} else {
			prompt += "\n\n事件数据（JSON）\n" + identity
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO executions(id,instance,event,ticket,fingerprint,card_id,route,prompt,callback,delivery) VALUES(?,?,?,?,?,?,?,?,?,?)`, id, instance, event, ticket, plan.hash, cardID, key, prompt, callback, delivery); err != nil {
		return Execution{}, false, err
	}
	if rule.EventType != "" {
		if _, err := tx.ExecContext(ctx, "UPDATE execution_details SET event_type=? WHERE execution_id=?", rule.EventType, id); err != nil {
			return Execution{}, false, err
		}
	}
	e, err := scanExecution(tx.QueryRowContext(ctx, "SELECT "+executionColumns+" FROM executions WHERE id=?", id))
	if err != nil {
		return e, false, err
	}
	return e, true, tx.Commit()
}

// DeliveryIssue counts unresolved callback failures independently of turn dates.
type DeliveryIssue struct {
	Key   string `json:"key"`
	Title string `json:"title,omitempty"`
	Count int    `json:"count"`
}

// FailedDeliveries preserves the delivery-only view for existing callers.
func (r *Registry) FailedDeliveries(ctx context.Context) ([]DeliveryIssue, error) {
	tasks, err := r.PendingTasks(ctx)
	var issues []DeliveryIssue
	for _, t := range tasks {
		if t.Deliveries > 0 {
			issues = append(issues, DeliveryIssue{Key: t.Key, Title: t.Title, Count: t.Deliveries})
		}
	}
	return issues, err
}

// PendingTask counts executions once, even when one needs both actions.
type PendingTask struct {
	Key           string `json:"key"`
	Title         string `json:"title"`
	Count         int    `json:"count"`
	Deliveries    int    `json:"deliveries"`
	Interruptions int    `json:"interruptions"`
}

func (r *Registry) PendingTasks(ctx context.Context) ([]PendingTask, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT c.route,c.title,COUNT(*),SUM(e.delivery='failed'),SUM(e.status='interrupted' AND COALESCE(m.reviewed_at,0)=0)
 FROM executions e JOIN cards c ON c.id=e.card_id LEFT JOIN execution_details m ON m.execution_id=e.id
 WHERE c.deleting=0 AND `+pendingResult+` GROUP BY c.id ORDER BY COUNT(*) DESC,c.route`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingTask
	for rows.Next() {
		var t PendingTask
		if err := rows.Scan(&t.Key, &t.Title, &t.Count, &t.Deliveries, &t.Interruptions); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RecoverExecutions is run before accepting traffic in the single daemon.
// A worker may have performed side effects before losing its result.
func (r *Registry) RecoverExecutions(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `UPDATE executions SET status='interrupted',result='服务中断，执行结果待核实',delivery=CASE WHEN delivery='waiting' AND instance='$schedule' THEN 'none' WHEN delivery='waiting' THEN 'pending' ELSE delivery END WHERE status='running';
	UPDATE executions SET delivery='failed',delivery_error='上次投递未确认' WHERE delivery='sending'`)
	return err
}

// ClaimReady reserves the oldest runnable turn. A repeating plan keeps its
// original serial execution even though every activation has a fresh route.
func (r *Registry) ClaimReady(ctx context.Context, instances []string) (Execution, error) {
	if len(instances) == 0 {
		return Execution{}, sql.ErrNoRows
	}
	args := make([]any, 0, len(instances)+1)
	for _, instance := range instances {
		args = append(args, instance)
	}
	args = append(args, ScheduleQueue)
	keys := strings.TrimSuffix(strings.Repeat("?,", len(instances)), ",")
	query := `UPDATE executions SET status='running' WHERE id=(
 SELECT e.id FROM executions e JOIN cards c ON c.id=e.card_id
 WHERE e.status='queued' AND c.deleting=0 AND e.instance IN (` + keys + `)
 AND NOT EXISTS(SELECT 1 FROM executions active WHERE active.status='running' AND active.route=e.route)
 AND ((e.instance<>? AND NOT (e.instance='$handoff' AND EXISTS(SELECT 1 FROM task_origins o WHERE o.card_id=e.card_id AND o.kind='schedule'))) OR EXISTS(SELECT 1 FROM manual_tasks manual WHERE manual.definition_id=e.ticket AND manual.card_id=e.card_id) OR NOT EXISTS(
 SELECT 1 FROM executions active WHERE active.status='running' AND active.card_id=e.card_id))
 ORDER BY e.rowid LIMIT 1) RETURNING ` + executionColumns
	return scanExecution(r.db.QueryRowContext(ctx, query, args...))
}

func (r *Registry) ClaimExecution(ctx context.Context, instance string, notify bool) (Execution, error) {
	if !notify {
		return r.ClaimReady(ctx, []string{instance})
	}
	query := `UPDATE executions SET delivery='sending' WHERE id=(SELECT id FROM executions WHERE instance=? AND delivery='pending' AND card_id IN (SELECT id FROM cards WHERE deleting=0) ORDER BY rowid LIMIT 1)`
	return scanExecution(r.db.QueryRowContext(ctx, query+" RETURNING "+executionColumns, instance))
}

// CancelQueuedExecution races the queue claim in one SQLite statement. A
// running worker retains ownership and may already have produced side effects.
func (r *Registry) CancelQueuedExecution(ctx context.Context, instance, id string) (Execution, error) {
	e, err := scanExecution(r.db.QueryRowContext(ctx, "UPDATE executions SET status='canceled' WHERE instance=? AND id=? AND status='queued' RETURNING "+executionColumns, instance, id))
	if !errors.Is(err, sql.ErrNoRows) {
		return e, err
	}
	e, err = r.Execution(ctx, instance, id)
	if err == nil && e.Status != "deleted" && e.Status != "canceled" {
		err = ErrConflict
	}
	return e, err
}

// Release an unstarted turn during graceful shutdown. Keep delivery waiting
// until an actual run produces a result.
func (r *Registry) ReleaseExecution(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, "UPDATE executions SET status='queued' WHERE id=? AND status='running'", id)
	return err
}

func (r *Registry) CompleteExecution(ctx context.Context, id, status, result, turn string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE executions SET status=?,result=?,turn=?,delivery=CASE WHEN delivery='waiting' AND instance='$schedule' AND ?<>'completed' THEN 'none' WHEN delivery='waiting' THEN 'pending' ELSE delivery END WHERE id=? AND status='running'`, status, result, turn, status, id)
	return err
}
func (r *Registry) CompleteDelivery(ctx context.Context, id, status, detail string) error {
	_, err := r.db.ExecContext(ctx, "UPDATE executions SET delivery=?,delivery_error=? WHERE id=? AND delivery='sending'", status, detail, id)
	return err
}
func (r *Registry) RetryDelivery(ctx context.Context, instance, id string) error {
	result, err := r.db.ExecContext(ctx, "UPDATE executions SET delivery='pending',delivery_error='' WHERE instance=? AND id=? AND delivery='failed' AND card_id IN (SELECT id FROM cards WHERE deleting=0)", instance, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrConflict
	}
	return err
}
