package router

import (
	"os"
	"testing"
	"time"

	"nekodispatch/session"
)

// Manual check against the installed binary: start a real session, mark it
// idle past the timeout, and verify the reaper actually ends the subprocess
// while keeping the resume mapping.
func TestReapRealBinary(t *testing.T) {
	bin := os.Getenv("REAL_NEKOCODE_BIN")
	if bin == "" {
		t.Skip("REAL_NEKOCODE_BIN unset")
	}
	r := New(Options{
		Session:     session.Options{Bin: bin, Dir: t.TempDir()},
		WorkDirBase: t.TempDir(),
		IdleTimeout: 10 * time.Minute,
	}, nil)
	sess := session.New(session.Options{Bin: bin, Dir: t.TempDir()}, nil)
	if err := sess.Start(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	pid := sess.PID()
	if pid == 0 {
		t.Fatal("no pid")
	}
	r.saveSessionID("chat", "sess-e2e")
	now := time.Now()
	r.sessions["chat"] = &entry{sess: sess, chatID: "chat", lastUsed: now.Add(-11 * time.Minute)}

	if n := r.reapIdle(now); n != 1 {
		t.Fatalf("reaped %d, want 1", n)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && sess.PID() != 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if sess.PID() != 0 {
		t.Fatal("subprocess still running after reap")
	}
	if got, err := r.loadSessionID("chat"); err != nil || got != "sess-e2e" {
		t.Fatalf("mapping = %q, want preserved", got)
	}
	t.Logf("reaped pid %d, mapping preserved", pid)
}
