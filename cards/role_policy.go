package cards

import (
	"context"
	"database/sql"
	"errors"

	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// Policies belong to immutable role IDs. Empty settings inherit the execution source.
type RolePolicy struct {
	Package      string `json:"package,omitempty"`
	Model        string `json:"model,omitempty"`
	Approval     string `json:"approval,omitempty"`
	AllowedTools string `json:"allowedTools,omitempty"`
}

var roleSelector = regexp.MustCompile(`^(builtin|user|project)/[A-Za-z0-9][A-Za-z0-9_-]{0,254}$`)

var toolName = regexp.MustCompile("^[A-Za-z0-9_.:/-]{1,128}$")

// SetGlobalRoleValidator installs the executable-bound catalog check before serving requests.
func (r *Registry) SetGlobalRoleValidator(check func(context.Context, string) error) {
	r.validateGlobalRole = check
}

// Global entry points belong to the configured NekoCode executable. Project
// packages are resolved when the execution workspace is selected.
func (r *Registry) checkMainPackage(ctx context.Context, selector string) error {
	if selector != "" && !strings.HasPrefix(selector, "project/") && r.validateGlobalRole != nil {
		return r.validateGlobalRole(ctx, selector)
	}
	return nil
}

func (p RolePolicy) normalize() (RolePolicy, error) {
	if p.Package != "" && !roleSelector.MatchString(p.Package) {
		return p, ErrDefinition
	}
	p.Model = strings.TrimSpace(p.Model)
	if utf8.RuneCountInString(p.Model) > 256 || strings.ContainsAny(p.Model, "\n\r\x00") {
		return p, ErrDefinition
	}
	if p.Approval == "inherit" {
		p.Approval = ""
	}
	switch p.Approval {
	case "", "deny":
		if strings.TrimSpace(p.AllowedTools) != "" {
			return p, ErrDefinition
		}
		p.AllowedTools = ""
	case "allowlist":
		names := strings.Fields(p.AllowedTools)
		if len(names) == 0 || len(names) > 64 {
			return p, ErrDefinition
		}
		sort.Strings(names)
		unique := names[:0]
		for _, name := range names {
			if !toolName.MatchString(name) {
				return p, ErrDefinition
			}
			if len(unique) == 0 || name != unique[len(unique)-1] {
				unique = append(unique, name)
			}
		}
		p.AllowedTools = strings.Join(unique, " ")
	default:
		return p, ErrDefinition
	}
	return p, nil
}
func (p RolePolicy) LimitApprovals(source map[string]bool) map[string]bool {
	if p.Approval == "" {
		return source
	}
	allowed := map[string]bool{}
	if p.Approval == "allowlist" {
		for _, name := range strings.Fields(p.AllowedTools) {
			if source == nil || source[name] {
				allowed[name] = true
			}
		}
	}
	return allowed
}
func (r *Registry) ExecutionPolicy(ctx context.Context, executionID string) (RolePolicy, error) {
	var p RolePolicy
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(p.model,''),COALESCE(p.approval,''),COALESCE(p.tools,''),COALESCE(p.selector,'') FROM executions e
 LEFT JOIN definition_runs run ON run.execution_id=e.id LEFT JOIN task_definitions d ON d.id=run.definition_id AND d.version=run.version
 LEFT JOIN execution_handoffs h ON h.execution_id=e.id LEFT JOIN role_settings p ON p.role_id=COALESCE(h.role_id,d.agent_id) WHERE e.id=?`, executionID).Scan(&p.Model, &p.Approval, &p.AllowedTools, &p.Package)
	return p, err
}

const manualRoleFields = "a.id,a.name,a.instruction,COALESCE(p.selector,''),COALESCE(p.model,''),COALESCE(p.approval,''),COALESCE(p.tools,'')"
const manualRoleTables = "agent_roles a LEFT JOIN role_settings p ON p.role_id=a.id"

func readManualRole(row *sql.Row) (AgentRole, error) {
	var a AgentRole
	err := row.Scan(&a.ID, &a.Name, &a.Instruction, &a.Package, &a.Model, &a.Approval, &a.AllowedTools)
	return a, err
}

// Resolve a saved Dispatch role or an unregistered native selector.
func (r *Registry) SelectConversationRole(ctx context.Context, id string) (AgentRole, error) {
	if id == "" || id == "default" {
		return AgentRole{}, nil
	}
	a, err := readManualRole(r.db.QueryRowContext(ctx, "SELECT "+manualRoleFields+" FROM "+manualRoleTables+" WHERE a.id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		if !roleSelector.MatchString(id) {
			return AgentRole{}, ErrDefinition
		}
		a = AgentRole{ID: id, Name: id, RolePolicy: RolePolicy{Package: id}}
	} else if err != nil {
		return AgentRole{}, err
	}
	return a, r.checkMainPackage(ctx, a.Package)
}

func (r *Registry) bindConversationRole(ctx context.Context, tx *sql.Tx, route, id string, a AgentRole) error {
	if a.ID == "" {
		return nil
	}
	if err := r.checkMainPackage(ctx, a.Package); err != nil {
		return err
	}
	if roleSelector.MatchString(a.ID) {
		if err := ensurePackageRole(ctx, tx, a.ID); err != nil {
			return err
		}
	}
	// Verify the selector again so edits during workspace discovery cannot bind a different package.
	result, err := tx.ExecContext(ctx, "INSERT INTO conversation_roles(route,card_id,role_id) SELECT ?,?,a.id FROM "+manualRoleTables+" WHERE a.id=? AND COALESCE(p.selector,'')=?", route, id, a.ID, a.Package)
	return conversationChanged(result, err)
}

// Replace only the selected conversation's binding. Clear any cached source
// policy as well, so switching back to the default does not revive an old role.
func (r *Registry) SetConversationRole(ctx context.Context, key, id string, role AgentRole) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var available bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS("+activeConversation+") AND NOT EXISTS(SELECT 1 FROM execution_handoffs WHERE route=?)", id, key, key, key, key, key).Scan(&available)
	if err != nil {
		return err
	}
	if !available {
		return errors.New("当前对话无法更换角色")
	}
	var oldModel string
	manual, err := readManualRole(tx.QueryRowContext(ctx, "SELECT "+manualRoleFields+" FROM "+manualRoleTables+" JOIN conversation_roles cr ON cr.role_id=a.id WHERE cr.route=? AND cr.card_id=?", key, id))
	if err == nil {
		oldModel = manual.Model
	} else if errors.Is(err, sql.ErrNoRows) {
		if err := tx.QueryRowContext(ctx, "SELECT model FROM conversation_role_packages WHERE route=? AND card_id=?", key, id).Scan(&oldModel); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	} else {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM conversation_role_packages WHERE route=? AND card_id=?", key, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM conversation_roles WHERE route=? AND card_id=?", key, id); err != nil {
		return err
	}
	if err := r.bindConversationRole(ctx, tx, key, id, role); err != nil {
		return err
	}
	// Reset reasoning effort whenever the role's model override changes so an
	// effort chosen for one model cannot be replayed against another model.
	if oldModel != role.Model {
		if _, err := tx.ExecContext(ctx, "UPDATE conversation_models SET reasoning_effort='' WHERE route=? AND card_id=?", key, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM conversation_models WHERE route=? AND card_id=? AND model='' AND reasoning_effort=''", key, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (r *Registry) ManualConversationRole(ctx context.Context, route, id string) (AgentRole, error) {
	a, err := readManualRole(r.db.QueryRowContext(ctx, "SELECT "+manualRoleFields+" FROM "+manualRoleTables+" JOIN conversation_roles cr ON cr.role_id=a.id WHERE cr.route=? AND cr.card_id=?", route, id))
	if errors.Is(err, sql.ErrNoRows) {
		return AgentRole{}, nil
	}
	return a, err
}

// Keep manual follow-ups under the most recently selected native role, including
// after recycling the worker. A new source submission may select another role.
func (r *Registry) ConversationRolePackage(ctx context.Context, route, cardID string) (RolePolicy, error) {
	manual, err := r.ManualConversationRole(ctx, route, cardID)
	if err != nil || manual.ID != "" {
		return manual.RolePolicy, err
	}
	var p RolePolicy
	err = r.db.QueryRowContext(ctx, "SELECT selector,model,approval,tools FROM conversation_role_packages WHERE route=? AND card_id=?", route, cardID).Scan(&p.Package, &p.Model, &p.Approval, &p.AllowedTools)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return p, err
}

func (r *Registry) SetConversationRolePackage(ctx context.Context, route, cardID string, p RolePolicy) error {
	if p.Package == "" {
		_, err := r.db.ExecContext(ctx, "DELETE FROM conversation_role_packages WHERE route=? AND card_id=?", route, cardID)
		return err
	}
	_, err := r.db.ExecContext(ctx, `INSERT INTO conversation_role_packages(route,card_id,selector,model,approval,tools) VALUES(?,?,?,?,?,?)
 ON CONFLICT(route) DO UPDATE SET card_id=excluded.card_id,selector=excluded.selector,model=excluded.model,approval=excluded.approval,tools=excluded.tools`, route, cardID, p.Package, p.Model, p.Approval, p.AllowedTools)
	return err
}
