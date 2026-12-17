// Package cards keeps durable agent identities separately from the rebuildable observation index.
package cards

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

const WeCom = "wecom"
const Dashboard = "dashboard"

type Card struct {
	ID           string            `json:"id"`
	Key          string            `json:"key"`
	Source       string            `json:"source"`
	Origin       string            `json:"origin,omitempty"`
	Project      *Workspace        `json:"workspace,omitempty"`
	LegacyCWD    string            `json:"-"`
	Workspace    string            `json:"-"`
	Instance     string            `json:"instance,omitempty"`
	BotID        string            `json:"botId,omitempty"`
	Target       string            `json:"target,omitempty"`
	ChatType     string            `json:"chatType,omitempty"`
	Tags         []string          `json:"tags,omitempty"`
	SourceTags   map[string]string `json:"sourceTags,omitempty"`
	Title        string            `json:"title"`
	DeleteTarget string            `json:"-"`
	Deleting     bool              `json:"deleting,omitempty"`
}

type Registry struct {
	// Set during daemon startup, before requests are accepted.
	privateTaskPath    WorkspaceResolver
	validateGlobalRole func(context.Context, string) error
	db                 *sql.DB
	projectsDir        string
	legacyMu           sync.Mutex
	legacyBotID        atomic.Value // string; readers may hold the only SQLite connection
}

func Open(dir string) (*Registry, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "cards.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS workspaces (id TEXT PRIMARY KEY,name TEXT NOT NULL,path TEXT NOT NULL UNIQUE);
	CREATE TABLE IF NOT EXISTS cards (
		route TEXT PRIMARY KEY, id TEXT NOT NULL UNIQUE, source TEXT NOT NULL, title TEXT NOT NULL,
		deleting INTEGER NOT NULL DEFAULT 0, delete_target TEXT NOT NULL DEFAULT '');
		CREATE TABLE IF NOT EXISTS task_origins(card_id TEXT PRIMARY KEY,kind TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS legacy_owner(singleton INTEGER PRIMARY KEY CHECK(singleton=1),bot_id TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS conversations (
			route TEXT PRIMARY KEY, card_id TEXT NOT NULL, title TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS deleting_conversations(route TEXT PRIMARY KEY, card_id TEXT NOT NULL, target TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS conversation_models(route TEXT PRIMARY KEY, card_id TEXT NOT NULL, model TEXT NOT NULL);
		CREATE INDEX IF NOT EXISTS by_card ON conversations(card_id);` + executionSchema + scheduleSchema + definitionSchema + handoffSchema + hookReceiptSchema + scheduleDeliverySchema + materialSchema)
	if err == nil {
		err = migrateCardMetadata(db)
	}
	if err == nil {
		err = migrateRedirectedRoles(db)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	// Manual template runs share the scheduler queue. Repair earlier backfills
	// using the durable task ownership, including after the plan was removed.
	_, err = db.Exec(`DELETE FROM task_origins WHERE kind='schedule' AND card_id IN (SELECT card_id FROM manual_tasks);
	INSERT OR IGNORE INTO task_origins(card_id,kind)
	SELECT DISTINCT e.card_id,'schedule' FROM executions e JOIN cards c ON c.id=e.card_id
	WHERE e.instance=? AND NOT EXISTS(SELECT 1 FROM manual_tasks m WHERE m.card_id=e.card_id)`, ScheduleQueue)
	if err != nil {
		db.Close()
		return nil, err
	}
	r := &Registry{db: db, projectsDir: filepath.Join(dir, "projects")}
	var owner string
	err = db.QueryRow("SELECT bot_id FROM legacy_owner WHERE singleton=1").Scan(&owner)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		db.Close()
		return nil, err
	}
	r.legacyBotID.Store(owner)
	return r, nil
}

func (r *Registry) Close() error { return r.db.Close() }

const columns = "cards.id,route,source,COALESCE((SELECT kind FROM task_origins WHERE card_id=cards.id),source),title,delete_target,deleting,chat_type,tags,source_tags,COALESCE((SELECT instance FROM tickets WHERE card_id=cards.id),''),COALESCE((SELECT workspace FROM tickets WHERE card_id=cards.id),''),cards.workspace_id,COALESCE(w.name,''),COALESCE(w.path,''),COALESCE(w.origin,''),cards.legacy_cwd"
const cardTable = "cards LEFT JOIN workspaces w ON w.id=cards.workspace_id"

func scan(row interface{ Scan(...any) error }) (Card, error) {
	var c Card
	var tags, sourceTags string
	var w Workspace
	err := row.Scan(&c.ID, &c.Key, &c.Source, &c.Origin, &c.Title, &c.DeleteTarget, &c.Deleting, &c.ChatType, &tags, &sourceTags, &c.Instance, &c.Workspace, &w.ID, &w.Name, &w.Path, &w.Origin, &c.LegacyCWD)
	if w.ID != "" {
		c.Project = &w
	}
	if err == nil {
		err = json.Unmarshal([]byte(tags), &c.Tags)
	}
	if err == nil {
		err = json.Unmarshal([]byte(sourceTags), &c.SourceTags)
	}
	return c, err
}

func (r *Registry) Lookup(ctx context.Context, key string) (Card, error) {
	c, err := scan(r.db.QueryRowContext(ctx, "SELECT "+columns+" FROM "+cardTable+" WHERE route=? OR cards.id=(SELECT card_id FROM conversations WHERE route=?)", key, key))
	return r.identify(c), err
}

func (r *Registry) List(ctx context.Context) (map[string]Card, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT "+columns+" FROM "+cardTable)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Card{}
	for rows.Next() {
		c, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out[c.Key] = r.identify(c)
	}
	return out, rows.Err()
}

func (r *Registry) Create(ctx context.Context, title string, tags ...string) (Card, error) {
	return r.CreateInWorkspace(ctx, title, "", tags...)
}

func (r *Registry) CreateInWorkspace(ctx context.Context, title, workspaceID string, tags ...string) (Card, error) {
	return r.CreateTask(ctx, title, workspaceID, AgentRole{}, tags...)
}

func (r *Registry) CreateTask(ctx context.Context, title, workspaceID string, role AgentRole, tags ...string) (Card, error) {
	id := uuid.NewString()
	c := Card{ID: id, Key: "agent-" + id, Source: Dashboard, Title: title}
	normalized, err := normalizeTags(tags)
	if err != nil {
		return Card{}, err
	}
	if workspaceID != "" {
		w, err := r.SourceWorkspace(ctx, workspaceID)
		if err != nil {
			return Card{}, err
		}
		if err := w.CheckDirectory(); err != nil {
			return Card{}, err
		}
		c.Project = &w
	}
	c.Tags = normalized
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return Card{}, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Card{}, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, "INSERT INTO cards(route,id,source,title,tags,workspace_id) VALUES(?,?,?,?,?,?)", c.Key, c.ID, c.Source, c.Title, string(encoded), workspaceID)
	if err != nil {
		return Card{}, err
	}
	if err = r.bindConversationRole(ctx, tx, c.Key, c.ID, role); err != nil {
		return Card{}, err
	}
	return c, tx.Commit()
}

// A title-only edit leaves the existing tags intact.
func (r *Registry) Rename(ctx context.Context, key, id, title string) error {
	return r.Edit(ctx, key, id, title, nil)
}

// An omitted title preserves both a custom name and a source-derived name.
func (r *Registry) Edit(ctx context.Context, key, id, title string, tags []string) error {
	var data any
	if tags != nil {
		normalized, err := normalizeTags(tags)
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(normalized)
		if err != nil {
			return err
		}
		data = string(encoded)
	}
	result, err := r.db.ExecContext(ctx, "UPDATE cards SET title=COALESCE(NULLIF(?,''),title),tags=COALESCE(?,tags) WHERE route=? AND id=? AND deleting=0", title, data, key, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return sql.ErrNoRows
	}
	return err
}

func (r *Registry) EnsureGroup(ctx context.Context, key string) (Card, error) {
	return r.EnsureGroupInWorkspace(ctx, key, "")
}

func (r *Registry) EnsureGroupInWorkspace(ctx context.Context, key, workspaceID string) (Card, error) {
	return r.ensureGroup(ctx, key, workspaceID, "")
}

// ImportGroup preserves the cwd of a session that predates the card registry.
func (r *Registry) ImportGroup(ctx context.Context, key, legacyCWD string) (Card, error) {
	return r.ensureGroup(ctx, key, "", legacyCWD)
}

func (r *Registry) ensureGroup(ctx context.Context, key, workspaceID, legacyCWD string) (Card, error) {
	c, err := r.Lookup(ctx, key)
	if errors.Is(err, sql.ErrNoRows) {
		if workspaceID != "" {
			if _, err := r.SourceWorkspace(ctx, workspaceID); err != nil {
				return Card{}, err
			}
		}
		_, err = r.db.ExecContext(ctx, "INSERT INTO cards(route,id,source,title,workspace_id,legacy_cwd) VALUES(?,?,?,?,?,?) ON CONFLICT(route) DO NOTHING", key, uuid.NewString(), WeCom, key, workspaceID, legacyCWD)
		if err != nil {
			return Card{}, err
		}
		c, err = r.Lookup(ctx, key)
	}
	return c, err
}

func (r *Registry) MarkDeleting(ctx context.Context, id, target string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE cards SET deleting=1,delete_target=? WHERE id=? AND NOT EXISTS (SELECT 1 FROM executions WHERE card_id=? AND (status='running' OR delivery='sending'))`, target, id, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return errors.New("外部执行或通知正在处理，请稍后删除")
	}
	return err
}

func (r *Registry) FinishDelete(ctx context.Context, id string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Retain only the scoped idempotency receipt for deleted events.
	if _, err = tx.ExecContext(ctx, `UPDATE executions SET status='deleted',ticket='',fingerprint='',card_id='',route='',prompt='',result='',turn='',callback='',delivery='none',delivery_error='' WHERE card_id=? AND EXISTS(SELECT 1 FROM cards WHERE id=? AND deleting=1)`, id, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM tickets WHERE card_id=? AND EXISTS(SELECT 1 FROM cards WHERE id=? AND deleting=1)", id, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM conversation_models WHERE card_id=? AND EXISTS(SELECT 1 FROM cards WHERE id=? AND deleting=1)", id, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM deleting_conversations WHERE card_id=? AND EXISTS(SELECT 1 FROM cards WHERE id=? AND deleting=1)", id, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM conversations WHERE card_id=? AND EXISTS(SELECT 1 FROM cards WHERE id=? AND deleting=1)", id, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM schedules WHERE card_id=? AND EXISTS(SELECT 1 FROM cards WHERE id=? AND deleting=1)", id, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM task_origins WHERE card_id=? AND EXISTS(SELECT 1 FROM cards WHERE id=? AND deleting=1)", id, id); err != nil {
		return err
	}
	var workspaceID string
	err = tx.QueryRowContext(ctx, "DELETE FROM cards WHERE id=? AND deleting=1 RETURNING workspace_id", id).Scan(&workspaceID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if workspaceID != "" {
		if _, err := tx.ExecContext(ctx, deleteUnusedDefaults+" AND id=?", workspaceID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type Conversation struct {
	RoleID       string `json:"roleId,omitempty"`
	RoleName     string `json:"roleName,omitempty"`
	Key          string `json:"key"`
	Title        string `json:"title"`
	DefaultTitle bool   `json:"defaultTitle,omitempty"`
	Deleting     bool   `json:"deleting,omitempty"`
}

func (r *Registry) Conversations(ctx context.Context, c Card) ([]Conversation, error) {
	var out []Conversation
	rows, err := r.db.QueryContext(ctx, `SELECT t.route,COALESCE(t.title,'初始对话'),t.title IS NULL,COALESCE(a.id,p.selector,''),COALESCE(a.name,p.selector,''),EXISTS(SELECT 1 FROM deleting_conversations d WHERE d.route=t.route AND d.card_id=?) FROM (
      SELECT ? AS route, (SELECT title FROM conversations WHERE route=? AND card_id=?) AS title, 0 AS seq
      UNION ALL SELECT route,title,rowid FROM conversations WHERE card_id=? AND route<>?
    ) t LEFT JOIN conversation_roles cr ON cr.route=t.route AND cr.card_id=? LEFT JOIN agent_roles a ON a.id=cr.role_id LEFT JOIN conversation_role_packages p ON p.route=t.route AND p.card_id=? WHERE t.title IS NULL OR t.title<>'' ORDER BY t.seq`, c.ID, c.Key, c.Key, c.ID, c.ID, c.Key, c.ID, c.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var conv Conversation
		if err := rows.Scan(&conv.Key, &conv.Title, &conv.DefaultTitle, &conv.RoleID, &conv.RoleName, &conv.Deleting); err != nil {
			return nil, err
		}
		out = append(out, conv)
	}
	return out, rows.Err()
}

func (r *Registry) NewConversation(ctx context.Context, key, id, title string) (Conversation, error) {
	return r.NewRoleConversation(ctx, key, id, title, AgentRole{})
}

func (r *Registry) NewRoleConversation(ctx context.Context, key, id, title string, role AgentRole) (Conversation, error) {
	conv := Conversation{Key: "dialog-" + uuid.NewString(), Title: title, RoleID: role.ID, RoleName: role.Name}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Conversation{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO conversations(route,card_id,title)
		SELECT ?,id,? FROM cards WHERE route=? AND id=? AND source=? AND deleting=0`, conv.Key, title, key, id, Dashboard)
	if err != nil {
		return Conversation{}, err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		err = errors.New("只有可用的后台手动任务支持新建独立对话")
	}
	if err != nil {
		return Conversation{}, err
	}
	if err = r.bindConversationRole(ctx, tx, conv.Key, id, role); err != nil {
		return Conversation{}, err
	}
	return conv, tx.Commit()
}

func (r *Registry) ThreadOwners(ctx context.Context) (map[string]string, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT conversations.route,cards.route FROM conversations JOIN cards ON cards.id=conversations.card_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, root string
		if err := rows.Scan(&key, &root); err != nil {
			return nil, err
		}
		out[key] = root
	}
	return out, rows.Err()
}
