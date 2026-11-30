package router

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nekodispatch/cards"
	"nekodispatch/external"
	"nekodispatch/obs"
	"nekodispatch/session"
)

// Exercise both authenticated HTTP entry points through a real router and a
// temporary NDJSON peer. Count the input frames independently of the database.
func TestExternalTicketLifecycle(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dir := t.TempDir()
	reg, err := cards.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	live := obs.NewLive()
	store, err := obs.OpenStore(ctx, dir, live)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	root, bin := newCardTestPeer(t)
	workspace := t.TempDir()
	rt := New(Options{DataDir: dir, SharedWorkDir: t.TempDir(), ExternalPolicies: map[string]ExternalPolicy{"desk": {Workspace: workspace}}, Cards: reg, Session: session.Options{Bin: bin}, NekocodeSessionsDir: root}, nil)
	defer rt.Close()
	rt.SetObservability(store, live)

	var calls atomic.Int32
	type receipt struct {
		ID     string `json:"execution_id"`
		Ticket string `json:"ticket_id"`
		Event  string `json:"event_id"`
		Result string `json:"result"`
	}
	deliveries := make(chan receipt, 10)
	callback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg receipt
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Error(err)
		}
		if r.Header.Get("Idempotency-Key") != msg.ID || r.Header.Get("Authorization") != "Bearer notify" {
			t.Error("wrong callback credentials or idempotency key")
		}
		deliveries <- msg
		if calls.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	}))
	defer callback.Close()
	sources := map[string]external.Source{"desk": {ID: "desk", Token: "inbound", CallbackURL: callback.URL, CallbackToken: "notify", Workspace: workspace}, "other": {ID: "other", Token: "other-token"}}
	svc := external.New(reg, sources, func(ctx context.Context, e cards.Execution) (session.TurnRecord, error) {
		return rt.Submit(ctx, ctx, Submission{Source: cards.External, Key: e.Key, CardID: e.CardID, InputID: e.ID, Text: e.Prompt})
	})
	wait := svc.Start(ctx)
	defer func() { cancel(); wait() }()
	panel := obs.NewServer(store, live, nil, "admin", root, nil)
	panel.SetCards(reg, obs.CardActions{SessionBindings: rt.SessionBindings, BoundSession: rt.BoundSession, Delete: rt.DeleteCard, Ask: func(req context.Context, key, id, text string, files []session.Attachment, preview session.PreviewHandler) (session.TurnRecord, error) {
		return rt.Submit(ctx, req, Submission{Source: cards.Dashboard, Key: key, CardID: id, Text: text, Attachments: files, Preview: preview})
	}})
	panel.SetExternal(svc)
	handler := panel.Handler()
	call := func(method, path, token, input string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(input))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	check := func(method, path, token, input string, code int) string {
		t.Helper()
		resp := call(method, path, token, input)
		if resp.Code != code {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, resp.Code, code, resp.Body.String())
		}
		return resp.Body.String()
	}
	const path = "/api/external/desk/executions"
	const event = `{"ticket_id":"A-1","event_id":"opened","text":"inspect"}`
	check("POST", path, "admin", event, 401)
	check("POST", path, "other-token", event, 401)
	check("POST", path, "inbound", strings.Replace(event, "}", `,"callback_url":"http://localhost"}`, 1), 400)
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { responses <- call("POST", path, "inbound", event) }()
	}
	var first cards.Execution
	codes := map[int]int{}
	for range 2 {
		resp := <-responses
		codes[resp.Code]++
		var e cards.Execution
		if err := json.Unmarshal(resp.Body.Bytes(), &e); err != nil || e.ID == "" || (first.ID != "" && e.ID != first.ID) {
			t.Fatalf("inconsistent acknowledgement: %s", resp.Body.String())
		}
		first = e
	}
	if codes[200] != 1 || codes[202] != 1 {
		t.Fatal(codes)
	}
	check("GET", "/api/external/other/executions/"+first.ID, "other-token", "", 404)
	check("POST", path, "inbound", strings.Replace(event, "inspect", "changed", 1), 409)
	waitFor := func(id, delivery string) cards.Execution {
		t.Helper()
		end := time.Now().Add(8 * time.Second)
		var e cards.Execution
		for time.Now().Before(end) {
			body := check("GET", path+"/"+id, "inbound", "", 200)
			if err := json.Unmarshal([]byte(body), &e); err != nil {
				t.Fatal(err)
			}
			if e.Delivery == delivery {
				return e
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("wanted %s, last execution %+v", delivery, e)
		return e
	}
	e := waitFor(first.ID, "failed")
	if e.Result != "answer" || e.Status != "completed" || e.Ticket != "A-1" || e.Turn == "" {
		t.Fatalf("result %+v", e)
	}
	cardPath := "/api/sessions/" + e.Key
	idBody := `{"cardId":"` + e.CardID + `"}`
	check("POST", cardPath+"/executions/"+e.ID+"/redeliver", "admin", idBody, 202)
	waitFor(e.ID, "delivered")
	for range 2 {
		msg := <-deliveries
		if msg.ID != e.ID || msg.Ticket != "A-1" || msg.Event != "opened" || msg.Result != "answer" {
			t.Fatal(msg)
		}
	}
	check("POST", cardPath+"/messages", "admin", `{"cardId":"`+e.CardID+`","text":"follow up"}`, 200)
	var second cards.Execution
	next := strings.Replace(event, "opened", "updated", 1)
	if err := json.Unmarshal([]byte(check("POST", path, "inbound", next, 202)), &second); err != nil {
		t.Fatal(err)
	}
	waitFor(second.ID, "delivered")
	if msg := <-deliveries; msg.ID != second.ID || second.CardID != e.CardID {
		t.Fatal(msg, second)
	}
	if err := store.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	var detail obs.SessionDetail
	if err := json.Unmarshal([]byte(check("GET", cardPath, "admin", "", 200)), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Executions) != 2 || detail.TurnTotal != 3 || !detail.ChatEnabled || detail.SessionID == "" {
		t.Fatalf("history or controls missing: %+v", detail)
	}
	inputs, err := os.ReadFile(filepath.Join(root, "inputs"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(inputs)), "\n")
	if len(lines) != 3 || calls.Load() != 3 {
		t.Fatalf("received %d turns, %d callbacks", len(lines), calls.Load())
	}
	for i, line := range lines {
		var frame [3]string
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatal(err)
		}
		if frame[0] != detail.SessionID || frame[2] != filepath.Join(workspace, e.Key) || (i == 0 && frame[1] != e.ID) || (i == 2 && frame[1] != second.ID) {
			t.Fatalf("misrouted input: %v", frame)
		}
	}
	check("DELETE", cardPath, "admin", `{"cardId":"`+e.CardID+`","sessionId":"`+detail.SessionID+`"}`, 204)
	if _, err := os.Stat(filepath.Join(root, detail.SessionID)); !os.IsNotExist(err) {
		t.Fatal("snapshot not deleted", err)
	}
	check("POST", path, "inbound", event, 410)
	var fresh cards.Execution
	if err := json.Unmarshal([]byte(check("POST", path, "inbound", strings.Replace(event, "opened", "reopened", 1), 202)), &fresh); err != nil || fresh.CardID == e.CardID {
		t.Fatal("missing new card", err)
	}
}
