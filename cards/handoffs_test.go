package cards

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func TestHandoffPersistsInputsAndRetriesWithoutRecreatingConversation(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	reg, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { reg.Close() }()
	src, _, err := reg.AcceptTicket(ctx, "desk", "opened", "A-1", "make draft", "http://notify", dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = reg.ClaimReady(ctx, []string{"desk"}); err != nil {
		t.Fatal(err)
	}
	role, err := reg.CreateRoleWithPolicy(ctx, "复核", "只核对数据", RolePolicy{Model: "review-model", Approval: "deny"})
	if err != nil {
		t.Fatal(err)
	}
	fid := strings.Repeat("1", 64)
	input := HandoffInput{CardID: src.CardID, RoleID: role.ID, RequestID: uuid.NewString(), Note: "核对数字", FileIDs: []string{fid}}
	files := []HandoffFile{{ID: fid, Path: "周报.md", Body: "版本 A"}}
	if _, err := reg.Handoff(ctx, src.ID, input, files, role); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err = reg.CompleteExecution(ctx, src.ID, "completed", "已完成初稿", "sid/run"); err != nil {
		t.Fatal(err)
	}
	wrong := input
	wrong.CardID = "other"
	if _, err := reg.Handoff(ctx, src.ID, wrong, files, role); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	invalid := input
	invalid.RoleID = "missing"
	if _, err := reg.Handoff(ctx, src.ID, invalid, files, role); !errors.Is(err, ErrHandoff) {
		t.Fatal(err)
	}
	if _, err := reg.Handoff(ctx, src.ID, input, []HandoffFile{{ID: fid, Path: "large", Body: strings.Repeat("x", MaxHandoffBytes)}}, role); !errors.Is(err, ErrHandoffSize) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	receipts := make(chan HandoffReceipt, 6)
	for range cap(receipts) {
		wg.Go(func() {
			in := input
			in.FileIDs = []string{fid}
			receipt, err := reg.Handoff(ctx, src.ID, in, files, role)
			if err != nil {
				t.Error(err)
				return
			}
			receipts <- receipt
		})
	}
	wg.Wait()
	close(receipts)
	first := <-receipts
	if first.ID == "" || first.Route == src.Key {
		t.Fatal(first)
	}
	for v := range receipts {
		if v != first {
			t.Fatal(v, first)
		}
	}
	if err = reg.Close(); err != nil {
		t.Fatal(err)
	}
	reg, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	again, err := reg.Handoff(ctx, src.ID, input, nil, role)
	if err != nil || again != first {
		t.Fatal(again, err)
	}
	changed := input
	changed.Note = "changed"
	if _, err := reg.Handoff(ctx, src.ID, changed, files, role); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	queued, err := reg.ClaimReady(ctx, []string{HandoffQueue})
	if err != nil || queued.CardID != src.CardID || queued.Key != first.Route || queued.Delivery != "none" || queued.Callback != "" {
		t.Fatal(queued, err)
	}
	for _, part := range []string{"只核对数据", "核对数字", "已完成初稿", "周报.md", "版本 A"} {
		if !strings.Contains(queued.Prompt, part) {
			t.Fatal(queued.Prompt)
		}
	}
	if _, err := reg.Execution(ctx, "desk", first.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("external source can read handoff", err)
	}
	p, err := reg.ExecutionPolicy(ctx, first.ID)
	if err != nil || p != role.RolePolicy {
		t.Fatal(p, err)
	}
	h, err := reg.HandoffConversation(ctx, first.Route, src.CardID)
	if err != nil || h.RolePolicy != p || !h.Waiting() {
		t.Fatal(h, err)
	}
	task, err := reg.Lookup(ctx, first.Route)
	if err != nil || task.ID != src.CardID || task.Origin != External {
		t.Fatal(task, err)
	}
	threads, err := reg.Conversations(ctx, task)
	if err != nil || len(threads) != 2 {
		t.Fatal(threads, err)
	}
	if err = reg.CompleteExecution(ctx, first.ID, "completed", "已复核", ""); err != nil {
		t.Fatal(err)
	}
	child, err := reg.ExecutionResult(ctx, src.CardID, first.ID)
	if err != nil || child.Source != "handoff" || child.Trigger != role.Name || child.ConversationKey != first.Route {
		t.Fatal(child, err)
	}
	rel, err := reg.HandoffInfo(ctx, child)
	if err != nil || rel.Parent != src.ID || len(rel.Files) != 1 || rel.Files[0].Path != files[0].Path || rel.Note != input.Note {
		t.Fatal(rel, err)
	}
	parent, err := reg.ExecutionResult(ctx, src.CardID, src.ID)
	if err != nil {
		t.Fatal(err)
	}
	rel, err = reg.HandoffInfo(ctx, parent)
	if err != nil || len(rel.Children) != 1 || rel.Children[0].ID != first.ID || rel.Children[0].Status != "completed" {
		t.Fatal(rel, err)
	}
	if err = reg.MarkDeleting(ctx, task.ID, "{}"); err != nil {
		t.Fatal(err)
	}
	if err = reg.FinishDelete(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = reg.db.QueryRow("SELECT COUNT(*) FROM execution_handoffs").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
