package router

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nekodispatch/obs"
	"nekodispatch/session"
)

func TestCloseWaitsForExitObservation(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "headless")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec cat >/dev/null\n"), 0700); err != nil {
		t.Fatal(err)
	}
	live := obs.NewLive()
	store, err := obs.OpenStore(context.Background(), dir, live)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	r := New(Options{Session: session.Options{Bin: bin}, DataDir: dir}, nil)
	r.SetObservability(store, live)
	if _, err := r.sessionFor(context.Background(), "chat"); err != nil {
		t.Fatal(err)
	}
	r.Close()
	// Flushing after Close must include SessionExited, with no callback still
	// racing a subsequent store shutdown.
	if err := store.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	events, err := store.Events(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Kind == "session_exited" {
			found = true
		}
	}
	if !found {
		t.Fatal("Close returned before exit observation")
	}
	if _, ok := live.Stats("chat"); ok {
		t.Fatal("Close returned before live cleanup")
	}
	if _, err := r.sessionFor(context.Background(), "late"); err == nil {
		t.Fatal("closed router accepted a new process")
	}
	r.Close()
}

func TestCloseWaitsForRemovedProcess(t *testing.T) {
	for _, remove := range []string{"drop", "reap"} {
		t.Run(remove, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "headless")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec cat >/dev/null\n"), 0700); err != nil {
				t.Fatal(err)
			}
			r := New(Options{Session: session.Options{Bin: bin}, DataDir: dir, IdleTimeout: time.Nanosecond}, nil)
			sess, err := r.sessionFor(context.Background(), "chat")
			if err != nil {
				t.Fatal(err)
			}
			// Hold the observation sink so the process can exit, but SessionExited
			// cannot complete until after we have checked Router.Close's barrier.
			r.obsMu.Lock()
			unlocked := false
			defer func() {
				if !unlocked {
					r.obsMu.Unlock()
				}
				r.Close()
			}()
			removed := make(chan struct{})
			go func() {
				if remove == "drop" {
					r.drop("chat")
				} else {
					r.reapIdle(time.Now().Add(time.Hour))
				}
				close(removed)
			}()
			deadline := time.After(5 * time.Second)
			for sess.Stats().State() != session.StateDead {
				select {
				case <-deadline:
					t.Fatal("process did not exit")
				case <-time.After(time.Millisecond):
				}
			}
			closed := make(chan struct{})
			go func() { r.Close(); close(closed) }()
			select {
			case <-closed:
				t.Fatal("Close returned while removed process exit callback was blocked")
			case <-time.After(25 * time.Millisecond):
			}
			r.obsMu.Unlock()
			unlocked = true
			select {
			case <-closed:
			case <-time.After(5 * time.Second):
				t.Fatal("Close did not finish after callback release")
			}
			select {
			case <-removed:
			case <-time.After(5 * time.Second):
				t.Fatal("removal did not finish")
			}
		})
	}
}
