package session

// TextEdit appends to a message block, or replaces it with canonical text.
// Empty replacements retract a preview after an upstream retry.
type TextEdit struct {
	ID      string `json:"id"`
	Text    string `json:"text"`
	Replace bool   `json:"replace,omitempty"`
	Reset   bool   `json:"reset,omitempty"` // A main-agent tool call closes the preceding preview.
}

type PreviewHandler func([]TextEdit) error

type replyDestination struct {
	dashboard   bool
	result      chan TurnRecord
	attachments []StoredAttachment
	// Accessed under Session.replyMu. The subprocess reader never waits for HTTP.
	streaming bool
	edits     []TextEdit
	bytes     int
}

func (d *replyDestination) stopPreview() {
	d.streaming = false
	d.edits = nil
	d.bytes = 0
}

func (s *Session) preview(uuid string, edit TextEdit) {
	if uuid == "" || (!edit.Reset && edit.ID == "") {
		return
	}
	s.replyMu.Lock()
	defer s.replyMu.Unlock()
	d := s.replies[uuid]
	if d == nil || !d.streaming {
		return
	}
	if edit.Reset {
		d.edits = nil
		d.bytes = 0
	}
	// Bound the backlog for a stalled client. The final result is independent.
	d.bytes += len(edit.Text) + len(edit.ID)
	if d.bytes > 8<<20 || len(d.edits) >= 8192 {
		d.stopPreview()
		// Retract a previously delivered draft before dropping subsequent edits.
		d.edits = []TextEdit{{Reset: true}}
		return
	}
	d.edits = append(d.edits, edit)
}
