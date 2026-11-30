package cards

import (
	"database/sql"
	"errors"
	"testing"
)

func TestTaskRenameKeepsConversationIdentity(t *testing.T) {
	dir := t.TempDir()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	task, err := r.Create(ctx, "旧名")
	if err != nil {
		t.Fatal(err)
	}
	child, err := r.NewConversation(ctx, task.Key, task.ID, "子对话")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Rename(ctx, task.Key, "stale", "错误"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if err := r.Rename(ctx, task.Key, task.ID, "新名"); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, key := range []string{task.Key, child.Key} {
		got, err := r.Lookup(ctx, key)
		if err != nil || got.ID != task.ID || got.Key != task.Key || got.Title != "新名" {
			t.Fatal(got, err)
		}
	}
	if err := r.MarkDeleting(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.Rename(ctx, task.Key, task.ID, "删除中"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}
