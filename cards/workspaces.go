package cards

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// A registered workspace is an existing project root. Its ID and path are immutable.
type Workspace struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Origin string `json:"origin,omitempty"`
}

var ErrWorkspace = errors.New("工作区无效")

// Only remove registrations. Task directories may contain user files.
const deleteUnusedDefaults = `DELETE FROM workspaces WHERE origin='default'
 AND NOT EXISTS (SELECT 1 FROM cards WHERE workspace_id=workspaces.id OR legacy_cwd=workspaces.path)
 AND NOT EXISTS (SELECT 1 FROM schedules WHERE workspace_id=workspaces.id)
 AND NOT EXISTS (SELECT 1 FROM tickets WHERE workspace=workspaces.path)`

// PruneDefaultWorkspaces repairs registrations left by older releases after
// the router has restored bindings for historical tasks.
func (r *Registry) PruneDefaultWorkspaces(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, deleteUnusedDefaults)
	return err
}

func (r *Registry) Workspaces(ctx context.Context) ([]Workspace, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT id,name,path,origin FROM workspaces ORDER BY name,path")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Workspace{}
	for rows.Next() {
		var w Workspace
		if err := rows.Scan(&w.ID, &w.Name, &w.Path, &w.Origin); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (r *Registry) Workspace(ctx context.Context, id string) (Workspace, error) {
	var w Workspace
	err := r.db.QueryRowContext(ctx, "SELECT id,name,path,origin FROM workspaces WHERE id=?", id).Scan(&w.ID, &w.Name, &w.Path, &w.Origin)
	if errors.Is(err, sql.ErrNoRows) {
		return w, errors.Join(ErrWorkspace, errors.New("请选择已登记的工作区"))
	}
	return w, err
}

// A new task may bind a reusable workspace. An empty binding lets the router
// allocate its own directory.
func (r *Registry) SourceWorkspace(ctx context.Context, id string) (Workspace, error) {
	w, err := r.Workspace(ctx, id)
	if err == nil && w.Origin == "default" {
		return Workspace{}, errPrivateBinding
	}
	return w, err
}

var errPrivateBinding = errors.Join(ErrWorkspace, errors.New("该默认工作区属于已有任务，请使用新的默认工作区或选择自定义工作区"))

var errSourceDefault = errors.Join(ErrWorkspace, errors.New("触发源不能绑定其他任务的默认工作区"))

// ResolveWorkspacePath accepts a daemon-local absolute path or one rooted at ~.
func ResolveWorkspacePath(path string) (string, error) {
	native, err := workspaceAbsolutePath(path)
	if err != nil {
		return "", err
	}
	path, err = filepath.EvalSymlinks(native)
	if err != nil {
		return "", errors.Join(ErrWorkspace, errors.New("无法打开工作区目录"))
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", errors.Join(ErrWorkspace, errors.New("请选择已存在的目录"))
	}
	return path, nil
}

// CheckDirectory verifies that a stored canonical path still denotes a real directory.
func (w Workspace) CheckDirectory() error {
	resolved, err := ResolveWorkspacePath(w.Path)
	if err != nil || resolved != w.Path {
		return errors.Join(ErrWorkspace, errors.New("绑定的工作区目录已移动或不可用"))
	}
	return nil
}

func workspaceAbsolutePath(path string) (string, error) {
	native := filepath.FromSlash(path)
	if native == "~" || strings.HasPrefix(native, "~"+string(filepath.Separator)) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", errors.Join(ErrWorkspace, errors.New("无法定位主目录"))
		}
		native = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(native, "~"), string(filepath.Separator)))
	}
	if !filepath.IsAbs(native) {
		return "", errors.Join(ErrWorkspace, errors.New("请输入绝对路径或以 ~/ 开头的目录"))
	}
	return native, nil
}

func validateWorkspaceName(name string) error {
	if name == "" || utf8.RuneCountInString(name) > 80 {
		return errors.Join(ErrWorkspace, errors.New("请输入 1 至 80 个字符的工作区名称"))
	}
	return nil
}

func (r *Registry) SetWorkspaceResolver(resolve WorkspaceResolver) { r.privateTaskPath = resolve }

// Generated directories can exist before the startup backfill has registered them.
func (r *Registry) checkCustomDirectory(ctx context.Context, path string) error {
	var private bool
	if err := r.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM workspaces WHERE origin='default' AND (path=? OR instr(?,path || ?)=1))", path, path, string(filepath.Separator)).Scan(&private); err != nil {
		return err
	}
	if private {
		return errPrivateWorkspace
	}
	if r.privateTaskPath == nil {
		return nil
	}
	tasks, err := r.List(ctx)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		if task.Project != nil {
			continue
		}
		dir, perTask, err := r.privateTaskPath(task)
		if err != nil || !perTask {
			continue
		}
		parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
		if err != nil {
			continue
		}
		dir = filepath.Join(parent, filepath.Base(dir))
		if path == dir || strings.HasPrefix(path, dir+string(filepath.Separator)) {
			return errPrivateWorkspace
		}
	}
	return nil
}

func (r *Registry) RegisterWorkspace(ctx context.Context, name, path string) (Workspace, error) {
	name = strings.TrimSpace(name)
	if err := validateWorkspaceName(name); err != nil {
		return Workspace{}, err
	}
	path, err := ResolveWorkspacePath(path)
	if err != nil {
		return Workspace{}, err
	}
	if err := r.checkCustomDirectory(ctx, path); err != nil {
		return Workspace{}, err
	}
	return registerWorkspace(ctx, r.db, name, path, "custom")
}

// AddCustomWorkspace adopts an existing directory or creates the final component
// under an existing parent. The optional display name never determines the path.
func (r *Registry) AddCustomWorkspace(ctx context.Context, name, path string) (Workspace, error) {
	path, err := workspaceAbsolutePath(path)
	if err != nil {
		return Workspace{}, err
	}
	// Keep the root intact while removing trailing separators for Lstat.
	for len(path) > len(filepath.VolumeName(path))+1 && os.IsPathSeparator(path[len(path)-1]) {
		path = path[:len(path)-1]
	}
	parent, dirName := filepath.Split(path)
	name = strings.TrimSpace(name)
	if name == "" {
		label := []rune(filepath.Base(filepath.Clean(path)))
		name = string(label[:min(80, len(label))])
	}
	_, err = os.Lstat(path)
	if err == nil {
		return r.RegisterWorkspace(ctx, name, path)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return Workspace{}, errors.Join(ErrWorkspace, errors.New("无法访问项目目录"))
	}
	return r.createWorkspaceDirectory(ctx, name, parent, dirName)
}

// Both registration paths use the same canonical path as their identity.
func registerWorkspace(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, name, path, origin string) (Workspace, error) {
	var w Workspace
	err := db.QueryRowContext(ctx, `INSERT INTO workspaces(id,name,path,origin) VALUES(?,?,?,?)
	 ON CONFLICT(path) DO UPDATE SET origin=CASE WHEN workspaces.origin='' THEN excluded.origin ELSE workspaces.origin END
	 WHERE workspaces.origin!='default' OR excluded.origin!='custom'
	 RETURNING id,name,path,origin`, uuid.NewString(), name, path, origin).Scan(&w.ID, &w.Name, &w.Path, &w.Origin)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, errPrivateWorkspace
	}
	return w, err
}

var errPrivateWorkspace = errors.Join(ErrWorkspace, errors.New("此目录属于任务的默认工作区，请选择独立的项目目录"))

// BackfillWorkspace records a verified existing directory and the historical
// card's binding in one transaction. A stale card cannot create an orphan.
func (r *Registry) BackfillWorkspace(ctx context.Context, c Card, path string, perTask bool) error {
	path, err := ResolveWorkspacePath(path)
	if err != nil {
		return err
	}
	name := []rune(strings.TrimSpace(filepath.Base(path)))
	if len(name) == 0 {
		name = []rune("工作区")
	} else if len(name) > 80 {
		name = name[:80]
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	origin := inferredWorkspaceOrigin(perTask)
	w, err := registerWorkspace(ctx, tx, string(name), path, origin)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, "UPDATE cards SET workspace_id=? WHERE id=? AND route=? AND workspace_id='' AND deleting=0", w.ID, c.ID, c.Key)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	return tx.Commit()
}

func inferredWorkspaceOrigin(perTask bool) string {
	if perTask {
		return "default"
	}
	return "custom"
}

// Repair old origins only after the router verifies the original directory against the binding.
func (r *Registry) RepairWorkspaceOrigin(ctx context.Context, id string, perTask bool) error {
	origin := inferredWorkspaceOrigin(perTask)
	_, err := r.db.ExecContext(ctx, "UPDATE workspaces SET origin=? WHERE id=? AND origin!=?", origin, id, origin)
	return err
}

func (r *Registry) ProjectsDir() string { return r.projectsDir }

// CreateWorkspace creates one new directory. RegisterWorkspace explicitly adopts existing files.
func (r *Registry) CreateWorkspace(ctx context.Context, name, parent string) (Workspace, error) {
	name = strings.TrimSpace(name)
	return r.createWorkspaceDirectory(ctx, name, parent, name)
}

func (r *Registry) createWorkspaceDirectory(ctx context.Context, name, parent, dirName string) (Workspace, error) {
	if err := validateWorkspaceName(name); err != nil {
		return Workspace{}, err
	}
	if !filepath.IsLocal(dirName) || dirName == "." || strings.ContainsAny(dirName, "/\\") || strings.IndexByte(dirName, 0) >= 0 || len(dirName) > 255 {
		return Workspace{}, errors.Join(ErrWorkspace, errors.New("请输入有效的单个目录名（最多 255 字节）"))
	}
	if parent == "" {
		parent = r.projectsDir
		if err := os.MkdirAll(parent, 0700); err != nil {
			return Workspace{}, errors.Join(ErrWorkspace, errors.New("无法创建默认父目录"))
		}
	}
	parent, err := ResolveWorkspacePath(parent)
	if err != nil {
		return Workspace{}, err
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return Workspace{}, errors.Join(ErrWorkspace, errors.New("无法打开父目录"))
	}
	defer root.Close()
	w := Workspace{ID: uuid.NewString(), Name: name, Origin: "custom", Path: filepath.Join(parent, dirName)}
	if err := r.checkCustomDirectory(ctx, w.Path); err != nil {
		return Workspace{}, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Workspace{}, err
	}
	defer tx.Rollback()
	var existing Workspace
	err = tx.QueryRowContext(ctx, "SELECT id,name,path,origin FROM workspaces WHERE path=?", w.Path).Scan(&existing.ID, &existing.Name, &existing.Path, &existing.Origin)
	if err == nil {
		info, statErr := root.Lstat(dirName)
		if existing.Name == name && statErr == nil && info.IsDir() {
			existing, err = registerWorkspace(ctx, tx, name, w.Path, "custom")
			if err != nil {
				return Workspace{}, err
			}
			return existing, tx.Commit()
		}
		return Workspace{}, errors.Join(ErrWorkspace, errors.New("该路径已登记，请从工作区列表打开"))
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO workspaces(id,name,path,origin) VALUES(?,?,?,?)", w.ID, w.Name, w.Path, w.Origin); err != nil {
		return Workspace{}, err
	}
	if err = root.Mkdir(dirName, 0700); errors.Is(err, os.ErrExist) {
		return Workspace{}, errors.Join(ErrWorkspace, errors.New("该路径已有同名文件或目录"))
	} else if err != nil {
		return Workspace{}, errors.Join(ErrWorkspace, errors.New("无法创建目录，请检查名称及父目录的写入权限"))
	}
	// If a commit fails the new directory remains recoverable through registration.
	return w, tx.Commit()
}

var ErrWorkspaceBinding = errors.New("当前任务不能绑定此工作区")

func (r *Registry) BindWorkspace(ctx context.Context, key, cardID, workspaceID string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE cards SET workspace_id=? WHERE route=? AND id=? AND deleting=0
		AND (workspace_id='' OR workspace_id=?) AND EXISTS(SELECT 1 FROM workspaces WHERE id=?)`,
		workspaceID, key, cardID, workspaceID, workspaceID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return ErrWorkspaceBinding
	}
	return err
}

func (r *Registry) IsTemplateTask(ctx context.Context, cardID string) (bool, error) {
	var linked bool
	err := r.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM manual_tasks WHERE card_id=?)", cardID).Scan(&linked)
	return linked, err
}
