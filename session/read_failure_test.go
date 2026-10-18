package session

import (
	"context"
	"testing"
	"time"
)

func TestReadFailureTerminatesProcess(t *testing.T) {
	bin := writeFake(t, `head -c 18000000 /dev/zero | tr '\000' x
exec cat >/dev/null`)
	s := New(Options{Bin: bin}, nil)
	if err := s.Start(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close(); s.Wait() }()
	done := make(chan struct{})
	go func() { s.Wait(); close(done) }()
	select {
	case <-done:
		if s.Stats().State() != StateDead {
			t.Fatal("process not marked dead")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("read failure left process waiting for stdin")
	}
}

func TestClosedOutputTerminatesProcessStillWaitingForInput(t *testing.T) {
	bin := writeFake(t, `exec 1>&-
exec cat >/dev/null`)
	s := New(Options{Bin: bin}, nil)
	if err := s.Start(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close(); s.Wait() }()
	done := make(chan struct{})
	go func() { s.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("EOF left live process waiting for input")
	}
}
