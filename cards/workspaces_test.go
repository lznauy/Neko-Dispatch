package cards

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSourceWorkspaceIsBoundOnlyAtFirstActivation(t *testing.T) {
	ctx := t.Context()
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	first, err := reg.RegisterWorkspace(ctx, "第一个", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	second, err := reg.RegisterWorkspace(ctx, "第二个", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	again, err := reg.RegisterWorkspace(ctx, "另一个名字", first.Path)
	if err != nil || again.ID != first.ID {
		t.Fatal(again, err)
	}
	if _, err := reg.RegisterWorkspace(ctx, "不存在", filepath.Join(first.Path, "missing")); !errors.Is(err, ErrWorkspace) {
		t.Fatal(err)
	}
	if _, err := reg.CreateInWorkspace(ctx, "错误绑定", "missing"); !errors.Is(err, ErrWorkspace) {
		t.Fatal(err)
	}
	for _, step := range []struct {
		target       string
		source, want Workspace
	}{
		{"old", first, first}, {"old", second, first}, {"new", second, second},
	} {
		task, err := reg.EnsureGroupInWorkspace(ctx, reg.WeComKey("bot", step.target), step.source.ID)
		if err != nil || task.Project == nil || *task.Project != step.want {
			t.Fatal(task, err)
		}
		e, _, err := reg.RouteWebhook(ctx, "hook", step.target+step.source.ID, step.target, "go", "event", "", first.Path, WebhookRoute{WorkspaceID: step.source.ID, Matched: true, NewConversation: true})
		if err != nil {
			t.Fatal(err)
		}
		task, err = reg.Lookup(ctx, e.Key)
		if err != nil || task.Project == nil || *task.Project != step.want {
			t.Fatal(task, err)
		}
	}
}

func TestSourceCannotBindAnotherTasksDefaultWorkspace(t *testing.T) {
	ctx := t.Context()
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	owner, err := reg.EnsureGroup(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir()
	if err = reg.BackfillWorkspace(ctx, owner, path, true); err != nil {
		t.Fatal(err)
	}
	owner, err = reg.Lookup(ctx, owner.Key)
	if err != nil || owner.Project == nil {
		t.Fatal(owner, err)
	}
	id := owner.Project.ID
	if _, err = reg.EnsureGroupInWorkspace(ctx, "other", id); !errors.Is(err, ErrWorkspace) {
		t.Fatal(err)
	}
	if _, err = reg.EnsureGroupInWorkspace(ctx, owner.Key, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err = reg.RouteWebhook(ctx, "hook", "event", "ticket", "go", "event", "", path, WebhookRoute{WorkspaceID: id, Matched: true}); !errors.Is(err, ErrWorkspace) {
		t.Fatal(err)
	}
	now := time.Now()
	plan := ScheduleInput{WorkspaceID: id, Title: "计划", Prompt: "执行", NextAt: now.Unix() + 60}
	if err = reg.CreateSchedule(ctx, plan, now); !errors.Is(err, ErrWorkspace) {
		t.Fatal(err)
	}
	plan.WorkspaceID = ""
	if err = reg.CreateSchedule(ctx, plan, now); err != nil {
		t.Fatal(err)
	}
	// Reproduce a plan saved before source workspace restrictions existed.
	if _, err = reg.db.Exec("UPDATE schedules SET workspace_id=?", id); err != nil {
		t.Fatal(err)
	}
	if err = reg.ActivateSchedule(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	plans, err := reg.Schedules(ctx)
	if err != nil || len(plans) != 1 || !plans[0].Paused || plans[0].CardKey != "" || plans[0].WorkspaceIssue == "" {
		t.Fatal(plans, err)
	}
	if err := reg.SetScheduleEnabled(ctx, plans[0].ID, true, now.Add(time.Minute)); !errors.Is(err, ErrScheduleWorkspace) {
		t.Fatal(err)
	}
}

func TestCreateWorkspaceMakesOrRegistersOneProject(t *testing.T) {
	data := t.TempDir()
	reg, err := Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := t.Context()
	name := "文档 项目"
	project, err := reg.CreateWorkspace(ctx, name, "")
	if err != nil || project.Path != filepath.Join(data, "projects", name) {
		t.Fatal(project, err)
	}
	info, err := os.Stat(project.Path)
	if err != nil || !info.IsDir() {
		t.Fatal(info, err)
	}
	again, err := reg.CreateWorkspace(ctx, name, "")
	if err != nil || again != project {
		t.Fatal(again, err)
	}
	for _, name := range []string{"..", "/", "a/b", "."} {
		if _, err := reg.CreateWorkspace(ctx, name, ""); !errors.Is(err, ErrWorkspace) {
			t.Fatal(name, err)
		}
	}
	parent := t.TempDir()
	existing := filepath.Join(parent, "应用")
	if err := os.Mkdir(existing, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.CreateWorkspace(ctx, "应用", parent); !errors.Is(err, ErrWorkspace) {
		t.Fatal(err)
	}
	registered, err := reg.RegisterWorkspace(ctx, "应用", existing)
	if err != nil || registered.ID == project.ID {
		t.Fatal(registered, err)
	}
}

func TestBackfillWorkspaceCannotOverwriteBindingOrLeaveOrphan(t *testing.T) {
	ctx := t.Context()
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	w, err := reg.RegisterWorkspace(ctx, "已登记", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	original, err := reg.CreateInWorkspace(ctx, "任务", w.ID)
	if err != nil {
		t.Fatal(err)
	}
	deleting, err := reg.Create(ctx, "删除中")
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.MarkDeleting(ctx, deleting.ID, "{}"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Card{original, deleting, {ID: "stale", Key: "stale"}} {
		if err := reg.BackfillWorkspace(ctx, c, t.TempDir(), true); err != nil {
			t.Fatal(err)
		}
	}
	list, err := reg.Workspaces(ctx)
	if err != nil || len(list) != 1 || list[0] != w {
		t.Fatal(list, err)
	}
}

func TestExplicitRegistrationPreservesAutomaticWorkspace(t *testing.T) {
	ctx := t.Context()
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	task, err := reg.Create(ctx, "任务")
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir()
	if err := reg.BackfillWorkspace(ctx, task, path, true); err != nil {
		t.Fatal(err)
	}
	old, err := reg.Lookup(ctx, task.Key)
	if err != nil || old.Project == nil || old.Project.Origin != "default" {
		t.Fatal(old, err)
	}
	if _, err := reg.RegisterWorkspace(ctx, "手动登记", path); !errors.Is(err, ErrWorkspace) {
		t.Fatal(err)
	}
	rows, err := reg.Workspaces(ctx)
	if err != nil || len(rows) != 1 || rows[0] != *old.Project {
		t.Fatal(rows, err)
	}
}

func TestGeneratedWorkspaceCannotBeClaimedBeforeBackfill(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	c, err := reg.Create(t.Context(), "task")
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, c.Key)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	reg.SetWorkspaceResolver(func(c Card) (string, bool, error) { return filepath.Join(parent, c.Key), true, nil })
	for _, path := range []string{dir, filepath.Join(dir, "subproject")} {
		if _, err := reg.AddCustomWorkspace(t.Context(), "", path); !errors.Is(err, ErrWorkspace) {
			t.Fatal(path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "subproject")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestAddCustomWorkspaceUsesSelectedPath(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := t.Context()
	parent := t.TempDir()
	existing := filepath.Join(parent, "已有项目")
	if err := os.Mkdir(existing, 0700); err != nil {
		t.Fatal(err)
	}
	w, err := reg.AddCustomWorkspace(ctx, "", existing)
	if err != nil || w.Name != "已有项目" || w.Origin != "custom" || w.Path != existing {
		t.Fatalf("existing workspace = %+v, %v", w, err)
	}
	path := filepath.Join(parent, "reports")
	project, err := reg.AddCustomWorkspace(ctx, "周报", path+string(filepath.Separator))
	if err != nil || project.Name != "周报" || project.Path != path {
		t.Fatalf("created workspace = %+v, %v", project, err)
	}
	again, err := reg.AddCustomWorkspace(ctx, "", path)
	if err != nil || again != project {
		t.Fatalf("reopened workspace = %+v, %v", again, err)
	}
	for _, invalid := range []string{"", "relative", filepath.Join(parent, "missing", "child")} {
		if _, err := reg.AddCustomWorkspace(ctx, "", invalid); !errors.Is(err, ErrWorkspace) {
			t.Fatalf("path %q: %v", invalid, err)
		}
	}
}

func TestReplacedRegisteredDirectoryCannotStartTask(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	dir := filepath.Join(t.TempDir(), "project")
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	w, err := reg.RegisterWorkspace(t.Context(), "project", dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(dir, dir+"-old"); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err = reg.CreateTask(t.Context(), "task", w.ID, AgentRole{}); !errors.Is(err, ErrWorkspace) {
		t.Fatal(err)
	}
}

func TestManualTaskCannotSelectAnotherTasksDefaultWorkspace(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx := t.Context()
	owner, err := r.Create(ctx, "拥有工作区")
	if err != nil {
		t.Fatal(err)
	}
	if err = r.BackfillWorkspace(ctx, owner, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	owner, err = r.Lookup(ctx, owner.Key)
	if err != nil || owner.Project == nil {
		t.Fatal(owner, err)
	}
	if _, err = r.CreateTask(ctx, "另一项任务", owner.Project.ID, AgentRole{}); !errors.Is(err, ErrWorkspace) {
		t.Fatalf("other task accepted private workspace: %v", err)
	}
}

func TestDefaultWorkspaceCleanup(t *testing.T) {
	ctx := t.Context()
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	custom, err := reg.RegisterWorkspace(ctx, "custom", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	task, err := reg.Create(ctx, "task")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "keep")
	if err := os.WriteFile(file, []byte("saved"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := reg.BackfillWorkspace(ctx, task, dir, true); err != nil {
		t.Fatal(err)
	}
	marked := func(id string) {
		t.Helper()
		if err := reg.MarkDeleting(ctx, id, ""); err != nil {
			t.Fatal(err)
		}
	}
	marked(task.ID)
	if err := reg.PruneDefaultWorkspaces(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, err := reg.Workspaces(ctx); err != nil || len(rows) != 2 {
		t.Fatalf("removed a pending deletion: %v %v", rows, err)
	}
	if err := reg.FinishDelete(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	shared, err := reg.CreateInWorkspace(ctx, "shared", custom.ID)
	if err != nil {
		t.Fatal(err)
	}
	marked(shared.ID)
	if err := reg.FinishDelete(ctx, shared.ID); err != nil {
		t.Fatal(err)
	}
	if rows, err := reg.Workspaces(ctx); err != nil || len(rows) != 1 || rows[0] != custom {
		t.Fatal(rows, err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "saved" {
		t.Fatal(string(data), err)
	}
}

func TestPruneLegacyDefaultWorkspaces(t *testing.T) {
	ctx := t.Context()
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	for _, id := range []string{"orphan", "scheduled", "bound"} {
		if _, err := reg.db.Exec("INSERT INTO workspaces(id,name,path,origin) VALUES(?,?,?,'default')", id, id, t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reg.db.Exec(`INSERT INTO schedules(id,title,prompt,next_at,interval_minutes,workspace_id) VALUES('p','p','p',1,0,'scheduled');
	INSERT INTO cards(route,id,source,title,workspace_id) VALUES('a','a','dashboard','a','bound')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := reg.PruneDefaultWorkspaces(ctx); err != nil {
			t.Fatal(err)
		}
		rows, err := reg.Workspaces(ctx)
		if err != nil || len(rows) != 2 || rows[0].ID != "bound" || rows[1].ID != "scheduled" {
			t.Fatal(rows, err)
		}
	}
}
