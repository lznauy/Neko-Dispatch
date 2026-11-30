package router

import (
	"context"
	"errors"
	"testing"
	"time"

	"nekodispatch/obs"
	"nekodispatch/session"
)

// newObsRouter wires a router to a real store so emitted events can be read back.
func newObsRouter(t *testing.T) (*Router, *obs.Store) {
	t.Helper()
	dir := t.TempDir()
	live := obs.NewLive()
	store, err := obs.OpenStore(context.Background(), dir, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	r := New(Options{
		Session:     session.Options{Bin: "/nonexistent"},
		WorkDirBase: dir,
	}, nil)
	r.SetObservability(store, live)
	return r, store
}

// eventKinds reads back what was persisted. Writes go through the store's
// writer goroutine, so poll briefly instead of assuming they already landed.
func eventKinds(t *testing.T, store *obs.Store) map[string]string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var out map[string]string
	for time.Now().Before(deadline) {
		events, err := store.Events(context.Background(), 100)
		if err != nil {
			t.Fatal(err)
		}
		out = map[string]string{}
		for _, e := range events {
			out[e.Kind] = e.Detail
		}
		if len(out) > 0 {
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
	return out
}

// A process coming up must be recorded, so the log is not a list of
// disappearances only.
func TestSessionStartedEmitsEvent(t *testing.T) {
	r, store := newObsRouter(t)
	stats := session.NewStats()
	o := r.newObserver("chat-a", nil, stats)

	o.SessionStarted(1234, false)
	o.SessionStarted(1234, true)

	kinds := eventKinds(t, store)
	if _, ok := kinds["session_started"]; !ok {
		t.Fatalf("session_started missing: %+v", kinds)
	}
}

// The detail distinguishes a fresh conversation from a resumed one.
func TestSessionStartedDetail(t *testing.T) {
	r, store := newObsRouter(t)
	stats := session.NewStats()

	r.newObserver("chat-new", nil, stats).SessionStarted(1, false)
	r.newObserver("chat-resumed", nil, stats).SessionStarted(2, true)

	// Writes are asynchronous; poll until both sessions are recorded.
	deadline := time.Now().Add(5 * time.Second)
	got := map[string]string{}
	for time.Now().Before(deadline) {
		events, err := store.Events(context.Background(), 10)
		if err != nil {
			t.Fatal(err)
		}
		got = map[string]string{}
		for _, e := range events {
			got[e.ChatID] = e.Detail
		}
		if len(got) >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got["chat-new"] != "new" {
		t.Errorf("new session detail = %q, want \"new\"", got["chat-new"])
	}
	if got["chat-resumed"] != "resumed" {
		t.Errorf("resumed session detail = %q, want \"resumed\"", got["chat-resumed"])
	}
}

// An unexpected exit stays distinguishable from a normal one.
func TestSessionExitedEmitsEvent(t *testing.T) {
	r, store := newObsRouter(t)

	r.newObserver("chat-b", nil, session.NewStats()).SessionExited(nil, true)
	r.newObserver("chat-c", nil, session.NewStats()).SessionExited(errors.New("boom"), false)

	want := map[string]string{"chat-b": "expected", "chat-c": "boom"}
	deadline := time.Now().Add(5 * time.Second)
	got := map[string]string{}
	for time.Now().Before(deadline) {
		events, err := store.Events(context.Background(), 100)
		if err != nil {
			t.Fatal(err)
		}
		got = map[string]string{}
		for _, e := range events {
			if e.Kind == "session_exited" {
				got[e.ChatID] = e.Detail
			}
		}
		if len(got) == len(want) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for chatID, detail := range want {
		if got[chatID] != detail {
			t.Errorf("%s exit detail = %q, want %q", chatID, got[chatID], detail)
		}
	}
}

// Reaping must leave a trace: the process exits "expected" and would otherwise
// look like a normal shutdown.
func TestReapEmitsEvent(t *testing.T) {
	r, store := newObsRouter(t)
	sess := fakeSession(t)
	now := time.Now()
	r.sessions["chat-d"] = &entry{sess: sess, chatID: "chat-d", lastUsed: now.Add(-11 * time.Minute)}

	if n := r.reapIdle(now); n != 1 {
		t.Fatalf("reaped %d, want 1", n)
	}
	detail, ok := eventKinds(t, store)["session_reaped"]
	if !ok {
		t.Fatal("session_reaped missing")
	}
	if detail == "" {
		t.Fatal("reaped event carries no idle duration")
	}
}

// A subprocess that never starts must be recorded; otherwise a chat that keeps
// failing leaves no evidence beyond stderr.
func TestStartFailureEmitsEvent(t *testing.T) {
	r, store := newObsRouter(t)
	r.opts.Session.Bin = "/nonexistent/nekocode-binary"

	if _, err := r.sessionFor(context.Background(), "chat-e"); err == nil {
		t.Fatal("expected start failure")
	}
	if _, ok := eventKinds(t, store)["session_start_failed"]; !ok {
		t.Fatal("session_start_failed missing")
	}
}
