package external

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nekodispatch/cards"
)

func TestWebhookActivation(t *testing.T) {
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	service := New(reg, nil, nil)
	src := Source{ID: "release", Token: "fixture-token", Workspace: t.TempDir(), EventType: "build.done", Instruction: "Review this build"}
	service.Configure(src)
	h := service.Handler()
	call := func(method, path, token, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	path := "/api/hooks/release"
	body := `{"event_id":"1","event_type":"build.done","subject":"product-1","data":{"build":1}}`
	for _, check := range []struct {
		token, body string
		code        int
	}{
		{"other", body, 401}, {src.Token, strings.Replace(body, "build.done", "build.started", 1), 204}, {src.Token, `{}`, 400},
	} {
		if w := call("POST", path, check.token, check.body); w.Code != check.code {
			t.Fatalf("status %d", w.Code)
		}
	}
	initial, _ := reg.List(context.Background())
	if len(initial) != 0 {
		t.Fatal("non-matching event created a card")
	}
	first := call("POST", path, src.Token, body)
	if first.Code != http.StatusAccepted {
		t.Fatal(first.Body.String())
	}
	src.Disabled = true
	service.Configure(src)
	if w := call("POST", path, src.Token, strings.Replace(body, `"event_id":"1"`, `"event_id":"blocked"`, 1)); w.Code != 409 {
		t.Fatal("disabled hook", w.Code)
	}
	if w := call("POST", path, "wrong", body); w.Code != 401 {
		t.Fatal("disabled hook authentication", w.Code)
	}
	if w := call("GET", first.Header().Get("Location"), src.Token, ""); w.Code != 200 {
		t.Fatal("disabled hook status", w.Code)
	}
	src.Disabled = false
	src.Instruction = "Updated instruction"
	src.EventType = "build.released"
	service.Configure(src)
	retry := call("POST", path, src.Token, body)
	if retry.Code != 200 || retry.Header().Get("Location") != first.Header().Get("Location") {
		t.Fatal("replay after edit", retry.Code)
	}
	if w := call("POST", path, src.Token, strings.Replace(body, "\"build\":1", "\"build\":2", 1)); w.Code != 409 {
		t.Fatal(w.Code)
	}
	nextBody := strings.Replace(body, "build.done", src.EventType, 1)
	if w := call("POST", path, src.Token, nextBody); w.Code != 409 {
		t.Fatal("reused event ID with a different type", w.Code)
	}
	second := call("POST", path, src.Token, strings.Replace(nextBody, "\"event_id\":\"1\"", "\"event_id\":\"2\"", 1))
	if second.Code != 202 {
		t.Fatal(second.Code)
	}
	catalog, err := reg.List(context.Background())
	if err != nil || len(catalog) != 1 {
		t.Fatal("wrong card count", err)
	}
	for _, c := range catalog {
		if c.Origin != "webhook" {
			t.Fatal(c)
		}
	}
	var receipt map[string]any
	w := call("GET", first.Header().Get("Location"), src.Token, "")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt["subject"] != "product-1" || receipt["ticket_id"] != nil {
		t.Fatal("wrong receipt", w.Body.String())
	}
	if w := call("POST", "/api/external/release/executions", src.Token, `{"ticket_id":"side","event_id":"3","text":"ignored"}`); w.Code != 401 {
		t.Fatal("legacy route accepted webhook token")
	}
}

func TestConnectionRulesAndConversationOwnership(t *testing.T) {
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := t.Context()
	d, err := reg.SaveDefinition(ctx, "", 0, "Incident", "investigate", "default")
	if err != nil {
		t.Fatal(err)
	}
	src := Source{ID: "builds", Token: "fixture", Workspace: "work", Rules: []HookRule{
		{EventType: "done", Instruction: "summarize"}, {EventType: "failed", DefinitionID: d.ID, Conversation: "new"},
	}}
	if err := src.ValidateWebhook(); err != nil {
		t.Fatal(err)
	}
	service := New(reg, map[string]Source{src.ID: src}, nil)
	h := service.Handler()
	send := func(id, kind string, want int) cards.Execution {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/hooks/builds", strings.NewReader(`{"event_id":"`+id+`","event_type":"`+kind+`","subject":"job","data":{}}`))
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
		var receipt map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil {
			t.Fatal(err)
		}
		e, err := reg.Execution(ctx, src.ID, receipt["execution_id"])
		if err != nil {
			t.Fatal(err)
		}
		if receipt["conversation_key"] != e.Key || receipt["card_key"] != "ticket-"+e.CardID {
			t.Fatal("invalid receipt", receipt)
		}
		return e
	}
	a, b, c := send("1", "done", 202), send("2", "failed", 202), send("3", "done", 202)
	if a.CardID != b.CardID || a.CardID != c.CardID || a.Key == b.Key || a.Key != c.Key || !strings.Contains(b.Prompt, "investigate") || !strings.Contains(c.Prompt, "summarize") {
		t.Fatal("wrong routing", a, b, c)
	}
	src.Rules = src.Rules[:1]
	service.Configure(src)
	if retry := send("2", "failed", 200); retry.ID != b.ID || retry.Key != b.Key {
		t.Fatal("wrong retry", retry)
	}
	card, err := reg.Lookup(ctx, b.Key)
	if err != nil {
		t.Fatal(err)
	}
	convs, err := reg.Conversations(ctx, card)
	if err != nil || len(convs) != 2 {
		t.Fatal(convs, err)
	}
	src.Rules = append(src.Rules, src.Rules[0])
	if src.ValidateWebhook() == nil {
		t.Fatal("duplicate matcher accepted")
	}
}
