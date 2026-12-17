package obs

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nekodispatch/cards"
	"nekodispatch/session"
)

func TestTurnHandlingPersistsAcrossReplayAndKeepsFailureMetrics(t *testing.T) {
	ctx := t.Context()
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	store, live := newTestStore(t)
	srv := NewServer(store, live, nil, "test", "", nil)
	h := srv.Handler()
	put := func(id, body string, status int) {
		t.Helper()
		req := httptest.NewRequest("PUT", "/api/turns/"+id+"/handling", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer test")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s: %d %s", id, w.Code, w.Body.String())
		}
	}
	now := time.Now()
	fail := sampleTurn("failed", now, true)
	for _, rec := range []session.TurnRecord{fail, sampleTurn("other", now, true), sampleTurn("ok", now, false)} {
		if err := store.insertTurn("chat", rec); err != nil {
			t.Fatal(err)
		}
	}
	put("failed", `{"handled":true}`, 403)
	srv.SetCards(reg, CardActions{Ask: func(context.Context, string, string, string, []session.Attachment, session.PreviewHandler) (session.TurnRecord, error) {
		panic("unexpected send")
	}, Delete: func(context.Context, string, string, string) error { panic("unexpected deletion") }})
	put("ok", `{"handled":true}`, 404)
	put("failed", `{}`, 400)
	put("failed", `{"handled":true}`, 204)
	put("failed", `{"handled":true}`, 204)
	if err := store.insertTurn("chat", fail); err != nil {
		t.Fatal(err)
	}
	check := func(pending int) {
		t.Helper()
		ov, err := store.Overview(ctx, now.Add(-time.Hour), now.Add(time.Hour), 12)
		if err != nil || ov.FailedTurns != 2 || ov.PendingFailedTurns != pending {
			t.Fatalf("overview %d %d %v", ov.FailedTurns, ov.PendingFailedTurns, err)
		}
		list, total, err := store.Turns(ctx, TurnQuery{PendingFailures: true})
		if err != nil || total != pending || len(list) != pending || pending == 1 && list[0].ID != "other" {
			t.Fatal(list, total, err)
		}
	}
	check(1)
	put("failed", `{"handled":false}`, 204)
	check(2)
}

func TestInterruptRequiresMatchingCard(t *testing.T) {
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	card, err := reg.Create(t.Context(), "Task")
	if err != nil {
		t.Fatal(err)
	}
	store, live := newTestStore(t)
	srv := NewServer(store, live, nil, "test", "", nil)
	h := srv.Handler()
	post := func(id string, status int) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/sessions/"+card.Key+"/interrupt", strings.NewReader(`{"cardId":"`+id+`","userUuid":"u","runId":"r"}`))
		req.Header.Set("Authorization", "Bearer test")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	post(card.ID, 403)
	calls := 0
	srv.SetCards(reg, CardActions{Interrupt: func(ctx context.Context, key, user, run string) error {
		calls++
		if key != card.Key || user != "u" || run != "r" {
			t.Fatal(key, user, run)
		}
		return nil
	}})
	post("other", 409)
	post(card.ID, 204)
	if calls != 1 {
		t.Fatal(calls)
	}
}
