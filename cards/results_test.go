package cards

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestExecutionHistoryAndReview(t *testing.T) {
	ctx := t.Context()
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	result := strings.Repeat("报", 220)
	var first Execution
	for i := 0; i < 32; i++ {
		e, _, err := r.RouteWebhook(ctx, "orders", fmt.Sprint(i), "subject", "private instruction", "payload", "http://notify", "work", WebhookRoute{Matched: true, EventType: "opened"})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = e
		}
	}
	if _, err := r.db.Exec("UPDATE executions SET status='interrupted',delivery='failed',result=? WHERE id=?", result, first.ID); err != nil {
		t.Fatal(err)
	}
	history, err := r.ExecutionHistory(ctx, first.CardID, 0, false)
	if err != nil || len(history) != 31 {
		t.Fatal(len(history), err)
	}
	older, err := r.ExecutionHistory(ctx, first.CardID, history[29].Cursor, false)
	if err != nil || len(older) != 2 || older[1].ID != first.ID || len([]rune(older[1].Result)) != 180 {
		t.Fatal(older, err)
	}
	full, err := r.ExecutionResult(ctx, first.CardID, first.ID)
	if err != nil || full.At == 0 || full.Source != "webhook" || full.EventType != "opened" || full.Result != result {
		t.Fatal(full, err)
	}
	if _, err := r.ExecutionResult(ctx, "wrong", first.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	tasks, err := r.PendingTasks(ctx)
	if err != nil || len(tasks) != 1 || tasks[0].Count != 1 || tasks[0].Deliveries != 1 || tasks[0].Interruptions != 1 {
		t.Fatal(tasks, err)
	}
	for _, args := range [][2]string{{"wrong", "已核实"}, {first.CardID, " "}} {
		if err := r.ReviewInterruption(ctx, args[0], first.ID, args[1]); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := r.ReviewInterruption(ctx, first.CardID, first.ID, "已核实"); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.ReviewInterruption(ctx, first.CardID, first.ID, "覆盖"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	pending, err := r.ExecutionHistory(ctx, first.CardID, 0, true)
	if err != nil || len(pending) != 1 || pending[0].Review != "已核实" || pending[0].Status != "interrupted" || pending[0].Delivery != "failed" {
		t.Fatal(pending, err)
	}
	if err := r.RetryDelivery(ctx, first.Instance, first.ID); err != nil {
		t.Fatal(err)
	}
	pending, err = r.ExecutionHistory(ctx, first.CardID, 0, true)
	if err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
	if _, err = r.db.Exec("DELETE FROM execution_details WHERE execution_id=?", first.ID); err != nil {
		t.Fatal(err)
	}
	legacy, err := r.ExecutionResult(ctx, first.CardID, first.ID)
	if err != nil || legacy.At != 0 || legacy.Result != result {
		t.Fatal(legacy, err)
	}
	if err := r.ReviewInterruption(ctx, first.CardID, first.ID, "旧记录"); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionTriggerForManualAndLegacySchedule(t *testing.T) {
	ctx := t.Context()
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	role, err := r.CreateRole(ctx, "角色", "职责")
	if err != nil {
		t.Fatal(err)
	}
	def, err := r.SaveDefinition(ctx, "", 0, "周报", "写周报", role.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := r.RunDefinition(ctx, def.ID, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	e, err := r.Execution(ctx, ScheduleQueue, id)
	if err != nil {
		t.Fatal(err)
	}
	full, err := r.ExecutionResult(ctx, e.CardID, e.ID)
	if err != nil || full.Source != "manual" || full.Definition != "周报" || full.Version != 1 {
		t.Fatal(full, err)
	}
	now := time.Now()
	due := now.Unix() + 2
	if err = r.CreateSchedule(ctx, ScheduleInput{Title: "每日检查", Prompt: "执行检查", NextAt: due}, now); err != nil {
		t.Fatal(err)
	}
	if err = r.ActivateSchedule(ctx, time.Unix(due, 0)); err != nil {
		t.Fatal(err)
	}
	var cardID string
	if err = r.db.QueryRow("SELECT card_id FROM schedules").Scan(&cardID); err != nil {
		t.Fatal(err)
	}
	if _, err = r.db.Exec("DELETE FROM execution_details"); err != nil {
		t.Fatal(err)
	}
	rows, err := r.ExecutionHistory(ctx, cardID, 0, false)
	if err != nil || len(rows) != 1 || rows[0].At != due || rows[0].Trigger != "每日检查" || rows[0].Source != "schedule" {
		t.Fatal(rows, err)
	}
}
