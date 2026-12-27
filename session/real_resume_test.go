package session

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise the headless CLI with a local model endpoint and an isolated
// NekoCode home, including the on-disk history read by a second process.
func TestRealHeadlessImageAndResume(t *testing.T) {
	bin := os.Getenv("REAL_NEKOCODE_BIN")
	if bin == "" {
		t.Skip("REAL_NEKOCODE_BIN unset")
	}
	requests := make(chan string, 8)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		select {
		case requests <- string(body):
		default:
			t.Error("unexpected additional model request")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"local reply\"}}]}\n\n"+
			"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer model.Close()

	t.Setenv("HOME", t.TempDir())
	cfgDir := filepath.Join(os.Getenv("HOME"), ".nekocode")
	if err := os.MkdirAll(cfgDir, 0700); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`{"active":"openai/test","providers":[{"name":"openai","protocol":"openai","base_url":%q,"api_key":"local-test","models":[{"name":"test","model":"gpt-4o","vision":true}]}]}`, model.URL)
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/a2kAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pixel.png"), png, 0600); err != nil {
		t.Fatal(err)
	}

	turn := func(resume, prompt string, images []string) (string, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		s := New(Options{Bin: bin, Dir: dir, PinSession: true, ResumeSessionID: resume}, nil)
		final := make(chan string, 1)
		if err := s.Start(ctx, func(done bool, text string) {
			if done {
				final <- text
			}
		}); err != nil {
			t.Fatal(err)
		}
		defer func() {
			s.Close()
			s.Wait()
		}()
		var reply string
		if resume != "" {
			rec, err := s.Ask(ctx, prompt)
			if err != nil {
				t.Fatal(err)
			}
			reply = rec.ResultText
			select {
			case <-final:
				t.Fatal("dashboard reply also delivered to the default handler")
			default:
			}
		} else {
			if err := s.SendImage("", prompt, images); err != nil {
				t.Fatal(err)
			}
			select {
			case reply = <-final:
			case <-s.done:
				t.Fatal("subprocess exited before result")
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		if reply != "local reply" || !s.Stats().Method("observe.run") {
			t.Fatalf("reply=%q methods=%v", reply, s.Stats().Methods())
		}
		select {
		case body := <-requests:
			return s.CurrentSession(), body
		default:
			t.Fatal("no model request")
			return "", ""
		}
	}

	sid, first := turn("", "Describe the pixel sample", []string{"pixel.png"})
	if sid == "" || !strings.Contains(first, "data:image/png;base64,") {
		t.Fatal("first run did not bind a session and send a model image")
	}
	resumed, second := turn(sid, "Recall the earlier request", nil)
	if resumed != sid || !strings.Contains(second, "Describe the pixel sample") || !strings.Contains(second, "Recall the earlier request") {
		t.Fatal("resumed model request lost its session or history")
	}

	root := filepath.Join(cfgDir, "sessions")
	if err := DeleteSaved(t.Context(), Options{Bin: bin, Dir: dir}, sid); err != nil {
		t.Fatal(err)
	}
	if CheckSnapshot(root, sid) != SnapshotMissing {
		t.Fatal("deleted session still has a snapshot")
	}
	// Strict restore reports an authoritative missing-session error.
	exit := make(chan error, 1)
	s := New(Options{Bin: bin, Dir: dir, ResumeSessionID: sid, OnExit: func(err error) { exit <- err }}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := s.Start(ctx, nil); err != nil {
		t.Fatal(err)
	}
	defer func() {
		s.Close()
		s.Wait()
	}()
	select {
	case err := <-exit:
		if !errors.Is(err, ErrResumeFailed) || !strings.Contains(err.Error(), "session_not_found") {
			t.Fatalf("deleted session resume: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// The first user message must reach the replacement exactly once.
	fresh := New(Options{Bin: bin, Dir: dir, ResumeSessionID: sid, NewIfMissing: true, PinSession: true}, nil)
	if err := fresh.Start(ctx, nil); err != nil {
		t.Fatal(err)
	}
	defer func() { fresh.Close(); fresh.Wait() }()
	rec, err := fresh.Ask(ctx, "Start again")
	if err != nil || rec.ResultText != "local reply" || fresh.CurrentSession() == "" || fresh.CurrentSession() == sid {
		t.Fatalf("replacement: %+v %s %v", rec, fresh.CurrentSession(), err)
	}
	if len(requests) != 1 {
		t.Fatalf("replacement sent %d model requests", len(requests))
	}
	<-requests

	// Verify --attachment-dir keeps uploaded images and files completely out of the workspace.
	cleanWork := t.TempDir()
	attDir := t.TempDir()
	attSess := New(Options{Bin: bin, Dir: cleanWork, AttachmentDir: attDir, PinSession: true}, nil)
	if err := attSess.Start(ctx, nil); err != nil {
		t.Fatal(err)
	}
	defer func() { attSess.Close(); attSess.Wait() }()
	attRec, err := attSess.AskWithAttachments(ctx, "", "Inspect the attachment", []Attachment{
		{Name: "pixel.png", Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(string(png))), nil }},
		{Name: "notes.txt", Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("attachment note")), nil }},
	}, nil)
	if err != nil || attRec.ResultText != "local reply" || len(attRec.Attachments) != 2 {
		t.Fatalf("attachment-dir turn failed: rec=%+v err=%v", attRec, err)
	}
	select {
	case body := <-requests:
		if !strings.Contains(body, "data:image/png;base64,") {
			t.Fatalf("attachment-dir image did not reach model: %s", body)
		}
		if !strings.Contains(body, attDir) {
			t.Fatalf("attachment-dir root missing from model request: %s", body)
		}
	default:
		t.Fatal("missing model request for attachment-dir turn")
	}
	if entries, err := os.ReadDir(cleanWork); err != nil || len(entries) != 0 {
		t.Fatalf("workspace was polluted despite --attachment-dir: entries=%v err=%v", entries, err)
	}
}
