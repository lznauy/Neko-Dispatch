package cards

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestSchedulePinsPrivateRecipientAcrossRetryAndRestart(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	reg, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { reg.Close() }()
	now := time.Now()
	a := PrivateRecipient{"bot-a", "alice"}
	b := PrivateRecipient{"bot-b", "bob"}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(reg.ObservePrivateContact(ctx, a.Bot, a.User))
	must(reg.ObservePrivateContact(ctx, b.Bot, b.User))
	plan := ScheduleInput{Title: "Weekly", Prompt: "weekly report", IntervalMinutes: 1, NextAt: now.Unix() + 1, Destination: &PrivateRecipient{a.Bot, b.User}}
	if err := reg.CreateSchedule(ctx, plan, now); !errors.Is(err, ErrRecipient) {
		t.Fatalf("cross-bot address %v", err)
	}
	plan.Destination = &a
	must(reg.CreateSchedule(ctx, plan, now))
	activate := func(at time.Time) Execution {
		t.Helper()
		must(reg.ActivateSchedule(ctx, at))
		e, err := reg.ClaimExecution(ctx, ScheduleQueue, false)
		must(err)
		return e
	}
	first := activate(now.Add(time.Second))
	must(reg.SetScheduleDestination(ctx, first.Ticket, &b))
	must(reg.CompleteExecution(ctx, first.ID, "completed", "saved report", "turn"))
	must(reg.Close())
	reg, err = Open(dir)
	must(err)
	must(reg.RecoverExecutions(ctx))
	claim := func(dest PrivateRecipient) {
		t.Helper()
		id, u, text, err := reg.ClaimPrivateDelivery(ctx, dest.Bot)
		must(err)
		if u != dest.User || text != "saved report" || id != first.ID {
			t.Fatal(id, u, text)
		}
	}
	noJob := func(bot string) {
		t.Helper()
		_, _, _, err := reg.ClaimPrivateDelivery(ctx, bot)
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatal("unexpected delivery", bot, err)
		}
	}
	noJob(b.Bot)
	claim(a)
	noJob(a.Bot)
	must(reg.RecoverExecutions(ctx))
	noJob(a.Bot)
	result, err := reg.ExecutionResult(ctx, first.CardID, first.ID)
	must(err)
	if result.Destination == nil || *result.Destination != a || result.Delivery != "failed" || result.Status != "completed" {
		t.Fatal(result)
	}
	must(reg.RetryDelivery(ctx, ScheduleQueue, first.ID))
	claim(a)
	must(reg.CompleteDelivery(ctx, first.ID, "delivered", ""))
	if err := reg.RetryDelivery(ctx, ScheduleQueue, first.ID); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	second := activate(now.Add(61 * time.Second))
	must(reg.CompleteExecution(ctx, second.ID, "failed", "error text", "turn2"))
	noJob(b.Bot)
	third := activate(now.Add(121 * time.Second))
	must(reg.RecoverExecutions(ctx))
	noJob(b.Bot)
	if third.CardID != first.CardID || third.Key == first.Key {
		t.Fatal(third)
	}
	must(reg.SetScheduleDestination(ctx, first.Ticket, nil))
	last := activate(now.Add(181 * time.Second))
	must(reg.CompleteExecution(ctx, last.ID, "completed", "local only", "turn4"))
	noJob(a.Bot)
	noJob(b.Bot)
}
