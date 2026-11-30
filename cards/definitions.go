package cards

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const definitionSchema = `
CREATE TABLE IF NOT EXISTS agent_roles(id TEXT PRIMARY KEY,name TEXT NOT NULL UNIQUE,instruction TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS role_policies(role_id TEXT PRIMARY KEY,model TEXT NOT NULL,approval TEXT NOT NULL,tools TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS role_packages(role_id TEXT PRIMARY KEY,selector TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS conversation_roles(route TEXT PRIMARY KEY,card_id TEXT NOT NULL,role_id TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS conversation_roles_by_role ON conversation_roles(role_id);
CREATE TRIGGER IF NOT EXISTS forget_card_roles AFTER DELETE ON cards BEGIN DELETE FROM conversation_roles WHERE card_id=OLD.id; END;
CREATE TRIGGER IF NOT EXISTS forget_conversation_role AFTER DELETE ON conversations BEGIN DELETE FROM conversation_roles WHERE route=OLD.route AND card_id=OLD.card_id; END;
CREATE TABLE IF NOT EXISTS conversation_role_packages(route TEXT PRIMARY KEY,card_id TEXT NOT NULL,selector TEXT NOT NULL,model TEXT NOT NULL,approval TEXT NOT NULL,tools TEXT NOT NULL);
CREATE TRIGGER IF NOT EXISTS forget_card_role_packages AFTER DELETE ON cards BEGIN DELETE FROM conversation_role_packages WHERE card_id=OLD.id; END;
CREATE TRIGGER IF NOT EXISTS forget_conversation_role_package AFTER DELETE ON conversations BEGIN DELETE FROM conversation_role_packages WHERE route=OLD.route AND card_id=OLD.card_id; END;
DELETE FROM conversation_role_packages WHERE EXISTS(SELECT 1 FROM conversations c WHERE c.route=conversation_role_packages.route AND c.card_id=conversation_role_packages.card_id AND c.title='');
CREATE VIEW IF NOT EXISTS role_settings AS SELECT p.*,COALESCE(n.selector,'') AS selector
 FROM role_policies p LEFT JOIN role_packages n ON n.role_id=p.role_id;
INSERT OR IGNORE INTO agent_roles VALUES('default','NekoCode 默认 Agent','');
CREATE TABLE IF NOT EXISTS task_definitions(id TEXT NOT NULL,version INTEGER NOT NULL,title TEXT NOT NULL,
 instruction TEXT NOT NULL,agent_id TEXT NOT NULL,PRIMARY KEY(id,version));
CREATE TABLE IF NOT EXISTS schedule_definitions(schedule_id TEXT PRIMARY KEY,definition_id TEXT NOT NULL);
CREATE TRIGGER IF NOT EXISTS remove_schedule_definition AFTER DELETE ON schedules BEGIN DELETE FROM schedule_definitions WHERE schedule_id=OLD.id; END;
CREATE TABLE IF NOT EXISTS definition_runs(execution_id TEXT PRIMARY KEY,definition_id TEXT NOT NULL,version INTEGER NOT NULL,
 trigger_kind TEXT NOT NULL,trigger_id TEXT NOT NULL,created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS runs_by_definition ON definition_runs(definition_id,created_at DESC);
CREATE TABLE IF NOT EXISTS manual_tasks(definition_id TEXT PRIMARY KEY,card_id TEXT NOT NULL);
CREATE TRIGGER IF NOT EXISTS remove_manual_task AFTER DELETE ON cards BEGIN DELETE FROM manual_tasks WHERE card_id=OLD.id; END;
`

var ErrDefinition = errors.New("请检查任务定义名称、指令和 Agent 角色")
var ErrVersion = errors.New("任务定义已更新，请刷新后重新编辑")

type AgentRole struct {
	InUse bool `json:"inUse,omitempty"`
	RolePolicy
	ID          string `json:"id"`
	Name        string `json:"name"`
	Instruction string `json:"instruction"`
}
type Definition struct {
	ID               string `json:"id"`
	Version          int    `json:"version"`
	Title            string `json:"title"`
	Instruction      string `json:"instruction"`
	AgentID          string `json:"agentId"`
	AgentName        string `json:"agentName"`
	AgentInstruction string `json:"agentInstruction"`
}
type DefinitionRun struct {
	Definition
	CardKey     string `json:"cardKey,omitempty"`
	ExecutionID string `json:"executionId"`
	Trigger     string `json:"trigger"`
	TriggerID   string `json:"triggerId"`
	Route       string `json:"route"`
	Status      string `json:"status"`
	At          int64  `json:"at"`
	Cursor      int64  `json:"cursor"`
}
type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const definitionSelect = `SELECT d.id,d.version,d.title,d.instruction,d.agent_id,a.name,a.instruction FROM task_definitions d JOIN agent_roles a ON a.id=d.agent_id`

func latestDefinition(ctx context.Context, q rowQuerier, id string) (Definition, error) {
	var d Definition
	err := q.QueryRowContext(ctx, definitionSelect+" WHERE d.id=? ORDER BY d.version DESC LIMIT 1", id).Scan(&d.ID, &d.Version, &d.Title, &d.Instruction, &d.AgentID, &d.AgentName, &d.AgentInstruction)
	return d, err
}
func (r *Registry) Definition(ctx context.Context, id string) (Definition, error) {
	return latestDefinition(ctx, r.db, id)
}

// Chat messages follow the authenticated connection and keep their normal IM
// delivery path. Select one revision and its immutable role on receipt.
func (r *Registry) ChatTemplate(ctx context.Context, id string) (string, RolePolicy, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", RolePolicy{}, err
	}
	defer tx.Rollback()
	d, err := latestDefinition(ctx, tx, id)
	if err != nil {
		return "", RolePolicy{}, err
	}
	var p RolePolicy
	err = tx.QueryRowContext(ctx, "SELECT model,approval,tools,selector FROM role_settings WHERE role_id=?", d.AgentID).Scan(&p.Model, &p.Approval, &p.AllowedTools, &p.Package)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return d.prompt(), p, err
}

func (r *Registry) Definitions(ctx context.Context) ([]Definition, error) {
	rows, err := r.db.QueryContext(ctx, definitionSelect+" WHERE d.version=(SELECT MAX(version) FROM task_definitions WHERE id=d.id) ORDER BY d.title,d.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Definition{}
	for rows.Next() {
		var d Definition
		if err := rows.Scan(&d.ID, &d.Version, &d.Title, &d.Instruction, &d.AgentID, &d.AgentName, &d.AgentInstruction); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

const roleInUse = `(a.id='default' OR EXISTS(SELECT 1 FROM task_definitions d WHERE d.agent_id=a.id)
 OR EXISTS(SELECT 1 FROM execution_handoffs h WHERE h.role_id=a.id) OR EXISTS(SELECT 1 FROM conversation_roles cr WHERE cr.role_id=a.id))`

func (r *Registry) Roles(ctx context.Context) ([]AgentRole, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT "+roleInUse+",a.id,a.name,a.instruction,COALESCE(p.model,''),COALESCE(p.approval,''),COALESCE(p.tools,''),COALESCE(p.selector,'') FROM agent_roles a LEFT JOIN role_settings p ON p.role_id=a.id ORDER BY a.id!='default',name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentRole{}
	for rows.Next() {
		var a AgentRole
		if err := rows.Scan(&a.InUse, &a.ID, &a.Name, &a.Instruction, &a.Model, &a.Approval, &a.AllowedTools, &a.Package); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
func validText(s string, limit int) bool { return s != "" && utf8.RuneCountInString(s) <= limit }
func (r *Registry) CreateRole(ctx context.Context, name, instruction string) (AgentRole, error) {
	return r.CreateRoleWithPolicy(ctx, name, instruction, RolePolicy{})
}

func (r *Registry) CreateRoleWithPolicy(ctx context.Context, name, instruction string, policy RolePolicy) (AgentRole, error) {
	return r.SaveRole(ctx, "", name, instruction, policy)
}

var ErrRoleInUse = errors.New("默认角色或已被对话、模板、交接记录引用的角色受保护，请新建角色")

func removeUnusedRole(ctx context.Context, tx *sql.Tx, id string) error {
	var used bool
	if err := tx.QueryRowContext(ctx, "SELECT "+roleInUse+" FROM agent_roles a WHERE a.id=?", id).Scan(&used); err != nil {
		return err
	}
	if used {
		return ErrRoleInUse
	}
	for _, stmt := range []string{"DELETE FROM role_packages WHERE role_id=?", "DELETE FROM role_policies WHERE role_id=?", "DELETE FROM agent_roles WHERE id=?"} {
		if _, err := tx.ExecContext(ctx, stmt, id); err != nil {
			return err
		}
	}
	return nil
}

// RemoveUserPackage keeps a referenced package available to its existing consumers.
func (r *Registry) RemoveUserPackage(ctx context.Context, selector string, remove func() error) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var used bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM role_packages p JOIN agent_roles a ON a.id=p.role_id
	WHERE p.selector=? AND (a.id!=p.selector OR `+roleInUse+`)) OR EXISTS(SELECT 1 FROM conversation_role_packages WHERE selector=?)`, selector, selector).Scan(&used)
	if err != nil {
		return err
	}
	if used {
		return errors.New("此角色仍被运行配置、对话、模板或交接记录引用，无法删除")
	}
	if err = removeUnusedRole(ctx, tx, selector); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := remove(); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Registry) DeleteRole(ctx context.Context, id string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := removeUnusedRole(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Registry) SaveRole(ctx context.Context, id, name, instruction string, policy RolePolicy) (AgentRole, error) {
	a := AgentRole{ID: id, Name: strings.TrimSpace(name), Instruction: strings.TrimSpace(instruction)}
	if !validText(a.Name, 80) || (a.Instruction == "" && policy.Package == "" || utf8.RuneCountInString(a.Instruction) > 4000) {
		return a, ErrDefinition
	}
	normalized, err := policy.normalize()
	if err != nil {
		return a, err
	}
	if strings.HasPrefix(normalized.Package, "project/") {
		return a, fmt.Errorf("%w：全局运行配置不能绑定工作区角色", ErrDefinition)
	}
	if roleSelector.MatchString(id) && normalized.Package != id {
		return a, fmt.Errorf("%w：原生角色的包标识不能更改", ErrDefinition)
	}
	a.RolePolicy = normalized
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return a, err
	}
	defer tx.Rollback()
	if err := r.checkMainPackage(ctx, normalized.Package); err != nil {
		return a, err
	}
	if id == "" {
		a.ID = uuid.NewString()
	} else if err := removeUnusedRole(ctx, tx, id); err != nil {
		return a, err
	}
	res, err := tx.ExecContext(ctx, "INSERT INTO agent_roles VALUES(?,?,?) ON CONFLICT(name) DO NOTHING", a.ID, a.Name, a.Instruction)
	if err != nil {
		return a, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return a, err
	}
	if n == 0 {
		return a, ErrConflict
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO role_policies VALUES(?,?,?,?)", a.ID, a.Model, a.Approval, a.AllowedTools); err != nil {
		return a, err
	}
	if a.Package != "" {
		if _, err = tx.ExecContext(ctx, "INSERT INTO role_packages(role_id,selector) VALUES(?,?)", a.ID, a.Package); err != nil {
			return a, err
		}
	}
	return a, tx.Commit()
}

// Earlier editors could change the package behind an ID such as user/reader.
// Give those presets independent identities while preserving their consumers.
func migrateRedirectedRoles(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query("SELECT a.id FROM agent_roles a LEFT JOIN role_packages p ON p.role_id=a.id WHERE a.id LIKE '%/%' AND COALESCE(p.selector,'')<>a.id")
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		if roleSelector.MatchString(id) {
			ids = append(ids, id)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range ids {
		newID := uuid.NewString()
		for _, stmt := range []string{
			"UPDATE agent_roles SET id=? WHERE id=?",
			"UPDATE role_policies SET role_id=? WHERE role_id=?",
			"UPDATE role_packages SET role_id=? WHERE role_id=?",
			"UPDATE conversation_roles SET role_id=? WHERE role_id=?",
			"UPDATE task_definitions SET agent_id=? WHERE agent_id=?",
			"UPDATE execution_handoffs SET role_id=? WHERE role_id=?",
		} {
			if _, err := tx.Exec(stmt, newID, id); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func ensurePackageRole(ctx context.Context, tx *sql.Tx, selector string) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM agent_roles WHERE id=?)", selector).Scan(&exists); err != nil || exists {
		return err
	}
	_, name, _ := strings.Cut(selector, "/")
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_roles(id,name,instruction) VALUES(?,CASE
		WHEN NOT EXISTS(SELECT 1 FROM agent_roles WHERE name=?) THEN ?
		WHEN NOT EXISTS(SELECT 1 FROM agent_roles WHERE name=?) THEN ?
		ELSE ? END,'')`, selector, name, name, selector, selector, selector+" · "+uuid.NewString()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO role_policies VALUES(?,'','','')", selector); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO role_packages VALUES(?,?)", selector, selector)
	return err
}

func (r *Registry) SaveDefinition(ctx context.Context, id string, expected int, title, instruction, agent string) (Definition, error) {
	title, instruction = strings.TrimSpace(title), strings.TrimSpace(instruction)
	if !validText(title, 80) || !validText(instruction, 16000) {
		return Definition{}, ErrDefinition
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Definition{}, err
	}
	defer tx.Rollback()
	// Native selectors can be chosen directly. Materialize their default settings
	// in the same transaction as the template so a cancelled or failed save leaves no role.
	if roleSelector.MatchString(agent) {
		if err := ensurePackageRole(ctx, tx, agent); err != nil {
			return Definition{}, err
		}
	}
	var selector string
	err = tx.QueryRowContext(ctx, "SELECT COALESCE(p.selector,'') FROM agent_roles a LEFT JOIN role_packages p ON p.role_id=a.id WHERE a.id=?", agent).Scan(&selector)
	if errors.Is(err, sql.ErrNoRows) {
		return Definition{}, ErrDefinition
	}
	if err != nil {
		return Definition{}, err
	}
	if strings.HasPrefix(selector, "project/") {
		return Definition{}, errors.Join(ErrDefinition, errors.New("任务模板只能使用全局可用的角色，请重新选择执行角色"))
	}
	if err := r.checkMainPackage(ctx, selector); err != nil {
		return Definition{}, err
	}
	if id == "" {
		id = uuid.NewString()
		expected = 0
	} else {
		d, err := latestDefinition(ctx, tx, id)
		if err != nil {
			return Definition{}, err
		}
		if d.Version != expected {
			return Definition{}, ErrVersion
		}
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO task_definitions VALUES(?,?,?,?,?)", id, expected+1, title, instruction, agent)
	if err != nil {
		return Definition{}, err
	}
	d, err := latestDefinition(ctx, tx, id)
	if err != nil {
		return d, err
	}
	return d, tx.Commit()
}

// Pin the latest immutable revision in the same transaction that queues the input.
func recordDefinition(ctx context.Context, tx *sql.Tx, id, executionID, kind, trigger string) (Definition, error) {
	d, err := latestDefinition(ctx, tx, id)
	if err != nil {
		return d, err
	}
	return d, pinDefinition(ctx, tx, d, executionID, kind, trigger)
}
func pinDefinition(ctx context.Context, tx *sql.Tx, d Definition, executionID, kind, trigger string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO definition_runs VALUES(?,?,?,?,?,?)", executionID, d.ID, d.Version, kind, trigger, time.Now().Unix())
	return err
}
func (d Definition) prompt() string {
	if d.AgentInstruction == "" {
		return d.Instruction
	}
	return "角色：" + d.AgentName + "\n" + d.AgentInstruction + "\n\n任务指令：\n" + d.Instruction
}
func (r *Registry) RunDefinition(ctx context.Context, id, requestID string) (string, error) {
	if _, err := uuid.Parse(requestID); err != nil {
		return "", ErrDefinition
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	event := "manual/" + id + "/" + requestID
	var execID string
	err = tx.QueryRowContext(ctx, "SELECT id FROM executions WHERE instance=? AND event=?", ScheduleQueue, event).Scan(&execID)
	if err == nil {
		return execID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	execID = uuid.NewString()
	d, err := recordDefinition(ctx, tx, id, execID, "manual", id)
	if err != nil {
		return "", err
	}
	var cardID string
	var deleting bool
	err = tx.QueryRowContext(ctx, "SELECT c.id,c.deleting FROM manual_tasks m JOIN cards c ON c.id=m.card_id WHERE m.definition_id=?", id).Scan(&cardID, &deleting)
	var route string
	switch {
	case errors.Is(err, sql.ErrNoRows):
		cardID = uuid.NewString()
		route = "agent-" + cardID
		if _, err = tx.ExecContext(ctx, "INSERT INTO cards(id,route,source,title) VALUES(?,?,?,?)", cardID, route, Dashboard, d.Title); err == nil {
			_, err = tx.ExecContext(ctx, "INSERT INTO manual_tasks VALUES(?,?)", id, cardID)
		}
	case err == nil && deleting:
		return "", ErrDeleted
	case err == nil:
		route = "dialog-" + uuid.NewString()
		_, err = tx.ExecContext(ctx, "INSERT INTO conversations(route,card_id,title) VALUES(?,?,?)", route, cardID, time.Now().Format("2006-01-02 15:04:05"))
	}
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO executions(id,instance,event,ticket,fingerprint,card_id,route,prompt,callback,delivery) VALUES(?,?,?,?,'',?,?,?,'','none')`, execID, ScheduleQueue, event, id, cardID, route, d.prompt())
	if err != nil {
		return "", err
	}
	return execID, tx.Commit()
}
func (r *Registry) DefinitionRuns(ctx context.Context, id string, before int64) ([]DefinitionRun, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT d.id,d.version,d.title,d.instruction,d.agent_id,a.name,a.instruction,e.id,r.trigger_kind,r.trigger_id,
 CASE WHEN (c.route=e.route OR conv.route IS NOT NULL) AND COALESCE(conv.title,'initial')<>'' THEN e.route ELSE '' END,
 e.status,r.created_at,r.rowid,COALESCE(c.route,'')
 FROM definition_runs r JOIN executions e ON e.id=r.execution_id JOIN task_definitions d ON d.id=r.definition_id AND d.version=r.version JOIN agent_roles a ON a.id=d.agent_id
 LEFT JOIN cards c ON c.id=e.card_id LEFT JOIN conversations conv ON conv.route=e.route AND conv.card_id=e.card_id
 WHERE d.id=? AND (?=0 OR r.rowid<?) ORDER BY r.rowid DESC LIMIT 30`, id, before, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DefinitionRun{}
	for rows.Next() {
		var d DefinitionRun
		if err := rows.Scan(&d.ID, &d.Version, &d.Title, &d.Instruction, &d.AgentID, &d.AgentName, &d.AgentInstruction, &d.ExecutionID, &d.Trigger, &d.TriggerID, &d.Route, &d.Status, &d.At, &d.Cursor, &d.CardKey); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
