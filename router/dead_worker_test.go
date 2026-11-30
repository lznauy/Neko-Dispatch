package router

import (
	"context"
	"errors"
	"testing"
	"time"

	"nekodispatch/session"
)

func TestDeadWorkerMustDrainBeforeReplacement(t *testing.T) {
	r := New(Options{DataDir: t.TempDir(), Session: session.Options{Bin: "/missing-test-executable"}}, nil)
	old := session.New(session.Options{}, nil)
	old.Stats().Died(errors.New("closed input"))
	r.sessions["chat"] = &entry{sess: old, chatID: "chat"}
	r.workers["chat"] = map[*session.Session]chan struct{}{old: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if _, err := r.sessionFor(ctx, "chat"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("attempted to launch a successor before the previous worker drained: %v", err)
	}
}
