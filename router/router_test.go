package router

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wecom-bot/obs"
	"wecom-bot/session"
)

// NekoCode deletes a session that never produced conversation history while
// the bot records the announced id immediately, so a dangling mapping is a
// normal state, not an exceptional one.
func TestResumeTargetExists(t *testing.T) {
	dir := t.TempDir()
	r := New(Options{NekocodeSessionsDir: dir}, nil)
	const id = "20261018T072408-126250336"

	if r.resumeTargetExists(id) {
		t.Fatal("missing snapshot reported as existing")
	}
	sessionDir := filepath.Join(dir, id)
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, "session.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !r.resumeTargetExists(id) {
		t.Fatal("existing snapshot not detected")
	}
	if r.resumeTargetExists("../" + id) {
		t.Fatal("path traversal accepted")
	}
}

// A stale mapping must be dropped before spawning: passing it to --resume
// makes the process exit immediately and the triggering message is lost.
func TestSessionForDropsStaleResumeMapping(t *testing.T) {
	r := New(Options{
		Session:             session.Options{Bin: "/nonexistent/nekocode-test-bin"},
		DataDir:             t.TempDir(),
		NekocodeSessionsDir: t.TempDir(),
	}, nil)
	const id = "20261017T152656-896096540"
	r.saveSessionID("chat", id)

	if _, err := r.sessionFor(context.Background(), "chat"); err == nil {
		t.Fatal("start should fail for a missing binary")
	}
	r.persistMu.Lock()
	kept := r.readSessionMapLocked()["chat"]
	r.persistMu.Unlock()
	if kept != "" {
		t.Fatalf("stale mapping kept: %q", kept)
	}
}

// A dead slot must not be reused: the next message has to start a fresh
// subprocess, otherwise sends fail against a closed pipe before recovery.
func TestSessionForReplacesDeadSlot(t *testing.T) {
	r := New(Options{Session: session.Options{Bin: "/nonexistent/nekocode-test-bin"}}, nil)
	dead := session.New(session.Options{}, nil)
	dead.Stats().Died(context.Canceled)
	r.sessions["chat"] = &entry{sess: dead, chatID: "chat", lastUsed: time.Now()}

	if _, err := r.sessionFor(context.Background(), "chat"); err == nil {
		t.Fatal("replacement should fail for a missing binary")
	}
	r.mu.Lock()
	got, ok := r.sessions["chat"]
	r.mu.Unlock()
	if !ok || got.sess != dead {
		t.Fatal("a failed replacement must keep the previous slot")
	}
	if got.sess.Stats().State() != session.StateDead {
		t.Fatalf("slot state = %s", got.sess.Stats().State())
	}
}

// The live registry must stop reporting a chat once its observer sees exit.
func TestObserverForgetOnExit(t *testing.T) {
	live := obs.NewLive()
	stats := session.NewStats()
	stats.Start(1, false, 0)
	live.Register("chat", stats)

	r := New(Options{}, nil)
	o := &chatObserver{r: r, chatID: "chat", live: live, stats: stats, store: nil}
	o.SessionExited(context.Canceled, true)
	if _, ok := live.Snapshot("chat"); ok {
		t.Fatal("exited session still live")
	}
}
