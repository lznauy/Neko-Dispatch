package session

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestDashboardReplyRouting(t *testing.T) {
	for _, mode := range []string{"result", "rejected", "browser disconnected"} {
		t.Run(mode, func(t *testing.T) {
			s, in := newBufferedPipeSession(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if err := s.Send("wecom", "group message"); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			var result TurnRecord
			go func() {
				var err error
				result, err = s.Ask(ctx, "dashboard message")
				done <- err
			}()
			decoder := json.NewDecoder(in)
			var frame struct{ UUID string }
			for range 2 {
				if err := decoder.Decode(&frame); err != nil {
					t.Fatal(err)
				}
			}
			id := frame.UUID
			if id == "" || id == "wecom" {
				t.Fatalf("dashboard UUID: %q", id)
			}
			var group []string
			handler := func(final bool, text string) {
				if final {
					group = append(group, text)
				}
			}
			if mode == "browser disconnected" {
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			}
			if mode == "rejected" {
				s.observe(&wireFrame{Type: "system", Subtype: "error", RejectedUUID: &id, Error: "queue full"}, nil, handler)
			}
			s.observe(&wireFrame{Type: "result", UserMessageUUID: "wecom", Result: "group answer"}, nil, handler)
			if mode != "rejected" {
				s.observe(&wireFrame{Type: "result", UserMessageUUID: id, Result: "browser answer"}, nil, handler)
			}
			if mode != "browser disconnected" {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if result.UserUUID != id || result.IsError != (mode == "rejected") ||
					(mode == "result" && result.ResultText != "browser answer") {
					t.Fatalf("wrong browser reply: %+v", result)
				}
			}
			if len(group) != 1 || group[0] != "group answer" {
				t.Fatalf("WeCom delivery: %v", group)
			}
		})
	}
}

func TestSourceToolApprovals(t *testing.T) {
	for _, tc := range []struct {
		name      string
		approvals map[string]bool
		want      string
	}{
		{"legacy", nil, "allow"}, {"empty", map[string]bool{}, "deny"},
		{"listed", map[string]bool{"read": true}, "allow"}, {"unlisted", map[string]bool{"edit": true}, "deny"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, input := newBufferedPipeSession(t)
			s.opts.ToolApprovals = tc.approvals
			s.answerControl([]byte(`{"type":"control_request","request_id":"req","request":{"subtype":"can_use_tool","tool_name":"read"}}`))
			var frame struct {
				Response struct{ Response struct{ Behavior string } }
			}
			if err := json.NewDecoder(input).Decode(&frame); err != nil || frame.Response.Response.Behavior != tc.want {
				t.Fatal(frame, err)
			}
		})
	}
}

func TestDashboardPreviewFrames(t *testing.T) {
	s := New(Options{}, nil)
	dest := &replyDestination{streaming: true}
	s.replies = map[string]*replyDestination{"mine": dest}
	frames := []string{
		`{"type":"stream_event","user_message_uuid":"other","message_id":"m","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"other"}}}`,
		`{"type":"stream_event","user_message_uuid":"mine","message_id":"m","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"private"}}}`,
		`{"type":"subagent","user_message_uuid":"mine","event":"text_delta","text":"child"}`,
		`{"type":"stream_event","user_message_uuid":"mine","message_id":"m","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"预览"}}}`,
		`{"type":"assistant","user_message_uuid":"mine","message":{"id":"m","content":[{"type":"text","text":""}]}}`,
	}
	for _, raw := range frames {
		var f wireFrame
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			t.Fatal(err)
		}
		s.observe(&f, []byte(raw), nil)
	}
	if len(dest.edits) != 2 || dest.edits[0] != (TextEdit{ID: "m", Text: "预览"}) || dest.edits[1] != (TextEdit{ID: "m", Replace: true}) {
		t.Fatalf("unexpected edits: %#v", dest.edits)
	}
}
