package session

import (
	"encoding/json"
	"testing"
)

// The init frame carries server.model as a ModelSelection object in current
// protocol versions. Decoding it into a plain string failed the whole frame,
// so the host saw no capabilities at all and never requested observe.run.
func TestInitFrameDecodesObjectModel(t *testing.T) {
	raw := []byte(`{
		"type": "system",
		"subtype": "init",
		"session_id": "s1",
		"run_id": "run_1",
		"user_message_uuid": "u1",
		"model": "deepseek-v4.1-flash",
		"cwd": "/work",
		"nekocode_version": "v0.4.9",
		"capabilities": ["text", "context.snapshot", "observe.run"],
		"server": {
			"session_id": "s1",
			"model": {"provider": "openai", "model": "deepseek-v4.1-flash"},
			"permission_mode": "manual"
		}
	}`)
	var f wireFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("init frame must decode: %v", err)
	}
	if f.Server.Model.String() != "deepseek-v4.1-flash" {
		t.Fatalf("server.model = %q", f.Server.Model.String())
	}
	s := New(Options{}, nil)
	s.observe(&f, raw, nil)
	if !s.Stats().Capability("observe.run") {
		t.Fatalf("observe.run missing after init; caps=%v", s.Stats().Capabilities())
	}
	if got := s.Stats().Model(); got != "deepseek-v4.1-flash" {
		t.Fatalf("model = %q", got)
	}
}

// Older servers still report server.model as a bare string.
func TestInitFrameDecodesStringModel(t *testing.T) {
	raw := []byte(`{"type":"system","subtype":"init","session_id":"s1","capabilities":["observe.run"],"server":{"session_id":"s1","model":"legacy-model"}}`)
	var f wireFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("init frame must decode: %v", err)
	}
	if f.Server.Model.String() != "legacy-model" {
		t.Fatalf("server.model = %q", f.Server.Model.String())
	}
}
