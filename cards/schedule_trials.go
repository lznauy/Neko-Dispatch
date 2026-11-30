package cards

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

var ErrTrialChanged = errors.New("试跑配置已变化，请重新预览")
var ErrTrialInput = errors.New("请指定有效的模拟时间和试跑请求")

// A new plan's task route is predictable for a read-only workspace preview.
// Plans already bound to a task continue using their original route.
func newScheduleCardID(plan string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("nekodispatch/schedule/"+plan)).String()
}

func createScheduleCard(ctx context.Context, tx *sql.Tx, id, title, workspace string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO cards(id,route,source,title,tags,workspace_id) VALUES(?,?,?,?,'["定时计划"]',?)`, id, "agent-"+id, Dashboard, title, workspace); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO task_origins(card_id,kind) VALUES(?,'schedule')", id)
	return err
}

type TrialReceipt = ScheduleRunReceipt

func scheduledPrompt(prompt string, at time.Time) string {
	return prompt + "\n\n本次计划触发时间：" + at.Format(time.RFC3339)
}

type TrialPreview struct {
	At          int64  `json:"at"`
	LocalTime   string `json:"localTime"`
	Instruction string `json:"instruction"`
	Role        string `json:"role"`
	RolePolicy
	Template      string `json:"template,omitempty"`
	Version       int    `json:"version,omitempty"`
	WorkspacePath string `json:"workspacePath"`
	Revision      string `json:"revision"`
}

type ScheduleRunReceipt struct {
	ID      string `json:"id"`
	CardKey string `json:"cardKey"`
}

type trialPlan struct {
	TrialPreview
	title, workspace string
	card             Card
	unbound          bool
	definition       Definition
}

type WorkspaceResolver func(Card) (string, bool, error)

func loadTrial(ctx context.Context, tx *sql.Tx, id string, at int64, resolve WorkspaceResolver) (trialPlan, error) {
	var t trialPlan
	if at < 1 || at > 253402300799 {
		return t, ErrTrialInput
	}
	if resolve == nil {
		return t, ErrWorkspace
	}
	var cardID, definition string
	err := tx.QueryRowContext(ctx, `SELECT s.title,s.prompt,s.workspace_id,s.card_id,COALESCE(d.definition_id,'') FROM schedules s LEFT JOIN schedule_definitions d ON d.schedule_id=s.id WHERE s.id=?`, id).Scan(&t.title, &t.Instruction, &t.workspace, &cardID, &definition)
	if err != nil {
		return t, err
	}
	t.unbound = cardID == ""
	if t.unbound {
		cardID = newScheduleCardID(id)
		t.card = Card{ID: cardID, Key: "agent-" + cardID, Source: Dashboard}
		if t.workspace != "" {
			var w Workspace
			err = tx.QueryRowContext(ctx, "SELECT id,name,path,origin FROM workspaces WHERE id=?", t.workspace).Scan(&w.ID, &w.Name, &w.Path, &w.Origin)
			if err != nil {
				return t, err
			}
			if w.Origin == "default" {
				return t, errSourceDefault
			}
			t.card.Project = &w
		}
	} else {
		t.card, err = scan(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM "+cardTable+" WHERE cards.id=?", cardID))
		if err != nil {
			return t, err
		}
		if t.card.Deleting {
			return t, ErrDeleted
		}
	}
	t.WorkspacePath, _, err = resolve(t.card)
	if err != nil {
		return t, err
	}
	t.At = at
	when := time.Unix(at, 0)
	t.LocalTime = when.Format(time.RFC3339)
	t.Role = "NekoCode 默认 Agent"
	if definition != "" {
		d, err := latestDefinition(ctx, tx, definition)
		if err != nil {
			return t, err
		}
		t.definition = d
		t.Role, t.Template, t.Version, t.Instruction = d.AgentName, d.Title, d.Version, d.prompt()
		err = tx.QueryRowContext(ctx, "SELECT model,approval,tools,selector FROM role_settings WHERE role_id=?", d.AgentID).Scan(&t.Model, &t.Approval, &t.AllowedTools, &t.Package)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return t, err
		}
	}
	// Detect template or workspace changes between preview and submission.
	data, err := json.Marshal([]any{id, cardID, definition, t.TrialPreview})
	if err != nil {
		return t, err
	}
	sum := sha256.Sum256(data)
	t.Revision = hex.EncodeToString(sum[:])
	return t, nil
}

func (r *Registry) PreviewScheduleTrial(ctx context.Context, plan string, at int64, resolve WorkspaceResolver) (TrialPreview, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return TrialPreview{}, err
	}
	defer tx.Rollback()
	t, err := loadTrial(ctx, tx, plan, at, resolve)
	return t.TrialPreview, err
}

func (r *Registry) RunScheduleTrial(ctx context.Context, plan, request, revision string, at int64, resolve WorkspaceResolver) (TrialReceipt, error) {
	var receipt TrialReceipt
	requestID, err := uuid.Parse(request)
	if err != nil || requestID == uuid.Nil || at < 1 || at > 253402300799 || len(revision) != 64 {
		return receipt, ErrTrialInput
	}
	event := "trial/" + plan + "/" + requestID.String()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return receipt, err
	}
	defer tx.Rollback()
	var previous, status string
	var originalAt int64
	err = tx.QueryRowContext(ctx, `SELECT e.id,COALESCE(c.route,''),e.fingerprint,e.status,COALESCE(t.at,0) FROM executions e LEFT JOIN cards c ON c.id=e.card_id LEFT JOIN schedule_trials t ON t.execution=e.id WHERE e.instance=? AND e.event=?`, ScheduleQueue, event).Scan(&receipt.ID, &receipt.CardKey, &previous, &status, &originalAt)
	if err == nil {
		if status == "deleted" {
			return TrialReceipt{}, ErrDeleted
		}
		if originalAt != at || previous != revision {
			return TrialReceipt{}, ErrConflict
		}
		return receipt, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return receipt, err
	}
	t, err := loadTrial(ctx, tx, plan, at, resolve)
	if err != nil {
		return receipt, err
	}
	if t.Revision != revision {
		return receipt, ErrTrialChanged
	}
	if t.unbound {
		if err = createScheduleCard(ctx, tx, t.card.ID, t.title, t.workspace); err != nil {
			return receipt, err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE schedules SET card_id=? WHERE id=?", t.card.ID, plan); err != nil {
			return receipt, err
		}
	}
	when := time.Unix(at, 0)
	route := "dialog-" + uuid.NewString()
	receipt = TrialReceipt{ID: uuid.NewString(), CardKey: t.card.Key}
	if _, err = tx.ExecContext(ctx, "INSERT INTO conversations(route,card_id,title) VALUES(?,?,?)", route, t.card.ID, "试跑 · "+when.Format("2006-01-02 15:04")); err != nil {
		return receipt, err
	}
	if t.definition.ID != "" {
		if err = pinDefinition(ctx, tx, t.definition, receipt.ID, "trial", plan); err != nil {
			return receipt, err
		}
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO schedule_trials VALUES(?,?,?)", receipt.ID, plan, at); err != nil {
		return receipt, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO executions(id,instance,event,ticket,fingerprint,card_id,route,prompt,callback,delivery)
 VALUES(?,?,?,?,?,?,?,?,'','none')`, receipt.ID, ScheduleQueue, event, plan, revision, t.card.ID, route, scheduledPrompt(t.Instruction, when))
	if err != nil {
		return receipt, err
	}
	return receipt, tx.Commit()
}
