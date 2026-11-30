package cards

import (
	"database/sql"
	"errors"
	"testing"
)

func TestExecutionRecoveryAfterRestart(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	accept := func(instance, event string) Execution {
		t.Helper()
		e, fresh, err := r.AcceptTicket(ctx, instance, event, "ticket", "hello", "http://notify", dir)
		if err != nil || !fresh {
			t.Fatal("accept", err, fresh)
		}
		return e
	}
	finished := accept("desk", "1")
	running := accept("desk", "2")
	queued := accept("desk", "3")
	other := accept("other", "1")
	if other.CardID == finished.CardID {
		t.Fatal("sources share ticket binding")
	}
	claim := func(notify bool, want Execution) {
		t.Helper()
		e, err := r.ClaimExecution(ctx, "desk", notify)
		if e.ID != want.ID || err != nil {
			t.Fatalf("claim %+v, want %s: %v", e, want.ID, err)
		}
	}
	claim(false, finished)
	if err := r.CompleteExecution(ctx, finished.ID, "completed", "answer", "run"); err != nil {
		t.Fatal(err)
	}
	claim(true, finished)
	claim(false, running)
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err = r.RecoverExecutions(ctx); err != nil {
		t.Fatal(err)
	}
	e, created, err := r.AcceptTicket(ctx, "desk", "1", "ticket", "hello", "http://notify", dir)
	if err != nil || created || e.ID != finished.ID || e.Delivery != "failed" || e.Status != "completed" || e.Result != "answer" {
		t.Fatalf("lost completed receipt: %+v %v", e, err)
	}
	e, err = r.Execution(ctx, "desk", running.ID)
	if err != nil || e.Status != "interrupted" || e.Delivery != "pending" {
		t.Fatal(e, err)
	}
	claim(false, queued)
	if _, err = r.ClaimExecution(ctx, "desk", false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("interrupted event ran again", err)
	}
	claim(true, running)
}

func TestUnresolvedDeliveriesRemainActionableOutsideRecentHistory(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var first Execution
	for i := 0; i < 32; i++ {
		e, _, err := r.AcceptTicket(ctx, "test", string(rune('A'+i)), "same-ticket", "test", "http://notify", dir)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = e
			if _, err = r.db.ExecContext(ctx, "UPDATE executions SET delivery='failed' WHERE id=?", e.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	issues, err := r.FailedDeliveries(ctx)
	if err != nil || len(issues) != 1 || issues[0].Count != 1 {
		t.Fatal(issues, err)
	}
	page, err := r.CardExecutions(ctx, first.CardID)
	if err != nil || len(page) != 31 || page[0].ID != first.ID {
		t.Fatalf("missing failure outside latest 30: count=%d err=%v", len(page), err)
	}
	if err = r.RetryDelivery(ctx, "test", first.ID); err != nil {
		t.Fatal(err)
	}
	issues, err = r.FailedDeliveries(ctx)
	if err != nil || len(issues) != 0 {
		t.Fatal(issues, err)
	}
}
