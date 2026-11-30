package execution

import (
	"context"
	"testing"

	"nekodispatch/cards"
	"nekodispatch/session"
)

func TestShutdownBeforeRunnerKeepsExecutionQueued(t *testing.T) {
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := t.Context()
	e, _, err := reg.AcceptTicket(ctx, "desk", "event", "ticket", "prompt", "http://example.invalid", "work")
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := reg.ClaimExecution(ctx, e.Instance, false)
	if err != nil {
		t.Fatal(err)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	Run(stopped, reg, claimed, func(context.Context, cards.Execution) (session.TurnRecord, error) {
		t.Fatal("runner invoked during shutdown")
		return session.TurnRecord{}, nil
	})
	got, err := reg.Execution(ctx, e.Instance, e.ID)
	if err != nil || got.Status != "queued" || got.Delivery != "waiting" {
		t.Fatalf("unstarted execution should survive restart: %+v, %v", got, err)
	}
	claimed, err = reg.ClaimExecution(ctx, e.Instance, false)
	if err != nil || claimed.ID != e.ID {
		t.Fatal("could not resume queued execution", claimed, err)
	}
	active, cancelActive := context.WithCancel(ctx)
	defer cancelActive()
	Run(active, reg, claimed, func(context.Context, cards.Execution) (session.TurnRecord, error) {
		cancelActive()
		return session.TurnRecord{}, active.Err()
	})
	got, err = reg.Execution(ctx, e.Instance, e.ID)
	if err != nil || got.Status != "interrupted" || got.Delivery != "pending" {
		t.Fatalf("started execution was not marked interrupted: %+v, %v", got, err)
	}
}
