package obs

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"

	"nekodispatch/cards"
)

func (s *Server) handleWorkspaces(w http.ResponseWriter, r *http.Request) {
	if !s.managementAccess() {
		writeError(w, 403, "需要后台管理权限")
		return
	}
	if s.cards == nil {
		writeError(w, 503, "任务库不可用")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		rows, err := s.cards.Workspaces(r.Context())
		if err != nil {
			writeError(w, 503, "读取工作区失败")
			return
		}
		include := r.URL.Query().Get("include")
		if include == "source" || include == "default" {
			available := rows[:0]
			for _, w := range rows {
				if w.Origin != "default" {
					available = append(available, w)
				}
			}
			data := map[string]any{"workspaces": available}
			if include == "default" && s.actions.DefaultWorkspace != nil {
				base, perTask := s.actions.DefaultWorkspace()
				data["defaultRoot"], data["perTask"] = base, perTask
			}
			writeJSON(w, 200, data)
			return
		}
		if r.URL.Query().Get("include") == "management" {
			catalog, err := s.cards.List(r.Context())
			if err != nil {
				writeError(w, 503, "读取绑定任务失败")
				return
			}
			bound := map[string][]workspaceTask{}
			for _, c := range catalog {
				if c.Project != nil {
					bound[c.Project.ID] = append(bound[c.Project.ID], workspaceTask{c.Key, c.ID, c.Title})
				}
			}
			for _, tasks := range bound {
				sortWorkspaceTasks(tasks)
			}
			writeJSON(w, 200, map[string]any{"workspaces": rows, "tasks": bound, "projectsDir": s.cards.ProjectsDir(), "writable": s.cardWrites()})
			return
		}
		writeJSON(w, 200, rows)
		return
	}
	if !writeAllowed(w, r, s.cardWrites()) {
		return
	}
	var in struct{ Name, Path, Parent, Mode string }
	if !readInput(w, r, &in, 16<<10) {
		return
	}
	var project cards.Workspace
	var err error
	switch in.Mode {
	case "custom":
		if in.Parent != "" {
			writeError(w, 400, "请填写完整的项目目录")
			return
		}
		project, err = s.cards.AddCustomWorkspace(r.Context(), in.Name, in.Path)
	case "", "existing":
		if in.Parent != "" {
			writeError(w, 400, "登记已有目录只接受项目路径")
			return
		}
		project, err = s.cards.RegisterWorkspace(r.Context(), in.Name, in.Path)
	case "create":
		if in.Path != "" {
			writeError(w, 400, "新建目录请选择父目录")
			return
		}
		project, err = s.cards.CreateWorkspace(r.Context(), in.Name, in.Parent)
	default:
		writeError(w, 400, "未知工作区创建方式")
		return
	}
	if errors.Is(err, cards.ErrWorkspace) {
		writeError(w, 400, err.Error())
		return
	}
	if err != nil {
		writeError(w, 503, "登记工作区失败")
		return
	}
	writeJSON(w, 201, project)
}

func (s *Server) handleWorkspaceDirectories(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !writeAllowed(w, r, s.cardWrites()) {
		return
	}
	path := r.URL.Query().Get("path")
	if path == "" {
		path = "~"
	}
	path, err := cards.ResolveWorkspacePath(path)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		writeError(w, 403, "无法读取该目录")
		return
	}
	type directory struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	dirs := []directory{}
	for _, e := range entries {
		child := filepath.Join(path, e.Name())
		if !e.IsDir() {
			if e.Type()&os.ModeSymlink == 0 {
				continue
			}
			info, err := os.Stat(child)
			if err != nil || !info.IsDir() {
				continue
			}
		}
		dirs = append(dirs, directory{e.Name(), child})
	}
	parent := filepath.Dir(path)
	if parent == path {
		parent = ""
	}
	writeJSON(w, 200, map[string]any{"path": path, "name": filepath.Base(path), "parent": parent, "directories": dirs})
}

type workspaceTask struct {
	Key   string `json:"key"`
	ID    string `json:"id"`
	Title string `json:"title"`
}

func sortWorkspaceTasks(tasks []workspaceTask) {
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].Title == tasks[j].Title {
			return tasks[i].Key < tasks[j].Key
		}
		return tasks[i].Title < tasks[j].Title
	})
}

func (s *Server) handleWorkspaceCandidates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !writeAllowed(w, r, s.cardWrites() && s.actions.CanBindWorkspace != nil) {
		return
	}
	project, err := s.cards.Workspace(r.Context(), r.PathValue("id"))
	if errors.Is(err, cards.ErrWorkspace) {
		writeError(w, 404, "找不到工作区")
		return
	}
	if err != nil {
		writeError(w, 503, "读取工作区失败")
		return
	}
	catalog, err := s.cards.List(r.Context())
	if err != nil {
		writeError(w, 503, "读取任务失败")
		return
	}
	tasks := []workspaceTask{}
	for _, c := range catalog {
		if c.Project != nil || c.Deleting {
			continue
		}
		err := s.actions.CanBindWorkspace(r.Context(), c, project)
		if errors.Is(err, cards.ErrWorkspaceBinding) {
			continue
		}
		if err != nil {
			writeError(w, 503, "无法确认任务当前的工作目录")
			return
		}
		tasks = append(tasks, workspaceTask{c.Key, c.ID, c.Title})
	}
	sortWorkspaceTasks(tasks)
	writeJSON(w, 200, tasks)
}

func (s *Server) handleBindWorkspace(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites() && s.actions.BindWorkspace != nil) {
		return
	}
	var in struct{ CardID, WorkspaceID string }
	if !readInput(w, r, &in, 16<<10) {
		return
	}
	if in.CardID == "" || in.WorkspaceID == "" {
		writeError(w, 400, "请选择任务和工作区")
		return
	}
	err := s.actions.BindWorkspace(r.Context(), r.PathValue("chatID"), in.CardID, in.WorkspaceID)
	switch {
	case errors.Is(err, cards.ErrWorkspaceBinding):
		writeError(w, 409, err.Error())
	case errors.Is(err, cards.ErrWorkspace):
		writeError(w, 400, err.Error())
	case err != nil:
		writeError(w, 503, "保存工作区绑定失败")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
