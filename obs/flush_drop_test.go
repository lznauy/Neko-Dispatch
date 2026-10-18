package obs

import "testing"

// A dropped write must not leave Flush waiting for an apply that never comes:
// the drop has to roll back both counters, not just the queue length.
func TestFlushSurvivesDroppedWrite(t *testing.T) {
	s := &Store{writes: make(chan writeOp, 1), done: make(chan struct{})}
	for i := 0; i < 5; i++ {
		s.enqueue(writeOp{metaKey: "k", metaVal: "v"})
	}

	s.mu.Lock()
	accepted, queued := s.accepted, s.queued
	s.mu.Unlock()
	if accepted != queued {
		t.Fatalf("accepted = %d, queued = %d: dropped writes must not count toward Flush", accepted, queued)
	}
	if s.LastError() == "" {
		t.Fatal("drop was not reported through LastError")
	}
}
