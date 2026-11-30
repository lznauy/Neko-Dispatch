package cards

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestScheduleTrialIsolationAndReplay(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { r.Close() }()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Truncate(time.Second)
	simulated := now.AddDate(0, 0, -7)
	due := now.Add(time.Hour)
	workspace, err := r.RegisterWorkspace(ctx, "项目", t.TempDir())
	must(err)
	resolve := func(c Card) (string, bool, error) {
		if c.Project != nil {
			return c.Project.Path, false, nil
		}
		return filepath.Join(dir, c.Key), true, nil
	}
	role, err := r.CreateRoleWithPolicy(ctx, "整理", "按材料汇总", RolePolicy{Model: "fixture", Approval: "allowlist", AllowedTools: "read"})
	must(err)
	def, err := r.SaveDefinition(ctx, "", 0, "周报", "weekly", role.ID)
	must(err)
	dest := PrivateRecipient{"bot", "user"}
	must(r.ObservePrivateContact(ctx, dest.Bot, dest.User))
	must(r.CreateSchedule(ctx, ScheduleInput{DefinitionID: def.ID, Title: "weekly job", WorkspaceID: workspace.ID, NextAt: due.Unix(), IntervalMinutes: 60, Destination: &dest, SkipIfBusy: true}, now))
	plans, err := r.Schedules(ctx)
	must(err)
	plan := plans[0].ID
	preview := func() TrialPreview {
		p, err := r.PreviewScheduleTrial(ctx, plan, simulated.Unix(), resolve)
		must(err)
		return p
	}
	p := preview()
	if p.Role != role.Name || p.Model != "fixture" || p.AllowedTools != "read" || p.WorkspacePath != workspace.Path {
		t.Fatal(p)
	}
	plans, err = r.Schedules(ctx)
	must(err)
	if plans[0].CardKey != "" || plans[0].LatestTrial != "" {
		t.Fatal("preview allocated task", plans)
	}
	req := uuid.NewString()
	_, err = r.SaveDefinition(ctx, def.ID, def.Version, def.Title, "updated instructions", role.ID)
	must(err)
	if _, err = r.RunScheduleTrial(ctx, plan, req, p.Revision, simulated.Unix(), resolve); !errors.Is(err, ErrTrialChanged) {
		t.Fatal("stale preview", err)
	}
	p = preview()
	receipt, err := r.RunScheduleTrial(ctx, plan, req, p.Revision, simulated.Unix(), resolve)
	must(err)
	repeat, err := r.RunScheduleTrial(ctx, plan, req, p.Revision, simulated.Unix(), resolve)
	must(err)
	if repeat != receipt {
		t.Fatal(repeat)
	}
	if _, err := r.RunScheduleTrial(ctx, plan, req, p.Revision, simulated.Add(time.Minute).Unix(), resolve); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	plans, err = r.Schedules(ctx)
	must(err)
	if plans[0].NextAt != due.Unix() || plans[0].LastStatus != "" || plans[0].LatestTrial != receipt.ID || *plans[0].Destination != dest {
		t.Fatal(plans)
	}
	// Recovery keeps the queue and the saved instructions. A trial cannot consume a due slot even with skip-if-busy.
	must(r.Close())
	r, err = Open(dir)
	must(err)
	trial, err := r.ClaimReady(ctx, []string{ScheduleQueue})
	must(err)
	if trial.ID != receipt.ID || trial.Key == receipt.CardKey || trial.Delivery != "none" || !strings.Contains(trial.Prompt, "updated instructions") || !strings.Contains(trial.Prompt, simulated.Format(time.RFC3339)) {
		t.Fatal(trial)
	}
	pol, err := r.ExecutionPolicy(ctx, trial.ID)
	must(err)
	if pol != role.RolePolicy {
		t.Fatal(pol)
	}
	must(r.ActivateSchedule(ctx, due))
	if _, err = r.ClaimReady(ctx, []string{ScheduleQueue}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("overlapping runs", err)
	}
	must(r.CompleteExecution(ctx, trial.ID, "completed", "试跑样稿", "trial-turn"))
	if _, _, _, err = r.ClaimPrivateDelivery(ctx, dest.Bot); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("trial delivery", err)
	}
	result, err := r.ExecutionResult(ctx, trial.CardID, trial.ID)
	must(err)
	if result.Source != "trial" || result.SimulatedAt != simulated.Unix() || result.Destination != nil {
		t.Fatal(result)
	}
	formal, err := r.ClaimReady(ctx, []string{ScheduleQueue})
	must(err)
	if formal.CardID != trial.CardID || formal.Key != receipt.CardKey || formal.Delivery != "waiting" || !strings.Contains(formal.Prompt, "updated instructions") {
		t.Fatal(formal)
	}
	must(r.CompleteExecution(ctx, formal.ID, "completed", "正式周报", "formal-turn"))
	id, user, body, err := r.ClaimPrivateDelivery(ctx, dest.Bot)
	must(err)
	if id != formal.ID || user != dest.User || body != "正式周报" {
		t.Fatal(id, user, body)
	}
	must(r.CompleteDelivery(ctx, id, "delivered", ""))
	must(r.SetScheduleEnabled(ctx, plan, false, now))
	follow := preview()
	_, err = r.RunScheduleTrial(ctx, plan, uuid.NewString(), follow.Revision, simulated.Unix(), resolve)
	must(err)
	plans, err = r.Schedules(ctx)
	must(err)
	if !plans[0].Paused || plans[0].NextAt != due.Add(time.Hour).Unix() || plans[0].LastStatus != "completed" {
		t.Fatal(plans)
	}
}

func TestInlineTrialOneShot(t *testing.T) {
	ctx := t.Context()
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	now := time.Now().Truncate(time.Second)
	due := now.Add(time.Hour)
	if err = r.CreateSchedule(ctx, ScheduleInput{Title: "once", Prompt: "count", NextAt: due.Unix()}, now); err != nil {
		t.Fatal(err)
	}
	plans, _ := r.Schedules(ctx)
	plan := plans[0].ID
	resolve := func(c Card) (string, bool, error) { return filepath.Join("work", c.Key), true, nil }
	p, err := r.PreviewScheduleTrial(ctx, plan, now.Unix(), resolve)
	if err != nil {
		t.Fatal(err)
	}
	if p.Instruction != "count" || p.Role == "" {
		t.Fatal(p)
	}
	run, err := r.RunScheduleTrial(ctx, plan, uuid.NewString(), p.Revision, now.Unix(), resolve)
	if err != nil {
		t.Fatal(err)
	}
	if p.WorkspacePath != filepath.Join("work", run.CardKey) {
		t.Fatal(p, run)
	}
	plans, _ = r.Schedules(ctx)
	if !plans[0].Enabled || plans[0].LastStatus != "" {
		t.Fatal(plans)
	}
	e, err := r.ClaimReady(ctx, []string{ScheduleQueue})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.CompleteExecution(ctx, e.ID, "completed", "done", ""); err != nil {
		t.Fatal(err)
	}
	data, err := r.ExecutionResult(ctx, e.CardID, e.ID)
	if err != nil || data.Source != "trial" {
		t.Fatal(data, err)
	}
	if err = r.ActivateSchedule(ctx, due); err != nil {
		t.Fatal(err)
	}
	plans, _ = r.Schedules(ctx)
	if plans[0].Enabled || plans[0].LastStatus != "queued" {
		t.Fatal(plans)
	}
}
