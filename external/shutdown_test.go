package external

import (
	"context"
	"net/http"
	"testing"

	"nekodispatch/cards"
)

func TestShutdownBeforeCallbackKeepsDeliveryPending(t *testing.T) {
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := t.Context()
	src := Source{ID: "desk", CallbackURL: "http://example.invalid/result"}
	e, _, err := reg.AcceptTicket(ctx, src.ID, "event", "ticket", "go", src.CallbackURL, "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ClaimExecution(ctx, src.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := reg.CompleteExecution(ctx, e.ID, "completed", "answer", "turn"); err != nil {
		t.Fatal(err)
	}
	e, err = reg.ClaimExecution(ctx, src.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	service := New(reg, nil, nil)
	calls := 0
	service.client.Transport = callbackTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		return nil, context.Canceled
	})
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	service.deliver(stopped, src, e)
	got, err := reg.Execution(ctx, src.ID, e.ID)
	if err != nil || got.Delivery != "pending" || got.Status != "completed" || calls != 0 {
		t.Fatalf("unsent callback should survive restart: %+v, %v", got, err)
	}
	e, err = reg.ClaimExecution(ctx, src.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	service.deliver(ctx, src, e)
	got, err = reg.Execution(ctx, src.ID, e.ID)
	if err != nil || got.Delivery != "failed" || calls != 1 {
		t.Fatalf("unconfirmed callback attempt should require manual retry: %+v, %v, calls=%d", got, err, calls)
	}
}

type callbackTransport func(*http.Request) (*http.Response, error)

func (fn callbackTransport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }
