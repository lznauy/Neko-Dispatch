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

func TestDashboardToolPreviewBoundary(t *testing.T) {
	s := New(Options{}, nil)
	dest := &replyDestination{streaming: true}
	s.replies = map[string]*replyDestination{"mine": dest}
	observe := func(raw string) {
		var f wireFrame
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			t.Fatal(err)
		}
		s.observe(&f, nil, nil)
	}
	observe(`{"type":"assistant","user_message_uuid":"mine","message":{"id":"a","content":[{"type":"text","text":"先检查配置"}]}}`)
	observe(`{"type":"assistant","user_message_uuid":"mine","nekocode_subagent_id":"child","message":{"id":"b","content":[{"type":"tool_use","id":"child-call","name":"read"}]}}`)
	if len(dest.edits) != 1 || dest.edits[0].Text != "先检查配置" {
		t.Fatalf("child call changed parent preview: %+v", dest.edits)
	}
	observe(`{"type":"assistant","user_message_uuid":"mine","message":{"id":"c","content":[{"type":"text","text":"准备读取"},{"type":"tool_use","id":"call","name":"read"},{"type":"text","text":"工具说明"}]}}`)
	observe(`{"type":"assistant","user_message_uuid":"mine","message":{"id":"d","content":[{"type":"text","text":"已确认配置"}]}}`)
	if len(dest.edits) != 2 || !dest.edits[0].Reset || dest.edits[1].Text != "已确认配置" {
		t.Fatalf("unexpected preview after main tool: %+v", dest.edits)
	}
}

func TestPreviewOverloadRetractsDeliveredDraft(t *testing.T) {
	s := New(Options{}, nil)
	dest := &replyDestination{streaming: true}
	s.replies = map[string]*replyDestination{"u": dest}
	s.preview("u", TextEdit{ID: "m", Text: "正在检查"})
	dest.edits = nil // The browser received this preview on the previous tick.
	for i := 0; i < 8200; i++ {
		s.preview("u", TextEdit{ID: "m", Text: "x"})
	}
	if dest.streaming || len(dest.edits) != 1 || !dest.edits[0].Reset {
		t.Fatalf("overloaded preview left an unretracted draft: streaming=%v edits=%d", dest.streaming, len(dest.edits))
	}
}

func TestDashboardInterruptKeepsQueue(t *testing.T) {
	s, in := newBufferedPipeSession(t)
	result := make(chan TurnRecord, 1)
	go func() { rec, _ := s.Ask(t.Context(), "question"); result <- rec }()
	dec := json.NewDecoder(in)
	var input struct{ UUID string }
	if err := dec.Decode(&input); err != nil {
		t.Fatal(err)
	}
	id := input.UUID
	s.observe(&wireFrame{Type: "system", Subtype: "init", RunID: "r1", UserMessageUUID: id, Capabilities: []string{"interrupt"}}, nil, nil)
	if !s.Snapshot("").Current.Interruptible {
		t.Fatal("no stop action")
	}
	if err := s.Interrupt(t.Context(), id, "stale"); err == nil {
		t.Fatal("accepted stale run")
	}
	if err := s.Interrupt(t.Context(), "other", "r1"); err == nil {
		t.Fatal("accepted other input")
	}
	if err := s.Send("next", "queued"); err != nil {
		t.Fatal(err)
	}
	if err := dec.Decode(&input); err != nil || input.UUID != "next" {
		t.Fatal(err, input)
	}
	done := make(chan error, 1)
	go func() { done <- s.Interrupt(t.Context(), id, "r1") }()
	var request struct {
		RequestID string `json:"request_id"`
		Request   struct {
			Subtype      string
			CancelQueued bool `json:"cancel_queued"`
		}
	}
	if err := dec.Decode(&request); err != nil || request.Request.Subtype != "interrupt" || request.Request.CancelQueued || request.RequestID == "" {
		t.Fatal(err, request)
	}
	ack := wireFrame{Type: "control_response"}
	ack.Response.RequestID = request.RequestID
	ack.Response.Subtype = "success"
	s.observe(&ack, nil, nil)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s.observe(&wireFrame{Type: "result", UserMessageUUID: id, RunID: "r1", StopReason: "cancelled", IsError: true}, nil, nil)
	if rec := <-result; rec.StopReason != "cancelled" {
		t.Fatal(rec)
	}
	s.observe(&wireFrame{Type: "system", Subtype: "init", RunID: "r2", UserMessageUUID: "next", Capabilities: []string{"interrupt"}}, nil, nil)
	if cur := s.Snapshot("").Current; cur == nil || cur.UserUUID != "next" || cur.Interruptible {
		t.Fatal(cur)
	}
	if err := s.Interrupt(t.Context(), id, "r1"); err == nil {
		t.Fatal("old stop affected next turn")
	}
}
