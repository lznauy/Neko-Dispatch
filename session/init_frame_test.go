package session

import (
	"encoding/json"
	"testing"
)

func TestInitFrameDecodesStructuredModel(t *testing.T) {
	raw := []byte(`{
		"type": "system",
		"subtype": "init",
		"protocol_version": "nekocode-headless/3",
		"session_id": "s1",
		"run_id": "run_1",
		"input_id": "u1",
		"model": {"provider": "openai", "model": "deepseek-v4.1-flash", "reasoning_effort": "high"},
		"permission_mode": "manual"
	}`)
	var f wireFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("init frame must decode: %v", err)
	}
	if f.Model.Model != "deepseek-v4.1-flash" || f.Model.ReasoningEffort != "high" {
		t.Fatalf("model = %+v", f.Model)
	}
	s := New(Options{}, nil)
	s.Stats().SetSession("s1", map[string]any{
		"methods": []any{"context.snapshot", "observe.run"},
	})
	s.observe(&f, raw, nil)
	if !s.Stats().Method("observe.run") {
		t.Fatalf("methods=%v", s.Stats().Methods())
	}
	if got := s.Stats().Model(); got != "deepseek-v4.1-flash" {
		t.Fatalf("model = %q", got)
	}
	if got := s.Stats().ReasoningEffort(); got != "high" || s.Snapshot("chat").ReasoningEffort != "high" {
		t.Fatalf("reasoning_effort = %q snapshot=%q", got, s.Snapshot("chat").ReasoningEffort)
	}
}
