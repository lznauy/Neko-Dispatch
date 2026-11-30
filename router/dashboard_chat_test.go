package router

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekodispatch/obs"
	"nekodispatch/session"
)

func TestHistoryCardStartsOneProcessAcrossDashboardRequests(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "headless")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
[ "$2" = "--resume" ] && [ "$3" = "sid" ] || exit 2
echo '{"type":"system","subtype":"session_bound","session_id":"sid"}'
while IFS= read -r input; do
  echo '{"type":"system","subtype":"init","session_id":"sid"}'
  echo '{"type":"result","session_id":"sid","result":"card answer"}'
done
`), 0700); err != nil {
		t.Fatal(err)
	}
	live := obs.NewLive()
	store, err := obs.OpenStore(t.Context(), t.TempDir(), live)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	r := New(Options{Session: session.Options{Bin: bin}, DataDir: t.TempDir(), WorkDirBase: t.TempDir()}, nil)
	r.SetObservability(store, live)
	defer r.Close()
	r.saveSessionID("chat", "sid")
	store.UpsertSession("chat", "sid", "")
	if err := store.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	server := obs.NewServer(store, live, nil, "test-token", "", nil)
	server.EnableChat(func(request context.Context, id, text string) (session.TurnRecord, error) {
		return r.Ask(t.Context(), request, id, text)
	})
	h := server.Handler()
	var firstPID int
	for range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		req := httptest.NewRequest("POST", "/api/sessions/chat/messages", strings.NewReader(`{"text":"hello"}`)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		cancel()
		var output struct{ Reply string }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &output) != nil || output.Reply != "card answer" {
			t.Fatalf("unexpected card response: %d %s", w.Code, w.Body.String())
		}
		snap, ok := live.Snapshot("chat")
		if !ok || snap.Pid == 0 || (firstPID != 0 && firstPID != snap.Pid) {
			t.Fatalf("card lost its process: %+v", snap)
		}
		firstPID = snap.Pid
	}
}
