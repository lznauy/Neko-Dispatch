package obs

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nekodispatch/session"
)

func TestSessionCardSnapshotLifecycle(t *testing.T) {
	store := newStore(t)
	root := t.TempDir()
	dir := filepath.Join(root, "sid")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store.EnqueueTurn("chat", session.TurnRecord{ID: "sid/run_1", SessionID: "sid", FinishedAt: time.Now()})
	if err := store.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	h := NewServer(store, store.Live, nil, "", root, nil).Handler()
	check := func(want session.SnapshotFileState) {
		t.Helper()
		for _, path := range []string{"/api/sessions", "/api/sessions/chat"} {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			var detail SessionDetail
			if path == "/api/sessions" {
				var list struct{ Sessions []SessionDetail }
				if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Sessions) != 1 {
					t.Fatalf("%s: %s", path, w.Body.String())
				}
				detail = list.Sessions[0]
			} else if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
				t.Fatal(err)
			}
			if w.Code != 200 || detail.SnapshotState != want || detail.Turns != 1 || detail.Live != nil {
				t.Fatalf("%s: %+v", path, detail)
			}
		}
	}
	check(session.SnapshotMissing)
	if err := os.WriteFile(filepath.Join(dir, "session.commit.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	check(session.SnapshotIncomplete)
	if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	check(session.SnapshotPresent)
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	check(session.SnapshotUnavailable)
}

func TestSessionsPreserveOlderTaskHistory(t *testing.T) {
	store := newStore(t)
	if _, err := store.db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<501)
		INSERT INTO sessions(chat_id, session_id, created_at, last_seen, turns)
		SELECT 'chat-'||n,'session-'||n,n,n,1 FROM seq`); err != nil {
		t.Fatal(err)
	}
	rows, err := store.Sessions(t.Context())
	if err != nil || len(rows) != 501 || rows[len(rows)-1].SessionID != "session-1" {
		t.Fatalf("older task history lost: %d rows, %v", len(rows), err)
	}
}

func TestLiveWorkspaceVisibility(t *testing.T) {
	live := NewLive()
	stats := session.NewStats()
	stats.Start(123, true, 0)
	stats.SetSession("demo", map[string]any{"cwd": "/projects/demo"})
	live.Register("route", stats)
	server := NewServer(nil, live, nil, "", "", nil)
	for _, tc := range []struct {
		local       bool
		token, want string
	}{
		{false, "", ""}, {true, "", "/projects/demo"}, {false, "admin", "/projects/demo"},
	} {
		server.localOnly, server.token = tc.local, tc.token
		if got := server.liveSnapshots()[0].CWD; got != tc.want {
			t.Errorf("local=%t token configured=%t cwd=%q want %q", tc.local, tc.token != "", got, tc.want)
		}
	}
}
