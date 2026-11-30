package cards

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDefinitionPinningAndOwnership(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { r.Close() }()
	role, err := r.CreateRole(ctx, "评审员", "核查证据")
	if err != nil {
		t.Fatal(err)
	}
	v1, err := r.SaveDefinition(ctx, "", 0, "发布评审", "指令一", role.ID)
	if err != nil {
		t.Fatal(err)
	}
	request := uuid.NewString()
	first, err := r.RunDefinition(ctx, v1.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	again, err := r.RunDefinition(ctx, v1.ID, request)
	if err != nil || again != first {
		t.Fatal("manual retry", err)
	}
	now := time.Now()
	if err = r.CreateSchedule(ctx, ScheduleInput{Title: "每次评审", Prompt: "旧指令", NextAt: now.Unix() + 1, IntervalMinutes: 1}, now); err != nil {
		t.Fatal(err)
	}
	plans, _ := r.Schedules(ctx)
	if err = r.SetScheduleDefinition(ctx, plans[0].ID, v1.ID); err != nil {
		t.Fatal(err)
	}
	if err = r.ActivateSchedule(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	hook := func(event string) (Execution, bool, error) {
		return r.AcceptWebhook(ctx, "releases", event, "订单", "", event, "", "work", v1.ID, true)
	}
	e1, created, err := hook("one")
	if err != nil || !created {
		t.Fatal(err)
	}
	// An older daemon marked manual runs as scheduled when reopening the store.
	if _, err = r.db.Exec("INSERT INTO task_origins SELECT card_id,'schedule' FROM manual_tasks WHERE definition_id=?", v1.ID); err != nil {
		t.Fatal(err)
	}
	r.Close()
	r, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	manual, err := r.Execution(ctx, ScheduleQueue, first)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := r.Lookup(ctx, manual.Key); err != nil || c.Origin != Dashboard {
		t.Fatalf("manual origin changed after restart: %q, %v", c.Origin, err)
	}
	v2, err := r.SaveDefinition(ctx, v1.ID, 1, "新名称", "指令二", "default")
	if err != nil || v2.Version != 2 {
		t.Fatal(err)
	}
	if _, err := r.SaveDefinition(ctx, v1.ID, 1, "冲突", "过时修改", "default"); !errors.Is(err, ErrVersion) {
		t.Fatal("stale write", err)
	}
	if e, replay, err := hook("one"); err != nil || replay || e.ID != e1.ID {
		t.Fatal("webhook retry", err)
	}
	if _, _, err = hook("two"); err != nil {
		t.Fatal(err)
	}
	if err = r.ActivateSchedule(ctx, now.Add(62*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = r.RunDefinition(ctx, v1.ID, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	runs, err := r.DefinitionRuns(ctx, v1.ID, 0)
	if err != nil || len(runs) != 6 {
		t.Fatal(runs, err)
	}
	seen := map[string]DefinitionRun{}
	for _, run := range runs {
		instance := ScheduleQueue
		if run.Trigger == "webhook" {
			instance = "releases"
		}
		e, err := r.Execution(ctx, instance, run.ExecutionID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Version == 1 && (!strings.Contains(e.Prompt, "指令一") || !strings.Contains(e.Prompt, "核查证据") || run.AgentID != role.ID) {
			t.Fatal("lost snapshot", run)
		}
		if run.Version == 2 && (!strings.Contains(e.Prompt, "指令二") || strings.Contains(e.Prompt, "核查证据")) {
			t.Fatal("wrong latest prompt", e.Prompt)
		}
		if other, ok := seen[run.Trigger]; ok {
			a, err := r.Lookup(ctx, other.Route)
			if err != nil {
				t.Fatal(err)
			}
			b, err := r.Lookup(ctx, run.Route)
			if err != nil {
				t.Fatal(err)
			}
			if a.ID != b.ID || (run.Trigger == "webhook") != (other.Route == run.Route) || other.Version == run.Version {
				t.Fatal("routing mismatch", other, run)
			}
		}
		seen[run.Trigger] = run
	}
	if len(seen) != 3 {
		t.Fatal(seen)
	}
}

func TestExecutionConversationLifetime(t *testing.T) {
	ctx := t.Context()
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	d, err := reg.SaveDefinition(ctx, "", 0, "日报", "整理进度", "default")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // initial and subsequent conversations have different representations
		req, err := reg.RunDefinition(ctx, d.ID, uuid.NewString())
		if err != nil {
			t.Fatal(err)
		}
		e, err := reg.Execution(ctx, ScheduleQueue, req)
		if err != nil {
			t.Fatal(err)
		}
		card, err := reg.Lookup(ctx, e.Key)
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.MarkConversationDelete(ctx, e.Key, card.ID, ""); err == nil {
			t.Fatal("permitted deletion with a queued execution")
		}
		if _, err := reg.ClaimExecution(ctx, ScheduleQueue, false); err != nil {
			t.Fatal(err)
		}
		if err := reg.MarkConversationDelete(ctx, e.Key, card.ID, ""); err == nil {
			t.Fatal("permitted deletion with a running execution")
		}
		if err := reg.CompleteExecution(ctx, e.ID, "completed", "done", "turn"); err != nil {
			t.Fatal(err)
		}
		if err := reg.MarkConversationDelete(ctx, e.Key, card.ID, ""); err != nil {
			t.Fatal(err)
		}
		if err := reg.FinishConversationDelete(ctx, card, e.Key); err != nil {
			t.Fatal(err)
		}
		runs, err := reg.DefinitionRuns(ctx, d.ID, 0)
		if err != nil || len(runs) == 0 || runs[0].Route != "" || runs[0].Status != "completed" {
			t.Fatal("invalid history after conversation deletion", runs, err)
		}
	}
}
