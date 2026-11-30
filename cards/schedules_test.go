package cards

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestScheduleReusesCardAcrossRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	reg, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { reg.Close() }()
	now := time.Unix(1700000000, 0)
	w, err := reg.RegisterWorkspace(ctx, "巡检目录", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := ScheduleInput{WorkspaceID: w.ID, Title: "巡检", Prompt: "检查昨日记录", NextAt: now.Unix() + 10, IntervalMinutes: 1}
	if err := reg.CreateSchedule(ctx, in, now); err != nil {
		t.Fatal(err)
	}
	if err := reg.ActivateSchedule(ctx, now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("early activation", err)
	}
	cs, err := reg.List(ctx)
	if err != nil || len(cs) != 0 {
		t.Fatal("premature card", err)
	}
	if err := reg.ActivateSchedule(ctx, now.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	first, err := reg.ClaimExecution(ctx, ScheduleQueue, false)
	if err != nil {
		t.Fatal(err)
	}
	wantPrompt := func(due int64) string {
		return in.Prompt + "\n\n本次计划触发时间：" + time.Unix(due, 0).Format(time.RFC3339)
	}
	if first.Prompt != wantPrompt(in.NextAt) {
		t.Fatal(first)
	}
	reg.Close()
	reg, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.RecoverExecutions(ctx); err != nil {
		t.Fatal(err)
	}
	later := now.Add(4 * time.Minute)
	if err := reg.ActivateSchedule(ctx, later); err != nil {
		t.Fatal(err)
	}
	if err := reg.ActivateSchedule(ctx, later); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("duplicate activation", err)
	}
	second, err := reg.ClaimExecution(ctx, ScheduleQueue, false)
	if err != nil {
		t.Fatal(err)
	}
	// Recovery selects the latest missed slot, even when execution starts later.
	if second.Prompt != wantPrompt(in.NextAt+3*60) {
		t.Fatal(second.Prompt)
	}
	cs, err = reg.List(ctx)
	if err != nil || len(cs) != 1 || cs[first.Key].Project == nil || cs[first.Key].Project.ID != w.ID || second.CardID != first.CardID || second.Key == first.Key {
		t.Fatalf("wrong targets: %v %v %v", cs, first, second)
	}
	convs, err := reg.Conversations(ctx, cs[first.Key])
	if err != nil || len(convs) != 2 || convs[0].Key != first.Key || convs[1].Key != second.Key {
		t.Fatalf("wrong conversations %v %v", convs, err)
	}
	if err := reg.DeleteSchedule(ctx, first.Ticket); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Lookup(ctx, second.Key); err != nil {
		t.Fatal("plan deletion removed the conversation", err)
	}
}

func TestDeletingBoundCardRemovesPlan(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := context.Background()
	now := time.Now()
	if err := reg.CreateSchedule(ctx, ScheduleInput{Title: "一次", Prompt: "执行", NextAt: now.Unix() + 2}, now); err != nil {
		t.Fatal(err)
	}
	if err := reg.ActivateSchedule(ctx, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	plans, err := reg.Schedules(ctx)
	if err != nil || len(plans) != 1 || plans[0].Enabled {
		t.Fatal(plans, err)
	}
	if err := reg.SetScheduleEnabled(ctx, plans[0].ID, true, now); !errors.Is(err, ErrScheduleEnded) {
		t.Fatal("completed plan reopened", err)
	}
	card, err := reg.Lookup(ctx, plans[0].CardKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.MarkDeleting(ctx, card.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := reg.FinishDelete(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	plans, err = reg.Schedules(ctx)
	if err != nil || len(plans) != 0 {
		t.Fatal(plans, err)
	}
}

func TestRepeatingPlansOverlap(t *testing.T) {
	for _, skip := range []bool{false, true} {
		r, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		ctx := t.Context()
		now := time.Now()
		if err = r.CreateSchedule(ctx, ScheduleInput{Title: "test", Prompt: "go", NextAt: now.Unix() + 1, IntervalMinutes: 1, SkipIfBusy: skip}, now); err != nil {
			t.Fatal(err)
		}
		activate := func(seconds int) {
			t.Helper()
			if err := r.ActivateSchedule(ctx, now.Add(time.Duration(seconds)*time.Second)); err != nil {
				t.Fatal(err)
			}
		}
		activate(1)
		first, err := r.ClaimReady(ctx, []string{ScheduleQueue})
		if err != nil {
			t.Fatal(err)
		}
		activate(61)
		if _, err = r.ClaimReady(ctx, []string{ScheduleQueue}); !errors.Is(err, sql.ErrNoRows) {
			t.Fatal("overlap", err)
		}
		if err = r.CompleteExecution(ctx, first.ID, "completed", "", ""); err != nil {
			t.Fatal(err)
		}
		next, err := r.ClaimReady(ctx, []string{ScheduleQueue})
		if skip {
			if !errors.Is(err, sql.ErrNoRows) {
				t.Fatal("skipped slot queued", err)
			}
			activate(121)
			next, err = r.ClaimReady(ctx, []string{ScheduleQueue})
		}
		if err != nil || next.CardID != first.CardID || next.Key == first.Key {
			t.Fatal(next, err)
		}
		card, err := r.Lookup(ctx, first.Key)
		if err != nil {
			t.Fatal(err)
		}
		convs, err := r.Conversations(ctx, card)
		if err != nil || len(convs) != 2 {
			t.Fatal(convs, err)
		}
		r.Close()
	}
}

func TestPausedScheduleSkipsMissedSlots(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	reg, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { reg.Close() }()
	now := time.Unix(1700000000, 0)
	for _, minutes := range []int64{0, 2} {
		err = reg.CreateSchedule(ctx, ScheduleInput{Title: "测试", Prompt: "记录", NextAt: now.Unix() + 30, IntervalMinutes: minutes}, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	plans, err := reg.Schedules(ctx)
	if err != nil || len(plans) != 2 {
		t.Fatal(plans, err)
	}
	for _, p := range plans {
		if err := reg.SetScheduleEnabled(ctx, p.ID, false, now); err != nil {
			t.Fatal(err)
		}
	}
	reg.Close()
	reg, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	resume := now.Add(5 * time.Minute)
	if err := reg.ActivateSchedule(ctx, resume); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	plans, err = reg.Schedules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plans {
		if !p.Paused || p.Enabled {
			t.Fatalf("pause lost: %+v", p)
		}
		err := reg.SetScheduleEnabled(ctx, p.ID, true, resume)
		if p.IntervalMinutes == 0 {
			if !errors.Is(err, ErrScheduleEnded) {
				t.Fatal("expired one-shot", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	next := now.Add(390 * time.Second)
	if err := reg.ActivateSchedule(ctx, next.Add(-time.Second)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("unexpected catch-up", err)
	}
	if err := reg.ActivateSchedule(ctx, next); err != nil {
		t.Fatal(err)
	}
	if err := reg.ActivateSchedule(ctx, next); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("duplicate slot", err)
	}
}

func TestManualScheduleKeepsCreationCadence(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := t.Context()
	now := time.Unix(1700000000, 0)
	plan := ScheduleInput{Title: "巡检", Prompt: "检查", IntervalMinutes: 60, SkipIfBusy: true}
	if err := reg.CreateSchedule(ctx, plan, now); err != nil {
		t.Fatal(err)
	}
	plans, err := reg.Schedules(ctx)
	if err != nil || len(plans) != 1 || plans[0].NextAt != now.Unix()+3600 {
		t.Fatal(plans, err)
	}
	id := plans[0].ID
	const key = "a5738a61-34a5-4064-9b9a-6a0df6ea6f32"
	first, err := reg.RunScheduleNow(ctx, id, key, now)
	if err != nil || first.ID == "" || first.CardKey == "" {
		t.Fatal(first, err)
	}
	again, err := reg.RunScheduleNow(ctx, id, key, now.Add(time.Second))
	if err != nil || again != first {
		t.Fatal(again, err)
	}
	_, err = reg.RunScheduleNow(ctx, id, "fdd6e631-ad1f-4f39-8752-aa75eba322a2", now)
	if !errors.Is(err, ErrScheduleBusy) {
		t.Fatal(err)
	}
	after, err := reg.Schedules(ctx)
	if err != nil || after[0].NextAt != plans[0].NextAt || after[0].CardKey != first.CardKey {
		t.Fatal(after, err)
	}
	if _, err := reg.CancelQueuedExecution(ctx, ScheduleQueue, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := reg.ActivateSchedule(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	history, err := reg.Schedules(ctx)
	if err != nil || history[0].NextAt != now.Unix()+7200 || history[0].CardKey != first.CardKey {
		t.Fatal(history, err)
	}
}
