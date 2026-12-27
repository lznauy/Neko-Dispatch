package session

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestAskRejectsDuplicateWithoutReplacingReply(t *testing.T) {
	s, input := newBufferedPipeSession(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	first := make(chan error, 1)
	go func() {
		result, err := s.AskWithID(ctx, "same", "first")
		if err == nil && result.ResultText != "answer" {
			err = errors.New("wrong reply")
		}
		first <- err
	}()
	var frame struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(input).Decode(&frame); err != nil || frame.ID != "same" {
		t.Fatal(frame, err)
	}
	duplicate, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	for _, phase := range []string{"pending", "completed"} {
		if _, err := s.AskWithID(duplicate, "same", phase); err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%s duplicate did not fail immediately: %v", phase, err)
		}
		if phase == "pending" {
			s.observe(&wireFrame{Type: "result", InputID: "same", OK: true, Result: json.RawMessage(`"answer"`)}, nil, nil)
			if err := <-first; err != nil {
				t.Fatalf("first waiter lost its reply: %v", err)
			}
		}
	}
}
