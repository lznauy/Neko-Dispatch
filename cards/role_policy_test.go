package cards

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"strings"
	"testing"
)

func TestRolePolicyIsPinnedToExecution(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := t.Context()
	role, err := reg.CreateRoleWithPolicy(ctx, "Reviewer", "Read changes", RolePolicy{Model: "test/model", Approval: "allowlist", AllowedTools: "Read Search Read"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := reg.SaveDefinition(ctx, "", 0, "Review", "Summarize", role.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := reg.RunDefinition(ctx, d.ID, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	_, err = reg.SaveDefinition(ctx, d.ID, d.Version, d.Title, d.Instruction, "default")
	if err != nil {
		t.Fatal(err)
	}
	p, err := reg.ExecutionPolicy(ctx, id)
	if err != nil || p.Model != "test/model" || p.AllowedTools != "Read Search" {
		t.Fatalf("wrong pinned policy: %+v %v", p, err)
	}
	limits := p.LimitApprovals(map[string]bool{"Read": true, "Write": true})
	if !limits["Read"] || limits["Search"] || limits["Write"] {
		t.Fatal(limits)
	}
	if deny := (RolePolicy{Approval: "deny"}).LimitApprovals(nil); deny == nil || len(deny) != 0 {
		t.Fatal(deny)
	}
}

func TestManageNativeRole(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := t.Context()
	for _, bad := range []string{"../role.yaml", "user/../x", "--resume", "project/", "builtin/../coder", "builtin/"} {
		if _, err := reg.SaveRole(ctx, "", "role", "", RolePolicy{Package: bad}); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	role, err := reg.SaveRole(ctx, "", "Reader", "", RolePolicy{Package: "user/reader"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = reg.SaveRole(ctx, role.ID, "Project reader", "", RolePolicy{Package: "project/reader"}); !errors.Is(err, ErrDefinition) {
		t.Fatalf("saved hidden workspace-only preset: %v", err)
	}
	role, err = reg.SaveRole(ctx, role.ID, "Writer", "", RolePolicy{Package: "user/writer"})
	if err != nil {
		t.Fatal(err)
	}
	roles, err := reg.Roles(ctx)
	if err != nil || len(roles) != 2 || roles[1].Package != role.Package || roles[1].InUse {
		t.Fatal(roles, err)
	}
	if err := reg.DeleteRole(ctx, role.ID); err != nil {
		t.Fatal(err)
	}
	role, err = reg.SaveRole(ctx, "", "Explorer", "", RolePolicy{Package: "builtin/explore"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := reg.SaveDefinition(ctx, "", 0, "read", "summarize", role.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, p, err := reg.ChatTemplate(ctx, d.ID)
	if err != nil || p.Package != role.Package {
		t.Fatal(p, err)
	}
	if err := reg.DeleteRole(ctx, role.ID); err != ErrRoleInUse {
		t.Fatal(err)
	}
	if _, err := reg.SaveRole(ctx, role.ID, "changed", "", RolePolicy{Package: "user/writer"}); err != ErrRoleInUse {
		t.Fatal(err)
	}
	if err := reg.DeleteRole(ctx, "default"); err != ErrRoleInUse {
		t.Fatal(err)
	}
}

func TestTemplateUsesNativePackageWithoutRegistration(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := t.Context()
	if _, err := reg.CreateRole(ctx, "coder", "Existing custom role"); err != nil {
		t.Fatal(err)
	}
	const pkg = "builtin/coder"
	if _, err := reg.SaveDefinition(ctx, "missing-template", 1, "invalid", "check", pkg); err == nil {
		t.Fatal("invalid template saved")
	}
	roles, err := reg.Roles(ctx)
	if err != nil || len(roles) != 2 {
		t.Fatalf("failed save left a role: %v %v", roles, err)
	}
	for i := 0; i < 2; i++ {
		d, err := reg.SaveDefinition(ctx, "", 0, "Read code", "check", pkg)
		if err != nil {
			t.Fatal(err)
		}
		_, policy, err := reg.ChatTemplate(ctx, d.ID)
		if err != nil || policy.Package != pkg || d.AgentName != pkg {
			t.Fatal(d, policy, err)
		}
	}
	roles, err = reg.Roles(ctx)
	if err != nil || len(roles) != 3 {
		t.Fatal(roles, err)
	}
}

func TestSuperExecutorCannotBeSavedAsTemplateRole(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := t.Context()
	const executor = "builtin/test-delegate"
	reg.SetGlobalRoleValidator(func(_ context.Context, id string) error {
		if id == "user/missing" {
			return errors.New("package missing")
		}
		if id == executor {
			return errors.New("Super Agent only")
		}
		return nil
	})
	if _, err := reg.SaveRole(ctx, "", "Super", "", RolePolicy{Package: executor}); err == nil || !strings.Contains(err.Error(), "Super Agent") {
		t.Errorf("saved Super-only role configuration: %v", err)
	}
	if _, err := reg.SaveDefinition(ctx, "", 0, "运行", "检查", executor); err == nil || !strings.Contains(err.Error(), "Super Agent") {
		t.Errorf("saved template for Super-only role: %v", err)
	}
	if _, err := reg.SaveDefinition(ctx, "", 0, "运行", "检查", "user/missing"); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatal(err)
	}
	roles, err := reg.Roles(ctx)
	if err != nil || len(roles) != 1 {
		t.Fatalf("invalid save created role: %+v, %v", roles, err)
	}
	r, err := reg.CreateRole(ctx, "旧配置", "检查")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.db.ExecContext(ctx, "INSERT INTO role_packages(role_id,selector) VALUES(?,?)", r.ID, executor); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.SaveDefinition(ctx, "", 0, "旧配置", "检查", r.ID); err == nil || !strings.Contains(err.Error(), "Super Agent") {
		t.Fatalf("saved template through existing role ID: %v", err)
	}
	project, err := reg.CreateRole(ctx, "旧项目配置", "检查")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = reg.db.Exec("INSERT INTO role_packages VALUES(?,?)", project.ID, "project/reviewer"); err != nil {
		t.Fatal(err)
	}
	if _, err = reg.SaveDefinition(ctx, "", 0, "模板", "检查", project.ID); !errors.Is(err, ErrDefinition) {
		t.Fatal(err)
	}
	if _, err := reg.SaveDefinition(ctx, "", 0, "项目角色", "检查", "project/executor"); !errors.Is(err, ErrDefinition) {
		t.Fatal(err)
	}
}

func TestDeletedRootForgetsNativePolicy(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := t.Context()
	c, err := reg.Create(ctx, "task")
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetConversationRolePackage(ctx, c.Key, c.ID, RolePolicy{Package: "user/reviewer", Approval: "deny"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.MarkConversationDelete(ctx, c.Key, c.ID, "target"); err != nil {
		t.Fatal(err)
	}
	if err := reg.FinishConversationDelete(ctx, c, c.Key); err != nil {
		t.Fatal(err)
	}
	if p, err := reg.ConversationRolePackage(ctx, c.Key, c.ID); err != nil || p != (RolePolicy{}) {
		t.Fatal(p, err)
	}
}

func TestNativeRoleSelectorCannotBeRedirectedByPreset(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx := t.Context()
	role, err := r.SelectConversationRole(ctx, "user/reader")
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.CreateTask(ctx, "read", "", role)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.SetConversationRole(ctx, c.Key, c.ID, AgentRole{}); err != nil {
		t.Fatal(err)
	}
	if _, err = r.SaveRole(ctx, role.ID, "review", "", RolePolicy{Package: "user/writer"}); !errors.Is(err, ErrDefinition) {
		t.Fatalf("redirected native selector: %v", err)
	}
	got, err := r.SelectConversationRole(ctx, role.ID)
	if err != nil || got.Package != role.ID {
		t.Fatal(got, err)
	}
}

func TestLegacyRedirectedPresetKeepsTemplateAndFreesNativeSelector(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { r.Close() }()
	d, err := r.SaveDefinition(ctx, "", 0, "检查", "review", "user/reader")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.db.Exec("UPDATE role_packages SET selector='user/writer' WHERE role_id='user/reader'"); err != nil {
		t.Fatal(err)
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	old, err := r.Definition(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, policy, err := r.ChatTemplate(ctx, d.ID)
	if err != nil || old.AgentID == "user/reader" || policy.Package != "user/writer" {
		t.Fatal(old, policy, err)
	}
	native, err := r.SelectConversationRole(ctx, "user/reader")
	if err != nil || native.Package != "user/reader" {
		t.Fatal(native, err)
	}
}
