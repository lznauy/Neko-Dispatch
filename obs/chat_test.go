package obs

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"nekodispatch/session"
)

func TestCardChatAccessAndTarget(t *testing.T) {
	store := newStore(t)
	store.UpsertSession("history", "sid", "")
	if err := store.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	store.Live.Register("active", session.NewStats())
	for _, tc := range []struct {
		name, target, token, header, origin, body string
		enabled                                   bool
		status                                    int
	}{
		{"history", "history", "secret", "secret", "", `{"text":"hello"}`, true, 200},
		{"live only", "active", "secret", "secret", "", `{"text":"hello"}`, true, 200},
		{"disabled", "history", "secret", "secret", "", `{"text":"hello"}`, false, 403},
		{"unconfigured credentials", "active", "", "", "", `{"text":"hello"}`, true, 403},
		{"unauthenticated", "history", "secret", "", "", `{"text":"hello"}`, true, 401},
		{"cross origin", "history", "secret", "secret", "https://another.example", `{"text":"hello"}`, true, 403},
		{"unknown chat", "unknown", "secret", "secret", "", `{"text":"hello"}`, true, 404},
		{"unsafe ID", "sub%2Fdir", "secret", "secret", "", `{"text":"hello"}`, true, 400},
		{"empty message", "active", "secret", "secret", "", `{"text":"  "}`, true, 400},
		{"multiple messages", "active", "secret", "secret", "", `{"text":"hello"}{}`, true, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServer(store, store.Live, nil, tc.token, "", nil)
			var called bool
			if tc.enabled {
				s.EnableChat(func(_ context.Context, id, text string) (session.TurnRecord, error) {
					called = true
					if id != tc.target || text != "hello" {
						t.Fatalf("wrong destination or message: %s %s", id, text)
					}
					return session.TurnRecord{ResultText: "answer"}, nil
				})
			}
			req := httptest.NewRequest("POST", "/api/sessions/"+tc.target+"/messages", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+tc.header)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, req)
			if w.Code != tc.status || called != (tc.status == 200) {
				t.Fatalf("status=%d called=%t body=%s", w.Code, called, w.Body.String())
			}
		})
	}
}
