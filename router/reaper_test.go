package router

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"nekodispatch/session"
)

// fakeSession starts a long-lived shell process so the session has a real
// subprocess to close. It never sends frames, which leaves the stats idle.
func fakeSession(t *testing.T) *session.Session {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fake-nekocode")
	script := "#!/bin/sh\nwhile read -r _line; do :; done\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s := session.New(session.Options{Bin: path, Dir: dir}, nil)
	if err := s.Start(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// newTestRouter keeps the session map file inside a temp dir so tests never
// touch the real .wecom-sessions.json.
func newTestRouter(t *testing.T) *Router {
	t.Helper()
	return New(Options{
		Session:     session.Options{Bin: "/nonexistent"},
		WorkDirBase: t.TempDir(),
		IdleTimeout: 10 * time.Minute,
	}, nil)
}

// A session idle past the timeout is closed and dropped from the routing table.
func TestReapIdleClosesStaleSession(t *testing.T) {
	r := newTestRouter(t)
	sess := fakeSession(t)
	now := time.Now()
	r.sessions["chat"] = &entry{sess: sess, chatID: "chat", lastUsed: now.Add(-11 * time.Minute)}

	if n := r.reapIdle(now); n != 1 {
		t.Fatalf("reaped %d sessions, want 1", n)
	}
	if _, ok := r.sessions["chat"]; ok {
		t.Fatal("reaped session still routed")
	}
	// Close cancels the subprocess; the read loop marks it dead asynchronously.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && sess.Stats().State() != session.StateDead {
		time.Sleep(10 * time.Millisecond)
	}
	if sess.Stats().State() != session.StateDead {
		t.Fatalf("state = %s, want dead after Close", sess.Stats().State())
	}
}

// A session that was used recently keeps running.
func TestReapIdleKeepsFreshSession(t *testing.T) {
	r := newTestRouter(t)
	sess := fakeSession(t)
	now := time.Now()
	r.sessions["chat"] = &entry{sess: sess, chatID: "chat", lastUsed: now.Add(-2 * time.Minute)}

	if n := r.reapIdle(now); n != 0 {
		t.Fatalf("reaped %d sessions, want 0", n)
	}
	if _, ok := r.sessions["chat"]; !ok {
		t.Fatal("fresh session was dropped")
	}
}

// A long turn must never be killed even when lastUsed is old: the turn is still
// running, and Stats records its own activity.
func TestReapIdleSkipsRunningSession(t *testing.T) {
	r := newTestRouter(t)
	sess := fakeSession(t)
	sess.Stats().Send("u1")
	sess.Stats().Started("run_1", "m", "Thinking")

	now := time.Now()
	// lastUsed is stale, but the turn started just now.
	r.sessions["chat"] = &entry{sess: sess, chatID: "chat", lastUsed: now.Add(-30 * time.Minute)}
	if n := r.reapIdle(now); n != 0 {
		t.Fatalf("reaped %d sessions while a turn was running", n)
	}
	if _, ok := r.sessions["chat"]; !ok {
		t.Fatal("running session was dropped")
	}
}

// Recent stats activity also keeps a session alive: the turn ended long after
// the last inbound message, so lastUsed alone would look stale.
func TestReapIdleUsesRecentActivity(t *testing.T) {
	r := newTestRouter(t)
	sess := fakeSession(t)
	now := time.Now()
	// A message arrived 30 minutes ago in router terms, but the turn finished
	// just now, so the process only became idle recently.
	sess.Stats().Send("u1")
	sess.Stats().Finish(session.TurnRecord{ID: "u1"})
	r.sessions["chat"] = &entry{sess: sess, chatID: "chat", lastUsed: now.Add(-30 * time.Minute)}

	if n := r.reapIdle(now); n != 0 {
		t.Fatalf("reaped %d sessions with recent activity", n)
	}
	if _, ok := r.sessions["chat"]; !ok {
		t.Fatal("recently active session was dropped")
	}
}

// A subprocess that started but never received a message is still reclaimable:
// its launch timestamp must not count as activity.
func TestReapIdleIgnoresLaunchTimestamp(t *testing.T) {
	r := newTestRouter(t)
	sess := fakeSession(t)
	now := time.Now()
	// lastUsed is older than the launch time recorded at Start.
	r.sessions["chat"] = &entry{sess: sess, chatID: "chat", lastUsed: now.Add(-11 * time.Minute)}

	if n := r.reapIdle(now); n != 1 {
		t.Fatalf("reaped %d sessions, want the unused process to be reclaimed", n)
	}
}

// A negative timeout disables reaping entirely.
func TestReapIdleDisabled(t *testing.T) {
	r := New(Options{IdleTimeout: -1}, nil)
	sess := fakeSession(t)
	now := time.Now()
	r.sessions["chat"] = &entry{sess: sess, chatID: "chat", lastUsed: now.Add(-24 * time.Hour)}

	if n := r.reapIdle(now); n != 0 {
		t.Fatalf("reaped %d sessions with reaping disabled", n)
	}
	if r.idleTimeout() != 0 {
		t.Fatalf("idleTimeout = %s, want 0", r.idleTimeout())
	}
}

// The zero value means the 10 minute default, not "disabled".
func TestIdleTimeoutDefault(t *testing.T) {
	r := New(Options{}, nil)
	if got := r.idleTimeout(); got != defaultIdleTimeout {
		t.Fatalf("idleTimeout = %s, want %s", got, defaultIdleTimeout)
	}
}

// Reaping must leave the session id mapping alone, otherwise the next message
// would start a brand new conversation instead of resuming.
func TestReapIdleKeepsSessionMapping(t *testing.T) {
	r := newTestRouter(t)
	sess := fakeSession(t)
	now := time.Now()
	r.sessions["chat"] = &entry{sess: sess, chatID: "chat", lastUsed: now.Add(-11 * time.Minute)}
	r.saveSessionID("chat", "sess-123")

	if n := r.reapIdle(now); n != 1 {
		t.Fatalf("reaped %d sessions, want 1", n)
	}
	if got, err := r.loadSessionID("chat"); err != nil || got != "sess-123" {
		t.Fatalf("session mapping = %q, want it preserved for resume", got)
	}
}

// Close stops the reaper loop and closes the remaining sessions.
func TestCloseStopsReaper(t *testing.T) {
	r := New(Options{IdleTimeout: time.Hour, IdleSweep: 10 * time.Millisecond}, nil)
	sess := fakeSession(t)
	r.sessions["chat"] = &entry{sess: sess, chatID: "chat", lastUsed: time.Now()}
	r.StartIdleReaper()

	r.Close()
	if r.Count() != 0 {
		t.Fatalf("sessions after Close = %d", r.Count())
	}
	if r.idleStop != nil {
		t.Fatal("reaper stop channel not cleared")
	}
}
