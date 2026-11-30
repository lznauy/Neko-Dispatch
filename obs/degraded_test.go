package obs

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"nekodispatch/session"
)

func TestServerWithoutStoreKeepsLiveEndpoints(t *testing.T) {
	live := NewLive()
	stats := session.NewStats()
	stats.Send("message")
	live.Register("chat", stats)
	handler := NewServer(nil, live, nil, "", "", nil).Handler()
	for _, path := range []string{"/healthz", "/metrics", "/api/overview", "/api/sessions", "/api/sessions/chat", "/api/sessions/chat/activities", "/api/turns", "/api/events"} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			if path == "/api/overview" {
				var v Overview
				if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
					t.Fatal(err)
				}
				if v.LiveSessions != 1 || v.ActiveTurns != 1 {
					t.Fatalf("missing live state: %+v", v)
				}
			}
			if path == "/healthz" {
				var v map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
					t.Fatal(err)
				}
				if v["storageError"] == "" {
					t.Fatal("missing storage failure")
				}
			}
		})
	}
}
