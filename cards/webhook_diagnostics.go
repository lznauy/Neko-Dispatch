package cards

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
)

// The admission transaction consumes this same plan after the read phase.
// A preview releases its read transaction without allocating any identifiers.
type WebhookPlan struct {
	Outcome       string   `json:"outcome"`
	EventType     string   `json:"eventType,omitempty"`
	Instruction   string   `json:"instruction,omitempty"`
	CardKey       string   `json:"cardKey,omitempty"`
	CardTitle     string   `json:"cardTitle,omitempty"`
	Conversation  string   `json:"conversation,omitempty"`
	WorkspaceName string   `json:"workspaceName,omitempty"`
	WorkspacePath string   `json:"workspacePath,omitempty"`
	Rule          string   `json:"rule,omitempty"`
	Template      string   `json:"template,omitempty"`
	Version       int      `json:"version,omitempty"`
	Agent         string   `json:"agent,omitempty"`
	ExecutionID   string   `json:"executionId,omitempty"`
	Expected      []string `json:"expected,omitempty"`
	cardID, hash  string
	definition    *Definition
	previous      Execution
}

type AdmissionError struct {
	Outcome string
	Cause   error
}

func (e *AdmissionError) Error() string { return e.Cause.Error() }
func (e *AdmissionError) Unwrap() error { return e.Cause }
func planEvent(ctx context.Context, tx *sql.Tx, instance, event, subject, identity, workspace string, rule WebhookRoute) (WebhookPlan, error) {
	var p WebhookPlan
	p.hash = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%d:%s%s", len(subject), subject, identity))))
	var id, oldHash string
	err := tx.QueryRowContext(ctx, "SELECT e.id,e.fingerprint,COALESCE(c.route,'') FROM executions e LEFT JOIN cards c ON c.id=e.card_id AND c.deleting=0 WHERE e.instance=? AND e.event=?", instance, event).Scan(&id, &oldHash, &p.CardKey)
	switch {
	case err == nil:
		p.previous, err = scanExecution(tx.QueryRowContext(ctx, "SELECT "+executionColumns+" FROM executions WHERE id=?", id))
		if err != nil {
			return p, err
		}
		if p.previous.Status == "deleted" {
			p.Outcome = "deleted"
			return p, ErrDeleted
		}
		if oldHash != p.hash {
			p.Outcome = "id_conflict"
			return p, ErrConflict
		}
		p.Outcome = "duplicate"
		p.ExecutionID = id
		return p, nil
	case !errors.Is(err, sql.ErrNoRows):
		return p, err
	}
	if !rule.Matched {
		p.Outcome = "unmatched"
		return p, ErrUnmatchedEvent
	}
	p.Rule = rule.EventType
	var original, workspaceID string
	var deleting bool
	err = tx.QueryRowContext(ctx, `SELECT c.route,c.id,c.title,c.deleting,t.workspace,c.workspace_id FROM tickets t JOIN cards c ON c.id=t.card_id WHERE t.instance=? AND t.ticket=?`, instance, subject).Scan(&p.CardKey, &p.cardID, &p.CardTitle, &deleting, &original, &workspaceID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		p.Conversation = "initial"
		p.CardTitle = subject
		workspaceID = rule.WorkspaceID
	case err != nil:
		return p, err
	case deleting:
		p.Outcome = "deleting"
		return p, ErrConflict
	case original != workspace:
		p.Outcome = "workspace_changed"
		return p, ErrConflict
	case rule.NewConversation:
		p.Conversation = "new"
	default:
		p.Conversation = "continue"
	}
	if workspaceID != "" {
		var origin string
		err = tx.QueryRowContext(ctx, "SELECT name,path,origin FROM workspaces WHERE id=?", workspaceID).Scan(&p.WorkspaceName, &p.WorkspacePath, &origin)
		if errors.Is(err, sql.ErrNoRows) {
			p.Outcome = "workspace_missing"
			return p, ErrWorkspace
		}
		if err != nil {
			return p, err
		}
		if p.Conversation == "initial" && origin == "default" {
			p.Outcome = "workspace_unavailable"
			return p, errSourceDefault
		}
	} else {
		p.WorkspacePath = workspace
		if p.CardKey != "" {
			p.WorkspacePath = filepath.Join(workspace, p.CardKey)
		}
	}
	if rule.DefinitionID != "" {
		d, err := latestDefinition(ctx, tx, rule.DefinitionID)
		if errors.Is(err, sql.ErrNoRows) {
			p.Outcome = "template_missing"
			return p, err
		}
		if err != nil {
			return p, err
		}
		p.definition = &d
		p.Template = d.Title
		p.Version = d.Version
		p.Agent = d.AgentName
		p.Instruction = d.Instruction
	}
	p.Outcome = "accepted"
	return p, nil
}

func (r *Registry) PreviewWebhook(ctx context.Context, instance, event, subject, identity, workspace string, rule WebhookRoute) (WebhookPlan, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return WebhookPlan{}, err
	}
	defer tx.Rollback()
	p, err := planEvent(ctx, tx, instance, event, subject, identity, workspace, rule)
	// Known business outcomes are the answer to a preview request.
	if p.Outcome != "" {
		return p, nil
	}
	return p, err
}

// Request bodies, headers, tokens and reply contents are never part of a receipt.
const hookReceiptSchema = `
CREATE TABLE IF NOT EXISTS webhook_receipts(
 id INTEGER PRIMARY KEY, instance TEXT NOT NULL, at INTEGER NOT NULL, event TEXT NOT NULL,
 kind TEXT NOT NULL, subject TEXT NOT NULL, outcome TEXT NOT NULL, code INTEGER NOT NULL, execution_id TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS webhook_receipts_by_source ON webhook_receipts(instance,id);
CREATE TRIGGER IF NOT EXISTS bound_webhook_receipts AFTER INSERT ON webhook_receipts BEGIN
 DELETE FROM webhook_receipts WHERE instance=NEW.instance AND id <=
 (SELECT id FROM webhook_receipts WHERE instance=NEW.instance ORDER BY id DESC LIMIT 1 OFFSET 500);
END;
`

type WebhookReceipt struct {
	At          int64  `json:"at"`
	Event       string `json:"event,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Subject     string `json:"subject,omitempty"`
	Outcome     string `json:"outcome"`
	Code        int    `json:"code"`
	ExecutionID string `json:"executionId,omitempty"`
	CardKey     string `json:"cardKey,omitempty"`
}

func (r *Registry) RecordWebhook(ctx context.Context, instance string, v WebhookReceipt) error {
	_, err := r.db.ExecContext(ctx, "INSERT INTO webhook_receipts(instance,at,event,kind,subject,outcome,code,execution_id) VALUES(?,?,?,?,?,?,?,?)", instance, v.At, v.Event, v.Kind, v.Subject, v.Outcome, v.Code, v.ExecutionID)
	return err
}
func (r *Registry) RecentWebhooks(ctx context.Context, instance string) ([]WebhookReceipt, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT h.at,h.event,h.kind,h.subject,h.outcome,h.code,COALESCE(c.route,''),CASE WHEN c.route IS NOT NULL THEN e.id ELSE '' END FROM webhook_receipts h LEFT JOIN executions e ON e.id=h.execution_id AND e.instance=h.instance LEFT JOIN cards c ON c.id=e.card_id AND c.deleting=0 WHERE h.instance=? ORDER BY h.id DESC LIMIT 500`, instance)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WebhookReceipt{}
	for rows.Next() {
		var v WebhookReceipt
		if err := rows.Scan(&v.At, &v.Event, &v.Kind, &v.Subject, &v.Outcome, &v.Code, &v.CardKey, &v.ExecutionID); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
