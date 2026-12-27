package router

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekodispatch/session"
	"nekodispatch/wecom"
)

func TestDispatchImageVariantsReachHeadless(t *testing.T) {
	for _, kind := range []string{"mixed", "mixed-suffix", "mixed-middle", "quoted", "mention-only", "legacy-image"} {
		t.Run(kind, func(t *testing.T) {
			keyOne, keyTwo := mustTestKey(t), mustTestKey(t)
			originals := [][]byte{[]byte("first image"), []byte("different second image")}
			payloads := [][]byte{encryptForTest(t, originals[0], keyOne), encryptForTest(t, originals[1], keyTwo)}
			downloads := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := 0
				if r.URL.Path == "/second" {
					i = 1
				}
				_, _ = w.Write(payloads[i])
			}))
			defer downloads.Close()
			root := t.TempDir()
			bin := filepath.Join(root, "fake-nekocode")
			if err := os.WriteFile(bin, []byte(`#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      id=$(printf '%s' "$line" | grep -o '"request_id":"[^"]*"' | head -1 | cut -d'"' -f4)
      printf '{"type":"control_response","request_id":"%s","ok":true,"result":{"protocol_version":"nekocode-headless/3","session_id":"s-img","model":{"provider":"openai","model":"test"},"methods":[]}}\n' "$id"
      continue ;;
  esac
  printf '%s\n' "$line" >> received.ndjson
done
`), 0700); err != nil {
				t.Fatal(err)
			}
			r := New(Options{BotNames: testMentionNames, Session: session.Options{Bin: bin}, WorkDirBase: filepath.Join(root, "work"), DataDir: filepath.Join(root, "data")}, nil)
			defer r.Close()
			msg := wecom.Message{ID: "message-one", BotID: "bot", ChatID: "chat-one", ChatType: "group", FromUserID: "user", MsgType: "mixed", Text: "@Bot\u2005比较这两张图", Images: []wecom.Image{{URL: downloads.URL + "/first", AESKey: keyOne}, {URL: downloads.URL + "/second", AESKey: keyTwo}}}
			wantCaption := "比较这两张图"
			switch kind {
			case "mixed-suffix":
				msg.Text = "比较这两张图 @Bot"
			case "mixed-middle":
				msg.Text = "比较 @Bot 这两张图"
				wantCaption = "比较 这两张图"
			case "quoted":
				msg.MsgType = "text"
				msg.Text = "@Bot\n分析引用图片"
				msg.Images = msg.Images[:1]
				wantCaption = "分析引用图片"
			case "mention-only":
				msg.Text = "@Bot"
				msg.Images = msg.Images[:1]
				wantCaption = ""
			case "legacy-image":
				msg.MsgType = "image"
				msg.Text = ""
				msg.Images = nil
				msg.ImageURL = downloads.URL + "/first"
				msg.ImageAESKey = keyOne
				wantCaption = ""
			}
			r.Dispatch(context.Background(), nil, "request-one", msg)
			workspace, err := r.messageDir(t.Context(), msg.ChatID, "")
			if err != nil {
				t.Fatal(err)
			}
			capture := filepath.Join(workspace, "received.ndjson")
			var raw []byte
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				raw, _ = os.ReadFile(capture)
				if bytes.HasSuffix(raw, []byte("\n")) {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			var frame struct {
				Type    string `json:"type"`
				ID      string `json:"id"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
					Path string `json:"path"`
				} `json:"content"`
			}
			if err := json.Unmarshal(raw, &frame); err != nil {
				t.Fatalf("headless did not receive image blocks: %q err=%v", raw, err)
			}
			if frame.Type != "user" || frame.ID != msg.ID {
				t.Fatalf("wrong frame identity: %+v", frame)
			}
			blocks := frame.Content
			if wantCaption != "" {
				if len(blocks) == 0 || blocks[0].Type != "text" || blocks[0].Text != wantCaption {
					t.Fatalf("caption lost: %+v", blocks)
				}
				blocks = blocks[1:]
			}
			wantImages := len(msg.ImageAttachments())
			if len(blocks) != wantImages {
				t.Fatalf("image count=%d want=%d", len(blocks), wantImages)
			}
			seen := map[string]bool{}
			attDir := filepath.Join(root, "data", "attachments", msg.ChatID)
			for i, block := range blocks {
				if block.Type != "image" || !filepath.IsAbs(block.Path) || seen[block.Path] {
					t.Fatalf("invalid/overwritten attachment: %+v", block)
				}
				rel, err := filepath.Rel(attDir, block.Path)
				if err != nil || !filepath.IsLocal(rel) {
					t.Fatalf("image path %q outside attachment dir %q", block.Path, attDir)
				}
				seen[block.Path] = true
				data, err := os.ReadFile(block.Path)
				if err != nil || !bytes.Equal(data, originals[i]) {
					t.Fatalf("image %d lost its content/key: %q err=%v", i, data, err)
				}
			}
			if _, err := os.Stat(filepath.Join(workspace, "images")); !os.IsNotExist(err) {
				t.Fatalf("workspace should not contain images dir: %v", err)
			}
		})
	}
}

func TestMessageTextKeepsQuotedContext(t *testing.T) {
	msg := wecom.Message{ChatType: "group", ChatID: "chat", Text: "@Bot\u2005检查", QuotedText: "旧说明"}
	if got := messageText(normalizeMessage(msg, testMentionNames...)); got != "检查\n\n[引用消息，仅作背景]\n旧说明" {
		t.Fatalf("text=%q", got)
	}
	msg.ChatType = "single"
	if !strings.HasPrefix(messageText(normalizeMessage(msg, testMentionNames...)), "@Bot") {
		t.Fatal("private-message text was stripped")
	}
}

func TestDispatchTooManyImagesSkipsSessionAndDownloads(t *testing.T) {
	root := t.TempDir()
	r := New(Options{Session: session.Options{Bin: "/bin/cat"}, WorkDirBase: root, DataDir: t.TempDir()}, nil)
	defer r.Close()
	msg := wecom.Message{ID: "many", ChatID: "chat", ChatType: "group", MsgType: "mixed", Images: make([]wecom.Image, 9)}
	r.Dispatch(t.Context(), wecom.New("bot", "secret"), "req", msg)
	if _, err := os.Stat(filepath.Join(root, "chat")); !os.IsNotExist(err) {
		t.Fatalf("over-limit message created a workspace: %v", err)
	}
}

func TestQuotedFileCommandDoesNotBecomeImageInference(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "fake-nekocode")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec cat >/dev/null\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"@Bot /file", "@Bot /file report.pdf"} {
		r := New(Options{BotNames: testMentionNames, Session: session.Options{Bin: bin}, WorkDirBase: filepath.Join(root, "work"), DataDir: filepath.Join(root, "data")}, nil)
		msg := wecom.Message{ID: text, ChatID: "chat", ChatType: "group", MsgType: "text", Text: text, QuotedText: "旧消息", Images: []wecom.Image{{URL: "invalid", AESKey: "key"}}}
		want := strings.TrimPrefix(text, "@Bot /file")
		arg, ok := parseFileCommand(normalizeMessage(msg, testMentionNames...).Text)
		if !ok || arg != strings.TrimSpace(want) {
			t.Fatalf("command args were polluted: %q", arg)
		}
		r.Dispatch(context.Background(), wecom.New("bot", "secret"), "request", msg)
		count := len(r.sessions)
		r.Close()
		if count != 0 {
			t.Fatal("quoted image bypassed the file command and started inference")
		}
	}
}
