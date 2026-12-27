package session

import (
	"context"
	"testing"
)

// A message without a msgid must still reach the subprocess on every turn.
// Before the fix the empty uuid was remembered in seen and every later
// empty-id message was dropped as a duplicate.
func TestSendImageDoesNotDedupeEmptyUUID(t *testing.T) {
	path := writeFake(t, fakeInitReply("sess-empty", `[]`)+`
cat >/dev/null`)
	s := New(Options{Bin: path}, nil)
	if err := s.Start(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for i := 0; i < 3; i++ {
		if err := s.SendImage("", "hello", nil); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	s.seenMu.Lock()
	_, remembered := s.seen[""]
	s.seenMu.Unlock()
	if remembered {
		t.Fatal("empty uuid must not enter the dedup table")
	}
}
