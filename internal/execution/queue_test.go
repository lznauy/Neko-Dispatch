package execution

import (
	"context"
	"testing"
	"time"

	"nekodispatch/cards"
	"nekodispatch/session"
)

func TestQueueBoundsParallelTurnsAndPreservesOrder(t *testing.T) {
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	q := NewQueue(reg)
	started := make(chan string, 8)
	release := make(chan struct{})
	run := func(ctx context.Context, e cards.Execution) (session.TurnRecord, error) {
		started <- e.Event
		if e.Event == "A1" || e.Event == "B1" {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return session.TurnRecord{}, ctx.Err()
	}
	q.Register("desk", run, nil)
	for _, event := range []string{"A1", "A2", "B1", "C1"} {
		if _, _, err := reg.AcceptTicket(ctx, "desk", event, event[:1], "go", "", "work"); err != nil {
			t.Fatal(err)
		}
	}
	wait := q.Start(ctx, 2)
	defer func() { cancel(); wait() }()
	first := map[string]bool{}
	for range 2 {
		select {
		case event := <-started:
			first[event] = true
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if !first["A1"] || !first["B1"] {
		t.Fatal(first)
	}
	select {
	case event := <-started:
		t.Fatalf("over limit: %s", event)
	case <-time.After(40 * time.Millisecond):
	}
	close(release)
	for range 2 {
		select {
		case event := <-started:
			first[event] = true
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if !first["A2"] || !first["C1"] {
		t.Fatal(first)
	}
}
