package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nekodispatch/cards"
	"nekodispatch/session"
)

func TestHistoryCleanupRechecksPreviewAndScopesDeletion(t *testing.T) {
	ctx := t.Context()
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	card, err := reg.Create(ctx, "Test")
	if err != nil {
		t.Fatal(err)
	}
	store, live := newTestStore(t)
	root := t.TempDir()
	srv := NewServer(store, live, nil, "test", root, nil)
	srv.SetCards(reg, CardActions{
		Ask: func(context.Context, string, string, string, []session.Attachment, session.PreviewHandler) (session.TurnRecord, error) {
			panic("unexpected send")
		},
		Delete: func(context.Context, string, string, string) error { panic("unexpected deletion") },
	})
	h := srv.Handler()
	for _, item := range []struct{ chat, run string }{{card.Key, "missing"}, {card.Key, "present"}, {card.Key, "attachment"}, {"another", "sibling"}} {
		rec := sampleTurn("sid/"+item.run, time.Now(), false)
		rec.SessionID, rec.RunID = "sid", item.run
		if item.run == "attachment" {
			rec.Attachments = []session.StoredAttachment{{Name: "notes.txt"}}
		}
		if err := store.insertTurnContext(ctx, item.chat, rec); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(root, "sid", "runs")
	if err := os.MkdirAll(filepath.Join(dir, "present"), 0700); err != nil {
		t.Fatal(err)
	}
	call := func(method, revision string, want int) []byte {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"cardId": card.ID, "revision": revision})
		req := httptest.NewRequest(method, "/api/sessions/"+card.Key+"/history-cleanup?cardId="+card.ID, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: %d %s", method, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	var preview struct {
		Turns    []cleanupTurn
		Revision string
	}
	if err := json.Unmarshal(call("GET", "", 200), &preview); err != nil || len(preview.Turns) != 1 || preview.Turns[0].ID != "sid/missing" || preview.Revision == "" {
		t.Fatal(preview, err)
	}
	if err := os.Mkdir(filepath.Join(dir, "missing"), 0700); err != nil {
		t.Fatal(err)
	}
	call("POST", preview.Revision, 409)
	if err := os.Remove(filepath.Join(dir, "missing")); err != nil {
		t.Fatal(err)
	}
	call("POST", preview.Revision, 204)
	for chat, want := range map[string]int{card.Key: 2, "another": 1} {
		d, err := store.SessionDetail(ctx, chat, 10)
		if err != nil || d.Turns != want || d.TurnTotal != want {
			t.Fatal(chat, d.Turns, d.TurnTotal, err)
		}
	}
	call("POST", preview.Revision, 409)
}
