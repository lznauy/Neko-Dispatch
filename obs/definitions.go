package obs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"nekodispatch/cards"
)

func (s *Server) SetDefinitionWake(wake func()) { s.definitionWake = wake }

func definitionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, cards.ErrDefinition):
		writeError(w, 400, err.Error())
	case errors.Is(err, cards.ErrRoleInUse), errors.Is(err, cards.ErrVersion), errors.Is(err, cards.ErrDeleted), errors.Is(err, cards.ErrConflict):
		writeError(w, 409, err.Error())
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, 404, "任务定义不存在")
	default:
		writeError(w, 503, "任务定义存储暂不可用")
	}
}
func (s *Server) definitionAccess(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if s.cards == nil || !s.managementAccess() {
		writeError(w, 403, "需要后台管理权限")
		return false
	}
	return r.Method == http.MethodGet || writeAllowed(w, r, s.cardWrites())
}
func (s *Server) handleDefinitions(w http.ResponseWriter, r *http.Request) {
	if !s.definitionAccess(w, r) {
		return
	}
	if r.Method == http.MethodGet {
		defs, err := s.cards.Definitions(r.Context())
		if err != nil {
			definitionError(w, err)
			return
		}
		agents, err := s.cards.Roles(r.Context())
		if err != nil {
			definitionError(w, err)
			return
		}
		// Workspace packages come from the selected workspace's live catalog.
		agents = slices.DeleteFunc(agents, func(a cards.AgentRole) bool { return strings.HasPrefix(a.Package, "project/") })
		writeJSON(w, 200, map[string]any{"definitions": defs, "roles": agents, "writable": s.cardWrites()})
		return
	}
	var in struct {
		Title       string
		Instruction string
		AgentID     string
		Materials   json.RawMessage // Accepted for older dashboard clients.
		Version     int
	}
	if !readInput(w, r, &in, 128<<10) {
		return
	}
	d, err := s.cards.SaveDefinition(r.Context(), r.PathValue("id"), in.Version, in.Title, in.Instruction, in.AgentID)
	if err != nil {
		definitionError(w, err)
		return
	}
	writeJSON(w, 200, d)
}
func roleError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, 404, "角色不存在")
		return
	}
	definitionError(w, err)
}

func (s *Server) handleRole(w http.ResponseWriter, r *http.Request) {
	if !s.definitionAccess(w, r) {
		return
	}
	id := r.PathValue("id")
	if r.Method == http.MethodDelete {
		if err := s.cards.DeleteRole(r.Context(), id); err != nil {
			roleError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var in struct {
		cards.RolePolicy
		Name        string
		Instruction string
	}
	if !readInput(w, r, &in, 32<<10) {
		return
	}
	a, err := s.cards.SaveRole(r.Context(), id, in.Name, in.Instruction, in.RolePolicy)
	if err != nil {
		roleError(w, err)
		return
	}
	status := http.StatusCreated
	if id != "" {
		status = http.StatusOK
	}
	writeJSON(w, status, a)
}
func (s *Server) handleDefinitionRuns(w http.ResponseWriter, r *http.Request) {
	if !s.definitionAccess(w, r) {
		return
	}
	id := r.PathValue("id")
	if r.Method == http.MethodGet {
		var before int64
		if raw := r.URL.Query().Get("before"); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n <= 0 {
				writeError(w, 400, "无效页码")
				return
			}
			before = n
		}
		runs, err := s.cards.DefinitionRuns(r.Context(), id, before)
		if err != nil {
			definitionError(w, err)
			return
		}
		writeJSON(w, 200, runs)
		return
	}
	var in struct{ RequestID string }
	if !readInput(w, r, &in, 1024) {
		return
	}
	execID, err := s.cards.RunDefinition(r.Context(), id, in.RequestID)
	if err != nil {
		definitionError(w, err)
		return
	}
	if s.definitionWake != nil {
		s.definitionWake()
	}
	writeJSON(w, 202, map[string]string{"executionId": execID})
}

// The directory for a new per-task workspace does not exist yet. An empty
// path asks NekoCode for globally available packages only.
func (s *Server) taskRoleDirectory(ctx context.Context, workspace, cardKey string) (string, error) {
	switch {
	case cardKey != "":
		c, err := s.cards.Lookup(ctx, cardKey)
		if err != nil {
			return "", err
		}
		if c.Project != nil {
			return c.Project.Path, c.Project.CheckDirectory()
		}
		if s.actions.WorkspacePath == nil {
			return "", cards.ErrWorkspace
		}
		dir, perTask, err := s.actions.WorkspacePath(c)
		if err == nil && perTask {
			info, statErr := os.Lstat(dir)
			if errors.Is(statErr, os.ErrNotExist) {
				return "", nil
			}
			if statErr != nil || !info.IsDir() {
				return "", cards.ErrWorkspace
			}
		}
		return dir, err
	case workspace != "":
		w, err := s.cards.SourceWorkspace(ctx, workspace)
		if err != nil {
			return "", err
		}
		return w.Path, w.CheckDirectory()
	case s.actions.DefaultWorkspace != nil:
		dir, perTask := s.actions.DefaultWorkspace()
		if !perTask {
			return dir, nil
		}
	}
	return "", nil
}

func (s *Server) selectedTaskRole(ctx context.Context, id, workspace, key string) (cards.AgentRole, error) {
	role, err := s.cards.SelectConversationRole(ctx, id)
	if err != nil || role.Package == "" {
		return role, err
	}
	dir, err := s.taskRoleDirectory(ctx, workspace, key)
	if err != nil {
		return role, err
	}
	if s.actions.RolePackages == nil {
		return role, errors.New("角色目录不可用")
	}
	catalog, err := s.actions.RolePackages(ctx, dir)
	if err != nil {
		return role, err
	}
	if catalog.CanStart(role.Package) {
		return role, nil
	}
	return role, fmt.Errorf("当前工作区不可用的角色包：%s，请重新选择角色", role.Package)
}

func (s *Server) handleRolePackages(w http.ResponseWriter, r *http.Request) {
	if !s.definitionAccess(w, r) {
		return
	}
	if s.actions.RolePackages == nil {
		writeError(w, 403, "角色目录需要开启后台管理")
		return
	}
	var dir string
	var err error
	q := r.URL.Query()
	if q.Get("scope") == "task" || q.Get("workspace") != "" {
		dir, err = s.taskRoleDirectory(r.Context(), q.Get("workspace"), q.Get("task"))
		if err != nil {
			writeError(w, 400, err.Error())
			return
		}
	}
	catalog, err := s.actions.RolePackages(r.Context(), dir)
	if err != nil {
		writeError(w, 503, err.Error())
		return
	}
	writeJSON(w, 200, catalog)
}
