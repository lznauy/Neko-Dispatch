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
			var frame struct {
				ID string `json:"id"`
			}
			for range 2 {
				if err := decoder.Decode(&frame); err != nil {
					t.Fatal(err)
				}
			}
			id := frame.ID
			if id == "" || id == "wecom" {
				t.Fatalf("dashboard ID: %q", id)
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
				s.observe(&wireFrame{Type: "system", Subtype: "error", InputID: id, Error: "queue full"}, nil, handler)
			}
			s.observe(&wireFrame{Type: "result", InputID: "wecom", OK: true, Result: json.RawMessage(`"group answer"`)}, nil, handler)
			if mode != "rejected" {
				s.observe(&wireFrame{Type: "result", InputID: id, OK: true, Result: json.RawMessage(`"browser answer"`)}, nil, handler)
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
			var req wireFrame
			if err := json.Unmarshal([]byte(`{"type":"control_request","request_id":"req","method":"approval","params":{"tool_name":"read"}}`), &req); err != nil {
				t.Fatal(err)
			}
			s.answerControl(&req)
			var frame struct {
				RequestID string `json:"request_id"`
				OK        bool   `json:"ok"`
				Result    struct {
					Behavior string `json:"behavior"`
				} `json:"result"`
			}
			if err := json.NewDecoder(input).Decode(&frame); err != nil || !frame.OK || frame.RequestID != "req" || frame.Result.Behavior != tc.want {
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
		`{"type":"delta","input_id":"other","message_id":"m","kind":"text","text":"other"}`,
		`{"type":"delta","input_id":"mine","message_id":"m","kind":"thinking","text":"private"}`,
		`{"type":"subagent","input_id":"mine","event":"text_delta","text":"child"}`,
		`{"type":"delta","input_id":"mine","message_id":"m","kind":"text","text":"预览"}`,
		`{"type":"assistant","input_id":"mine","message_id":"m","kind":"text","text":""}`,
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
	observe(`{"type":"assistant","input_id":"mine","message_id":"a","kind":"text","text":"先检查配置"}`)
	observe(`{"type":"tool_use","input_id":"mine","subagent_id":"child","id":"child-call","name":"read"}`)
	if len(dest.edits) != 1 || dest.edits[0].Text != "先检查配置" {
		t.Fatalf("child call changed parent preview: %+v", dest.edits)
	}
	observe(`{"type":"assistant","input_id":"mine","message_id":"c","kind":"text","text":"准备读取"}`)
	observe(`{"type":"tool_use","input_id":"mine","id":"call","name":"read"}`)
	observe(`{"type":"assistant","input_id":"mine","message_id":"d","kind":"text","text":"已确认配置"}`)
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
	var input struct {
		ID string `json:"id"`
	}
	if err := dec.Decode(&input); err != nil {
		t.Fatal(err)
	}
	id := input.ID
	s.Stats().SetSession("s1", map[string]any{"methods": []any{"interrupt"}})
	s.observe(&wireFrame{Type: "system", Subtype: "init", RunID: "r1", InputID: id}, nil, nil)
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
	if err := dec.Decode(&input); err != nil || input.ID != "next" {
		t.Fatal(err, input)
	}
	done := make(chan error, 1)
	go func() { done <- s.Interrupt(t.Context(), id, "r1") }()
	var request struct {
		RequestID string          `json:"request_id"`
		Method    string          `json:"method"`
		Params    json.RawMessage `json:"params"`
	}
	if err := dec.Decode(&request); err != nil || request.Method != "interrupt" || len(request.Params) != 0 || request.RequestID == "" {
		t.Fatal(err, request)
	}
	ack := wireFrame{Type: "control_response", RequestID: request.RequestID, OK: true}
	s.observe(&ack, nil, nil)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s.observe(&wireFrame{Type: "result", InputID: id, RunID: "r1", StopReason: "cancelled", OK: false}, nil, nil)
	if rec := <-result; rec.StopReason != "cancelled" {
		t.Fatal(rec)
	}
	s.observe(&wireFrame{Type: "system", Subtype: "init", RunID: "r2", InputID: "next"}, nil, nil)
	if cur := s.Snapshot("").Current; cur == nil || cur.UserUUID != "next" || cur.Interruptible {
		t.Fatal(cur)
	}
	if err := s.Interrupt(t.Context(), id, "r1"); err == nil {
		t.Fatal("old stop affected next turn")
	}
}
