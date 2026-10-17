package session

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"sync"
	"testing"
)

// newBufferedPipeSession wires the session to an os.Pipe, whose kernel buffer
// absorbs small writes without a concurrent reader (io.Pipe would deadlock
// the writer).
func newBufferedPipeSession(t *testing.T) (*Session, *os.File) {
	t.Helper()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	s := &Session{seen: make(map[string]bool), stdin: pw, writeMu: sync.Mutex{}}
	t.Cleanup(func() { _ = pw.Close(); _ = pr.Close() })
	return s, pr
}

func readAllFrames(t *testing.T, pr *os.File) []json.RawMessage {
	t.Helper()
	data, err := io.ReadAll(pr)
	if err != nil {
		t.Fatal(err)
	}
	var frames []json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(data))
	for dec.More() {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			t.Fatal(err)
		}
		frames = append(frames, raw)
	}
	return frames
}

func TestSendImageSerializesBlocks(t *testing.T) {
	s, pr := newBufferedPipeSession(t)

	if err := s.SendImage("u-1", "看看这张图", []string{"images/shot.jpg"}); err != nil {
		t.Fatal(err)
	}
	frames := readAllFramesAfterClose(t, s, pr)
	if len(frames) != 1 {
		t.Fatalf("frames = %d, want 1", len(frames))
	}
	var parsed struct {
		Message struct {
			Content []map[string]any `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(frames[0], &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Message.Content) != 2 {
		t.Fatalf("blocks = %v", parsed.Message.Content)
	}
	if parsed.Message.Content[0]["type"] != "text" || parsed.Message.Content[1]["type"] != "image" {
		t.Fatalf("blocks = %v", parsed.Message.Content)
	}
	if parsed.Message.Content[1]["path"] != "images/shot.jpg" {
		t.Fatalf("image path = %v", parsed.Message.Content[1]["path"])
	}
}

func TestSendImageOnlySkipsEmptyTextBlock(t *testing.T) {
	s, pr := newBufferedPipeSession(t)

	if err := s.SendImage("u-2", "", []string{"a.png"}); err != nil {
		t.Fatal(err)
	}
	frames := readAllFramesAfterClose(t, s, pr)
	var parsed struct {
		Message struct {
			Content []map[string]any `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(frames[0], &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Message.Content) != 1 || parsed.Message.Content[0]["type"] != "image" {
		t.Fatalf("blocks = %v", parsed.Message.Content)
	}
}

func TestSendKeepsPlainStringWhenNoImages(t *testing.T) {
	s, pr := newBufferedPipeSession(t)

	if err := s.Send("u-3", "纯文本"); err != nil {
		t.Fatal(err)
	}
	frames := readAllFramesAfterClose(t, s, pr)
	var parsed struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(frames[0], &parsed); err != nil {
		t.Fatal(err)
	}
	var text string
	if err := json.Unmarshal(parsed.Message.Content, &text); err != nil {
		t.Fatalf("content should stay a plain string: %v (%s)", err, string(parsed.Message.Content))
	}
	if text != "纯文本" {
		t.Fatalf("text = %q", text)
	}
}

func TestSendImageDeduplicatesUUID(t *testing.T) {
	s, pr := newBufferedPipeSession(t)

	if err := s.SendImage("dup", "first", []string{"a.jpg"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SendImage("dup", "should be dropped", nil); err != nil {
		t.Fatalf("duplicate send should be silently ignored, got %v", err)
	}
	frames := readAllFramesAfterClose(t, s, pr)
	if len(frames) != 1 {
		t.Fatalf("frames = %d, want 1 (duplicate dropped)", len(frames))
	}
}

// readAllFramesAfterClose closes the write end and drains everything the
// session produced.
func readAllFramesAfterClose(t *testing.T, s *Session, pr *os.File) []json.RawMessage {
	t.Helper()
	if closer, ok := s.stdin.(interface{ Close() error }); ok {
		if err := closer.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return readAllFrames(t, pr)
}
