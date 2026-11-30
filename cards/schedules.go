package cards

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Outside the character set accepted for external source IDs.
const ScheduleQueue = "$schedule"

const scheduleSchema = `CREATE TABLE IF NOT EXISTS schedules (
 id TEXT PRIMARY KEY, title TEXT NOT NULL, prompt TEXT NOT NULL, next_at INTEGER NOT NULL,
 interval_minutes INTEGER NOT NULL, card_id TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1);
 CREATE TABLE IF NOT EXISTS schedule_skip_busy(plan_id TEXT PRIMARY KEY);
 CREATE TRIGGER IF NOT EXISTS remove_schedule_skip_busy AFTER DELETE ON schedules BEGIN DELETE FROM schedule_skip_busy WHERE plan_id=OLD.id; END;
 CREATE TABLE IF NOT EXISTS schedule_trials(execution TEXT PRIMARY KEY,plan TEXT NOT NULL,at INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS schedule_trials_by_plan ON schedule_trials(plan);
 CREATE TRIGGER IF NOT EXISTS forget_trial_run AFTER UPDATE OF status ON executions WHEN NEW.status='deleted'
 BEGIN DELETE FROM schedule_trials WHERE execution=NEW.id; END;
 CREATE INDEX IF NOT EXISTS schedules_due ON schedules(enabled,next_at);`

type ScheduleInput struct {
	Destination     *PrivateRecipient `json:"destination,omitempty"`
	WorkspaceID     string            `json:"workspaceId,omitempty"`
	SkipIfBusy      bool              `json:"skipIfBusy,omitempty"`
	DefinitionID    string            `json:"definitionId,omitempty"`
	Title           string            `json:"title"`
	Prompt          string            `json:"prompt"`
	NextAt          int64             `json:"nextAt"`
	IntervalMinutes int64             `json:"intervalMinutes"`
}

type Schedule struct {
	ScheduleInput
	ID             string `json:"id"`
	CardKey        string `json:"cardKey,omitempty"`
	Enabled        bool   `json:"enabled"`
	Paused         bool   `json:"paused,omitempty"`
	WorkspaceIssue string `json:"workspaceIssue,omitempty"`
	LastStatus     string `json:"lastStatus,omitempty"`
	LatestTrial    string `json:"latestTrial,omitempty"`
}

var ErrSchedule = errors.New("请填写 1 至 80 字的名称、1 至 16000 字的指令、未来的首次时间，以及有效的重复间隔")

func (r *Registry) CreateSchedule(ctx context.Context, in ScheduleInput, now time.Time) error {
	in.Title, in.Prompt = strings.TrimSpace(in.Title), strings.TrimSpace(in.Prompt)
	if in.NextAt == 0 && in.IntervalMinutes > 0 && in.IntervalMinutes <= 525600 {
		in.NextAt = now.Unix() + in.IntervalMinutes*60
	}
	if in.Title == "" || utf8.RuneCountInString(in.Title) > 80 || (in.DefinitionID == "") == (in.Prompt == "") || utf8.RuneCountInString(in.Prompt) > 16000 || in.NextAt <= now.Unix() || in.NextAt > 253402300799 || in.IntervalMinutes < 0 || in.IntervalMinutes > 525600 {
		return ErrSchedule
	}
	if in.WorkspaceID != "" {
		if _, err := r.SourceWorkspace(ctx, in.WorkspaceID); err != nil {
			return err
		}
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	id := uuid.NewString()
	if in.DefinitionID != "" {
		if _, err := latestDefinition(ctx, tx, in.DefinitionID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schedule_definitions VALUES(?,?)", id, in.DefinitionID); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO schedules(id,title,prompt,next_at,interval_minutes,workspace_id) VALUES(?,?,?,?,?,?)", id, in.Title, in.Prompt, in.NextAt, in.IntervalMinutes, in.WorkspaceID)
	if err != nil {
		return err
	}
	if in.Destination != nil {
		if err = r.setDestination(ctx, tx, id, in.Destination); err != nil {
			return err
		}
	}
	if in.SkipIfBusy && in.IntervalMinutes > 0 {
		if _, err = tx.ExecContext(ctx, "INSERT INTO schedule_skip_busy(plan_id) VALUES(?)", id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (r *Registry) Schedules(ctx context.Context) ([]Schedule, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT COALESCE(dest.bot,''),COALESCE(dest.recipient,''),schedules.id,schedules.workspace_id,schedules.title,schedules.prompt,COALESCE(b.definition_id,''),schedules.next_at,schedules.interval_minutes,(schedules.enabled AND NOT schedules.paused),schedules.paused,COALESCE(c.route,''),EXISTS(SELECT 1 FROM schedule_skip_busy WHERE plan_id=schedules.id),
	 COALESCE((SELECT status FROM executions e WHERE instance=? AND ticket=schedules.id AND NOT EXISTS(SELECT 1 FROM schedule_trials t WHERE t.execution=e.id) ORDER BY rowid DESC LIMIT 1),''),
 COALESCE((SELECT execution FROM schedule_trials WHERE plan=schedules.id ORDER BY rowid DESC LIMIT 1),''),`+privateScheduleWorkspace+`
	 FROM schedules LEFT JOIN schedule_destinations dest ON dest.plan=schedules.id LEFT JOIN schedule_definitions b ON b.schedule_id=schedules.id LEFT JOIN cards c ON schedules.card_id=c.id ORDER BY schedules.enabled DESC,schedules.next_at,schedules.rowid`, ScheduleQueue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		var s Schedule
		var dest PrivateRecipient
		var private bool
		if err := rows.Scan(&dest.Bot, &dest.User, &s.ID, &s.WorkspaceID, &s.Title, &s.Prompt, &s.DefinitionID, &s.NextAt, &s.IntervalMinutes, &s.Enabled, &s.Paused, &s.CardKey, &s.SkipIfBusy, &s.LastStatus, &s.LatestTrial, &private); err != nil {
			return nil, err
		}
		if private {
			s.WorkspaceIssue = ErrScheduleWorkspace.Error()
		}
		if dest.Bot != "" {
			s.Destination = &dest
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

const privateScheduleWorkspace = "(schedules.card_id='' AND EXISTS(SELECT 1 FROM workspaces w WHERE w.id=schedules.workspace_id AND w.origin='default'))"

var ErrScheduleWorkspace = errors.New("计划引用了其他任务的默认工作区，请选择可用工作区新建计划")

var ErrScheduleEnded = errors.New("一次性计划已结束，请新建计划")

func (r *Registry) SetScheduleEnabled(ctx context.Context, id string, enabled bool, now time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var pending, paused, private bool
	var next, minutes int64
	if err := tx.QueryRowContext(ctx, "SELECT enabled,paused,next_at,interval_minutes,"+privateScheduleWorkspace+" FROM schedules WHERE id=?", id).Scan(&pending, &paused, &next, &minutes, &private); err != nil {
		return err
	}
	if enabled && private {
		return ErrScheduleWorkspace
	}
	if !pending || (enabled && paused && minutes == 0 && next <= now.Unix()) {
		return ErrScheduleEnded
	}
	if enabled == !paused {
		return nil
	}
	if enabled && next <= now.Unix() && minutes > 0 {
		step := minutes * 60
		next += ((now.Unix()-next)/step + 1) * step
	}
	if _, err := tx.ExecContext(ctx, "UPDATE schedules SET paused=?,next_at=? WHERE id=?", !enabled, next, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Registry) DeleteSchedule(ctx context.Context, id string) error {
	res, err := r.db.ExecContext(ctx, "DELETE FROM schedules WHERE id=?", id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}

// Claim the due slot, bind the card, allocate a conversation and enqueue its
// first message together. A restart can never see a partially activated plan.
func (r *Registry) ActivateSchedule(ctx context.Context, now time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id string
	err = tx.QueryRowContext(ctx, `SELECT id FROM schedules
	 WHERE enabled AND NOT paused AND next_at<=? AND (card_id='' OR EXISTS(SELECT 1 FROM cards WHERE id=schedules.card_id AND deleting=0))
	 ORDER BY next_at,rowid LIMIT 1`, now.Unix()).Scan(&id)
	if err != nil {
		return err
	}
	if _, err = enqueueSchedule(ctx, tx, id, now, ""); err != nil {
		return err
	}
	return tx.Commit()
}

var ErrManualSchedule = errors.New("只有已启用的周期计划可以立即执行")
var ErrScheduleBusy = errors.New("上次执行尚未完成，当前计划设置为忙时跳过")
var ErrRunRequest = errors.New("请提供有效的执行请求标识")

func (r *Registry) RunScheduleNow(ctx context.Context, id, request string, now time.Time) (ScheduleRunReceipt, error) {
	var receipt ScheduleRunReceipt
	key, err := uuid.Parse(request)
	if err != nil || key == uuid.Nil {
		return receipt, ErrRunRequest
	}
	event := "manual/" + id + "/" + key.String()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return receipt, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, "SELECT id FROM executions WHERE instance=? AND event=?", ScheduleQueue, event).Scan(&receipt.ID)
	if errors.Is(err, sql.ErrNoRows) {
		receipt.ID, err = enqueueSchedule(ctx, tx, id, now, event)
	}
	if err != nil {
		return receipt, err
	}
	err = tx.QueryRowContext(ctx, "SELECT c.route FROM cards c JOIN executions e ON e.card_id=c.id WHERE e.id=? AND c.deleting=0", receipt.ID).Scan(&receipt.CardKey)
	if err != nil {
		return receipt, err
	}
	return receipt, tx.Commit()
}

func enqueueSchedule(ctx context.Context, tx *sql.Tx, id string, now time.Time, event string) (string, error) {
	var title, prompt, cardID, definitionID, workspaceID string
	var due, minutes int64
	var enabled, private bool
	err := tx.QueryRowContext(ctx, `SELECT workspace_id,title,prompt,card_id,next_at,interval_minutes,(enabled AND NOT paused),
	 COALESCE((SELECT definition_id FROM schedule_definitions WHERE schedule_id=schedules.id),''),`+privateScheduleWorkspace+` FROM schedules
	 WHERE id=? AND (card_id='' OR EXISTS(SELECT 1 FROM cards WHERE id=schedules.card_id AND deleting=0))`, id).Scan(&workspaceID, &title, &prompt, &cardID, &due, &minutes, &enabled, &definitionID, &private)
	if err != nil {
		return "", err
	}
	manual := event != ""
	if manual && (!enabled || minutes == 0) {
		return "", ErrManualSchedule
	}
	// An old, not-yet-started plan may reference another task's generated directory.
	// Pause that plan without blocking other due schedules.
	if private {
		if manual {
			return "", errSourceDefault
		}
		_, err := tx.ExecContext(ctx, "UPDATE schedules SET paused=1 WHERE id=?", id)
		return "", err
	}
	next := due
	if manual {
		due = now.Unix()
	} else if minutes > 0 {
		step := minutes * 60
		due += ((now.Unix() - due) / step) * step
		next = due + step
	}
	if minutes > 0 && cardID != "" {
		var skip bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schedule_skip_busy WHERE plan_id=?)
		 AND EXISTS(SELECT 1 FROM executions e WHERE card_id=? AND status IN ('running','queued') AND NOT EXISTS(SELECT 1 FROM schedule_trials WHERE execution=e.id))`, id, cardID).Scan(&skip)
		if err != nil {
			return "", err
		}
		if skip {
			if manual {
				return "", ErrScheduleBusy
			}
			if _, err = tx.ExecContext(ctx, "UPDATE schedules SET next_at=? WHERE id=?", next, id); err != nil {
				return "", err
			}
			return "", nil
		}
	}
	var route string
	var firstAfterTrial bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schedule_trials WHERE plan=?) AND NOT EXISTS(SELECT 1 FROM executions e WHERE instance=? AND ticket=? AND NOT EXISTS(SELECT 1 FROM schedule_trials WHERE execution=e.id))", id, ScheduleQueue, id).Scan(&firstAfterTrial)
	if err != nil {
		return "", err
	}
	if cardID == "" {
		cardID = newScheduleCardID(id)
		route = "agent-" + cardID
		err = createScheduleCard(ctx, tx, cardID, title, workspaceID)
	} else if firstAfterTrial {
		var available bool
		route = "agent-" + cardID
		err = tx.QueryRowContext(ctx, "SELECT EXISTS("+activeConversation+")", cardID, route, route, route, route).Scan(&available)
		if err != nil {
			return "", err
		}
		if !available {
			route = ""
		}
	}
	if route == "" {
		route = "dialog-" + uuid.NewString()
		_, err = tx.ExecContext(ctx, "INSERT INTO conversations(route,card_id,title) VALUES(?,?,?)", route, cardID, time.Unix(due, 0).Format("2006-01-02 15:04 MST"))
	}
	if err != nil {
		return "", err
	}
	execID := uuid.NewString()
	if definitionID != "" {
		d, err := recordDefinition(ctx, tx, definitionID, execID, "schedule", id)
		if err != nil {
			return "", err
		}
		prompt = d.prompt()
	}
	if minutes > 0 {
		prompt = scheduledPrompt(prompt, time.Unix(due, 0))
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO execution_destinations(execution,bot,recipient) SELECT ?,bot,recipient FROM schedule_destinations WHERE plan=?", execID, id)
	if err != nil {
		return "", err
	}
	if !manual {
		event = id + "/" + time.Unix(due, 0).UTC().Format(time.RFC3339)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO executions(id,instance,event,ticket,fingerprint,card_id,route,prompt,callback,delivery)
	 VALUES(?,?,?,?,'',?,?,?,'',CASE WHEN EXISTS(SELECT 1 FROM execution_destinations WHERE execution=?) THEN 'waiting' ELSE 'none' END)`, execID, ScheduleQueue, event, id, cardID, route, prompt, execID)
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, "UPDATE schedules SET card_id=?,enabled=?,next_at=? WHERE id=?", cardID, minutes > 0, next, id)
	if err != nil {
		return "", err
	}
	return execID, nil
}

// Change only future activations. Card ownership and due slots are untouched.
func (r *Registry) SetScheduleDefinition(ctx context.Context, scheduleID, definitionID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := latestDefinition(ctx, tx, definitionID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, "UPDATE schedules SET prompt='' WHERE id=?", scheduleID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO schedule_definitions VALUES(?,?) ON CONFLICT(schedule_id) DO UPDATE SET definition_id=excluded.definition_id", scheduleID, definitionID)
	if err != nil {
		return err
	}
	return tx.Commit()
}
