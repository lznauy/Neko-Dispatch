package router

import (
	"context"
	"errors"
	"nekodispatch/cards"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"nekodispatch/session"
	"nekodispatch/wecom"
)

func TestUnavailableWorkspaceDoesNotStartWorker(t *testing.T) {
	base := t.TempDir()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "chat"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	r := New(Options{DataDir: t.TempDir(), WorkDirBase: base, Session: session.Options{Bin: bin}}, nil)
	defer r.Close()
	if _, err := r.sessionFor(t.Context(), "chat"); err == nil {
		t.Fatal("started a worker without its configured workspace")
	}
}

func TestReadWorkspaceFile(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "report")
	if err := os.WriteFile(path, []byte("report"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, "report"} {
		if got, err := readWorkspaceFile(base, name); err != nil || string(got) != "report" {
			t.Fatalf("read %q: %q, %v", name, got, err)
		}
	}
	if _, err := readWorkspaceFile(base, "."); err == nil {
		t.Fatal("directory accepted as a file")
	}
	if err := os.Truncate(path, wecom.MaxMediaBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := readWorkspaceFile(base, path); err == nil {
		t.Fatal("oversize file accepted")
	}
}

func TestBoundTaskStartsAndResumesInItsProject(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	data, root := t.TempDir(), t.TempDir()
	reg, err := cards.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	project, err := reg.RegisterWorkspace(ctx, "项目", root)
	if err != nil {
		t.Fatal(err)
	}
	task, err := reg.CreateInWorkspace(ctx, "手动任务", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	conv, err := reg.NewConversation(ctx, task.Key, task.ID, "后续")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "headless")
	if err = os.WriteFile(bin, []byte(`#!/bin/sh
sid="worker-$$"
mode=new
if [ "$2" = "--resume" ]; then sid="$3"; mode=resumed; printf '{"type":"system","subtype":"session_bound","session_id":"%s"}\n' "$sid"; fi
while IFS= read -r frame; do
  case "$frame" in
    *'"method":"initialize"'*)
      id=$(printf '%s' "$frame" | grep -o '"request_id":"[^"]*"' | head -1 | cut -d'"' -f4)
      printf '{"type":"control_response","request_id":"%s","ok":true,"result":{"protocol_version":"nekocode-headless/3","session_id":"%s","model":{"provider":"openai","model":"test"},"methods":[]}}\n' "$id" "$sid"
      continue ;;
  esac
  printf '{"type":"system","subtype":"init","protocol_version":"nekocode-headless/3","session_id":"%s","model":{"provider":"openai","model":"test"}}\n' "$sid"
  printf '{"type":"result","session_id":"%s","ok":true,"stop_reason":"completed","result":"%s:%s"}\n' "$sid" "$mode" "$PWD"
done
`), 0700); err != nil {
		t.Fatal(err)
	}
	opts := Options{Session: session.Options{Bin: bin}, Cards: reg, DataDir: data, SharedWorkDir: t.TempDir()}
	ids := map[string]string{}
	for _, mode := range []string{"new", "resumed"} {
		func() {
			r := New(opts, nil)
			defer r.Close()
			for _, key := range []string{task.Key, conv.Key} {
				rec, err := r.AskCard(ctx, ctx, key, task.ID, "check")
				if err != nil || rec.ResultText != mode+":"+project.Path || rec.SessionID == "" {
					t.Fatalf("%s: %q, %v", mode, rec.ResultText, err)
				}
				if mode == "resumed" && ids[key] != rec.SessionID {
					t.Fatal("session changed on resume")
				}
				ids[key] = rec.SessionID
			}
		}()
	}
	if ids[task.Key] == ids[conv.Key] {
		t.Fatal("conversations share an identity")
	}
	if err = os.Rename(root, root+"-moved"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Rename(root+"-moved", root) })
	r := New(opts, nil)
	defer r.Close()
	if _, err := r.AskCard(ctx, ctx, task.Key, task.ID, "missing"); err == nil {
		t.Fatal("silently changed directories")
	}
}

func TestDefaultWorkspaceIsLazyAndSharedOnlyWithinTask(t *testing.T) {
	data := t.TempDir()
	reg, err := cards.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	r := New(Options{DataDir: data, Cards: reg}, nil)
	defer r.Close()
	task, err := reg.Create(t.Context(), "默认目录")
	if err != nil {
		t.Fatal(err)
	}
	thread, err := reg.NewConversation(t.Context(), task.Key, task.ID, "第二段")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(data, "workspaces", task.Key)
	path, perTask, err := r.WorkspacePath(task)
	if err != nil || path != want || !perTask {
		t.Fatal(path, perTask, err)
	}
	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Fatalf("preview created the directory: %v", err)
	}
	for _, key := range []string{task.Key, thread.Key} {
		path, err := r.messageDir(t.Context(), key, "")
		if err != nil || path != want {
			t.Fatal(path, err)
		}
	}
	second, err := reg.Create(t.Context(), "另一任务")
	if err != nil {
		t.Fatal(err)
	}
	other, err := r.cardDir(second)
	if err != nil || other == want || filepath.Dir(other) != filepath.Dir(want) {
		t.Fatal(other, err)
	}
}

func TestWorkspaceBindingKeepsConversationDirectoriesStable(t *testing.T) {
	data := t.TempDir()
	reg, err := cards.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	r := New(Options{DataDir: data, Cards: reg}, nil)
	defer r.Close()
	ctx := t.Context()
	first, err := reg.CreateWorkspace(ctx, "项目一", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := reg.CreateWorkspace(ctx, "项目二", "")
	if err != nil {
		t.Fatal(err)
	}
	task, err := reg.Create(ctx, "未执行")
	if err != nil {
		t.Fatal(err)
	}
	thread, err := reg.NewConversation(ctx, task.Key, task.ID, "新对话")
	if err != nil {
		t.Fatal(err)
	}
	release := r.reserveInput(thread.Key)
	if err := r.BindWorkspace(ctx, task.Key, task.ID, first.ID); !errors.Is(err, cards.ErrWorkspaceBinding) {
		t.Fatal(err)
	}
	release()
	if err := r.BindWorkspace(ctx, task.Key, task.ID, first.ID); !errors.Is(err, cards.ErrWorkspaceBinding) {
		t.Fatal(err)
	}
	if err := r.BindWorkspace(ctx, task.Key, task.ID, second.ID); !errors.Is(err, cards.ErrWorkspaceBinding) {
		t.Fatal(err)
	}
	for _, key := range []string{task.Key, thread.Key} {
		p, err := r.messageDir(ctx, key, "")
		if err != nil || p != filepath.Join(data, "workspaces", task.Key) {
			t.Fatal(p, err)
		}
	}
	named, err := reg.CreateInWorkspace(ctx, "指定项目", first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.BindWorkspace(ctx, named.Key, named.ID, second.ID); !errors.Is(err, cards.ErrWorkspaceBinding) {
		t.Fatalf("changed explicitly selected workspace: %v", err)
	}
	started, err := reg.Create(ctx, "已有子对话记录")
	if err != nil {
		t.Fatal(err)
	}
	other, err := reg.NewConversation(ctx, started.Key, started.ID, "已执行")
	if err != nil {
		t.Fatal(err)
	}
	r.saveSessionID(other.Key, "saved")
	if err := r.BindWorkspace(ctx, started.Key, started.ID, second.ID); !errors.Is(err, cards.ErrWorkspaceBinding) {
		t.Fatal(err)
	}
	path, err := r.cardDir(started)
	if err != nil {
		t.Fatal(err)
	}
	current, err := reg.RegisterWorkspace(ctx, "现有目录", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.BindWorkspace(ctx, started.Key, started.ID, current.ID); err != nil {
		t.Fatal(err)
	}
	if sid, err := r.BoundSession(other.Key); err != nil || sid != "saved" {
		t.Fatal(sid, err)
	}
}

func TestBackfillHistoricalWorkspaces(t *testing.T) {
	ctx := t.Context()
	data, project := t.TempDir(), t.TempDir()
	reg, err := cards.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	rt := New(Options{DataDir: data, Cards: reg}, nil)
	defer rt.Close()

	alias := filepath.Join(t.TempDir(), "项目链接")
	if err := os.Symlink(project, alias); err != nil {
		t.Fatal(err)
	}
	for key, path := range map[string]string{"old-group": project, "old-private": alias} {
		if _, err := reg.ImportGroup(ctx, key, path); err != nil {
			t.Fatal(err)
		}
	}
	registered, err := reg.RegisterWorkspace(ctx, "团队共享项目", project)
	if err != nil {
		t.Fatal(err)
	}
	existing, err := reg.CreateInWorkspace(ctx, "已绑定", registered.ID)
	if err != nil {
		t.Fatal(err)
	}
	lazy, err := reg.Create(ctx, "尚未运行")
	if err != nil {
		t.Fatal(err)
	}
	task, err := reg.Create(ctx, "曾运行的任务")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := rt.cardDir(task)
	if err != nil {
		t.Fatal(err)
	}
	conv, err := reg.NewConversation(ctx, task.Key, task.ID, "已有对话")
	if err != nil {
		t.Fatal(err)
	}
	rt.saveSessionID(conv.Key, "original-session")
	hook, _, err := reg.RouteWebhook(ctx, "hook", "event", "subject", "run", "payload", "", t.TempDir(), cards.WebhookRoute{Matched: true})
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := reg.Lookup(ctx, hook.Key)
	if err != nil {
		t.Fatal(err)
	}
	ticketPath, err := rt.cardDir(ticket)
	if err != nil {
		t.Fatal(err)
	}

	bad, err := reg.Create(ctx, "子目录为链接")
	if err != nil {
		t.Fatal(err)
	}
	badPath, _, err := rt.WorkspacePath(bad)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(project, badPath); err != nil {
		t.Fatal(err)
	}
	if err = rt.BackfillWorkspaces(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"old-group", "old-private", existing.Key} {
		c, err := reg.Lookup(ctx, key)
		if err != nil || c.Project == nil || *c.Project != registered {
			t.Fatal(c, err)
		}
	}
	for key, path := range map[string]string{task.Key: resolved, conv.Key: resolved, ticket.Key: ticketPath} {
		c, err := reg.Lookup(ctx, key)
		if err != nil || c.Project == nil || c.Project.Path != path || c.Project.Name != filepath.Base(path) || c.Project.Origin != "default" {
			t.Fatal(c, err)
		}
	}
	before, err := reg.Workspaces(ctx)
	if err != nil || len(before) != 3 {
		t.Fatal(before, err)
	}
	if err = rt.BackfillWorkspaces(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := reg.Workspaces(ctx)
	if err != nil || !slices.Equal(before, after) {
		t.Fatal(after, err)
	}
	if sid, err := rt.BoundSession(conv.Key); err != nil || sid != "original-session" {
		t.Fatal(sid, err)
	}
	if path, _, err := rt.WorkspacePath(lazy); err != nil {
		t.Fatal(err)
	} else if _, err = os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created directory: %v", err)
	}
	for _, key := range []string{lazy.Key, bad.Key} {
		c, err := reg.Lookup(ctx, key)
		if err != nil || c.Project != nil {
			t.Fatal(c, err)
		}
	}
	if _, err = rt.cardDir(lazy); err != nil {
		t.Fatal(err)
	}
	if err = rt.BackfillWorkspaces(ctx); err != nil {
		t.Fatal(err)
	}
	c, err := reg.Lookup(ctx, lazy.Key)
	if err != nil || c.Project == nil {
		t.Fatal(c, err)
	}
}

func TestBackfillSharedDirectoryRemainsReusable(t *testing.T) {
	ctx := t.Context()
	data, shared := t.TempDir(), t.TempDir()
	reg, err := cards.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	c, err := reg.Create(ctx, "使用共享目录")
	if err != nil {
		t.Fatal(err)
	}
	rt := New(Options{DataDir: data, SharedWorkDir: shared, Cards: reg}, nil)
	defer rt.Close()
	if err := rt.BackfillWorkspaces(ctx); err != nil {
		t.Fatal(err)
	}
	requireShared := func() cards.Workspace {
		t.Helper()
		bound, err := reg.Lookup(ctx, c.Key)
		if err != nil || bound.Project == nil || bound.Project.Path != shared {
			t.Fatal(bound, err)
		}
		if _, err := reg.SourceWorkspace(ctx, bound.Project.ID); err != nil {
			t.Fatalf("shared directory treated as private: %v", err)
		}
		return *bound.Project
	}
	w := requireShared()
	// Simulate the older migration marking this same directory private.
	if err := reg.RepairWorkspaceOrigin(ctx, w.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := rt.BackfillWorkspaces(ctx); err != nil {
		t.Fatal(err)
	}
	if again := requireShared(); again.ID != w.ID {
		t.Fatal(again)
	}
}
