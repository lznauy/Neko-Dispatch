package cards

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Keep internal handoff IDs and results out of externally authenticated source lookups.
const HandoffQueue = "$handoff"
const MaxHandoffBytes = 1 << 20

const handoffSchema = `
CREATE TABLE IF NOT EXISTS execution_handoffs(
 execution_id TEXT PRIMARY KEY, parent_id TEXT NOT NULL, route TEXT NOT NULL UNIQUE, role_id TEXT NOT NULL,
 note TEXT NOT NULL, files TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS handoffs_by_parent ON execution_handoffs(parent_id);
CREATE TRIGGER IF NOT EXISTS forget_handoff AFTER UPDATE OF status ON executions WHEN NEW.status='deleted'
 BEGIN DELETE FROM execution_handoffs WHERE execution_id=NEW.id; END;
`

var ErrHandoff = errors.New("请确认接手角色和交接内容，补充要求最多 4000 字")
var ErrHandoffSize = errors.New("交接正文和选中文件合计最多 1 MiB，请减少交接内容")

type HandoffInput struct {
	CardID    string   `json:"cardId"`
	RoleID    string   `json:"roleId"`
	RequestID string   `json:"requestId"`
	Note      string   `json:"note"`
	FileIDs   []string `json:"fileIds"`
}
type HandoffFile struct {
	ID   string `json:"id"`
	Path string `json:"path"`
	Body string `json:"-"`
}
type HandoffReceipt struct {
	ID    string `json:"executionId"`
	Route string `json:"conversationKey"`
}

func (in *HandoffInput) Normalize() error {
	id, err := uuid.Parse(in.RequestID)
	in.Note = strings.TrimSpace(in.Note)
	if err != nil || id == uuid.Nil || in.CardID == "" || in.RoleID == "" || utf8.RuneCountInString(in.Note) > 4000 {
		return ErrHandoff
	}
	in.RequestID = id.String()
	in.FileIDs = slices.Clone(in.FileIDs)
	slices.Sort(in.FileIDs)
	in.FileIDs = slices.Compact(in.FileIDs)
	for _, id := range in.FileIDs {
		if len(id) != 64 {
			return ErrHandoff
		}
		if _, err := hex.DecodeString(id); err != nil {
			return ErrHandoff
		}
	}
	return nil
}

// Check the receipt before resolving file bytes: a lost response can be retried after the recording was pruned.
func existingHandoff(ctx context.Context, q rowQuerier, parent string, in HandoffInput) (HandoffReceipt, bool, error) {
	var receipt HandoffReceipt
	var fingerprint, cardID, status string
	err := q.QueryRowContext(ctx, "SELECT id,route,fingerprint,card_id,status FROM executions WHERE instance=? AND event=?", HandoffQueue, in.RequestID).Scan(&receipt.ID, &receipt.Route, &fingerprint, &cardID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return receipt, false, nil
	}
	if err != nil {
		return receipt, false, err
	}
	if status == "deleted" || cardID != in.CardID || fingerprint != in.fingerprint(parent) {
		return HandoffReceipt{}, false, ErrConflict
	}
	return receipt, true, nil
}
func (in HandoffInput) fingerprint(parent string) string {
	fields := append([]string{parent, in.CardID, in.RoleID, in.Note}, in.FileIDs...)
	data, _ := json.Marshal(fields)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
func (r *Registry) ExistingHandoff(ctx context.Context, parent string, in HandoffInput) (HandoffReceipt, bool, error) {
	return existingHandoff(ctx, r.db, parent, in)
}

// Create the new conversation, frozen input and relationship in the same transaction.
func (r *Registry) Handoff(ctx context.Context, parent string, in HandoffInput, files []HandoffFile, role AgentRole) (HandoffReceipt, error) {
	var receipt HandoffReceipt
	if err := in.Normalize(); err != nil {
		return receipt, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return receipt, err
	}
	defer tx.Rollback()
	if old, ok, err := existingHandoff(ctx, tx, parent, in); err != nil || ok {
		return old, err
	}
	var body string
	err = tx.QueryRowContext(ctx, `SELECT e.result FROM executions e JOIN cards c ON c.id=e.card_id WHERE e.id=? AND c.id=? AND c.deleting=0 AND e.status='completed' AND c.source IN ('dashboard','external')`, parent, in.CardID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return receipt, ErrConflict
	}
	if err != nil {
		return receipt, err
	}
	if role.ID != in.RoleID && !(in.RoleID == "default" && role.ID == "") {
		return receipt, ErrHandoff
	}
	if err := r.checkMainPackage(ctx, role.Package); err != nil {
		return receipt, err
	}
	if roleSelector.MatchString(in.RoleID) {
		if err := ensurePackageRole(ctx, tx, in.RoleID); err != nil {
			return receipt, err
		}
	}
	var name, instruction string
	err = tx.QueryRowContext(ctx, "SELECT a.name,a.instruction FROM "+manualRoleTables+" WHERE a.id=? AND COALESCE(p.selector,'')=?", in.RoleID, role.Package).Scan(&name, &instruction)
	if errors.Is(err, sql.ErrNoRows) {
		return receipt, ErrHandoff
	}
	if err != nil {
		return receipt, err
	}
	if len(files) != len(in.FileIDs) || (strings.TrimSpace(body) == "" && len(files) == 0) {
		return receipt, ErrHandoff
	}
	if len(body) > MaxHandoffBytes {
		return receipt, ErrHandoffSize
	}
	var draft strings.Builder
	draft.WriteString("根据交接材料完成下一步工作，给出处理结果。")
	if in.Note != "" {
		draft.WriteString("\n本次要求：\n" + in.Note)
	}
	draft.WriteString("\n\n上一次执行的结果：\n" + body)
	for i, f := range files {
		if f.ID != in.FileIDs[i] {
			return receipt, ErrHandoff
		}
		if draft.Len()+len(f.Body) > MaxHandoffBytes {
			return receipt, ErrHandoffSize
		}
		fmt.Fprintf(&draft, "\n\n交接文件（写入版本）：%s\n%s", f.Path, f.Body)
	}
	prompt := (Definition{AgentName: name, AgentInstruction: instruction, Instruction: draft.String()}).prompt()
	if len(prompt) > MaxHandoffBytes {
		return receipt, ErrHandoffSize
	}
	manifest, err := json.Marshal(files)
	if err != nil {
		return receipt, err
	}
	receipt = HandoffReceipt{ID: uuid.NewString(), Route: "dialog-" + uuid.NewString()}
	if _, err = tx.ExecContext(ctx, "INSERT INTO conversations(route,card_id,title) VALUES(?,?,?)", receipt.Route, in.CardID, "交接 · "+name); err != nil {
		return receipt, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO executions(id,instance,event,ticket,fingerprint,card_id,route,prompt,callback,delivery) VALUES(?,?,?,'',?,?,?,?,'','none')`, receipt.ID, HandoffQueue, in.RequestID, in.fingerprint(parent), in.CardID, receipt.Route, prompt); err != nil {
		return receipt, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO execution_handoffs(execution_id,parent_id,route,role_id,note,files) VALUES(?,?,?,?,?,?)", receipt.ID, parent, receipt.Route, in.RoleID, in.Note, string(manifest)); err != nil {
		return receipt, err
	}
	return receipt, tx.Commit()
}

type HandoffLink struct {
	ID     string `json:"id"`
	Role   string `json:"role"`
	Status string `json:"status"`
}
type HandoffInfo struct {
	Parent   string        `json:"parent,omitempty"`
	Note     string        `json:"note,omitempty"`
	Files    []HandoffFile `json:"files,omitempty"`
	Children []HandoffLink `json:"children,omitempty"`
}

func (r *Registry) HandoffInfo(ctx context.Context, e ExecutionResult) (HandoffInfo, error) {
	var info HandoffInfo
	if e.Source == "handoff" {
		var manifest string
		err := r.db.QueryRowContext(ctx, "SELECT parent_id,note,files FROM execution_handoffs WHERE execution_id=?", e.ID).Scan(&info.Parent, &info.Note, &manifest)
		if err != nil {
			return info, err
		}
		if err = json.Unmarshal([]byte(manifest), &info.Files); err != nil {
			return info, err
		}
	}
	rows, err := r.db.QueryContext(ctx, `SELECT e.id,a.name,e.status FROM execution_handoffs h JOIN executions e ON e.id=h.execution_id JOIN agent_roles a ON a.id=h.role_id WHERE h.parent_id=? AND e.card_id=? AND e.status<>'deleted' ORDER BY e.rowid`, e.ID, e.CardID)
	if err != nil {
		return info, err
	}
	defer rows.Close()
	for rows.Next() {
		var child HandoffLink
		if err := rows.Scan(&child.ID, &child.Role, &child.Status); err != nil {
			return info, err
		}
		info.Children = append(info.Children, child)
	}
	return info, rows.Err()
}

type HandoffConversation struct {
	RolePolicy
	ExecutionID string
	Status      string
}

func (h HandoffConversation) Waiting() bool { return h.Status == "queued" || h.Status == "running" }
func (r *Registry) HandoffConversation(ctx context.Context, key, cardID string) (HandoffConversation, error) {
	var h HandoffConversation
	err := r.db.QueryRowContext(ctx, `SELECT e.id,e.status,COALESCE(p.model,''),COALESCE(p.approval,''),COALESCE(p.tools,''),COALESCE(p.selector,'') FROM execution_handoffs h JOIN executions e ON e.id=h.execution_id LEFT JOIN role_settings p ON p.role_id=h.role_id WHERE h.route=? AND e.card_id=?`, key, cardID).Scan(&h.ExecutionID, &h.Status, &h.Model, &h.Approval, &h.AllowedTools, &h.Package)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return h, err
}
