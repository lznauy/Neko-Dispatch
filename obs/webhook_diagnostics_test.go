package obs

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"nekodispatch/cards"
	"nekodispatch/external"
)

func TestWebhookPreviewAndReceipts(t *testing.T) {
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := t.Context()
	project, err := reg.RegisterWorkspace(ctx, "Project A", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	def, err := reg.SaveDefinition(ctx, "", 0, "Release review", "review the release", "default")
	if err != nil {
		t.Fatal(err)
	}
	src := external.Source{ID: "one", Token: "inbound", Workspace: t.TempDir(), WorkspaceID: project.ID,
		Rules: []external.HookRule{{EventType: "release", DefinitionID: def.ID, Conversation: "new"}}}
	other := src
	other.ID, other.Token = "two", "second-token"
	service := external.New(reg, map[string]external.Source{src.ID: src, other.ID: other}, nil)
	server := NewServer(nil, NewLive(), nil, "dashboard", "", nil)
	server.SetExternal(service)
	h := server.Handler()
	call := func(method, path, body, token string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w.Body.Bytes()
	}
	const diag = "/api/sources/webhooks/one/"
	const hook = "/api/hooks/one"
	const body = `{"event_id":"1","event_type":"release","subject":"main","data":{"private":"sample-secret-data","n":9007199254740993}}`
	preview := func(sample, outcome string) cards.WebhookPlan {
		t.Helper()
		var p cards.WebhookPlan
		if err := json.Unmarshal(call("POST", diag+"preview", sample, "dashboard", 200), &p); err != nil || p.Outcome != outcome {
			t.Fatalf("preview %+v, %v; wanted %s", p, err, outcome)
		}
		return p
	}
	receipts := func(source string) []cards.WebhookReceipt {
		t.Helper()
		raw := call("GET", "/api/sources/webhooks/"+source+"/receipts", "", "dashboard", 200)
		if strings.Contains(string(raw), "sample-secret-data") || strings.Contains(string(raw), src.Token) {
			t.Fatalf("sensitive receipt %s", raw)
		}
		var rows []cards.WebhookReceipt
		if err := json.Unmarshal(raw, &rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	call("POST", diag+"preview", body, src.Token, 401)
	call("GET", diag+"receipts", "", src.Token, 401)
	call("POST", hook, body, "dashboard", 401)
	call("POST", diag+"preview", "{}", "dashboard", 400)
	call("POST", diag+"preview", body+" {}", "dashboard", 400)
	call("POST", diag+"preview", strings.Replace(body, "sample-secret-data", strings.Repeat("a", 129<<10), 1), "dashboard", 400)
	call("POST", "/api/sources/webhooks/missing/preview", body, "dashboard", 404)
	unmatched := strings.Replace(body, `"release"`, `"no-match"`, 1)
	if p := preview(unmatched, "unmatched"); len(p.Expected) != 1 || p.Expected[0] != "release" || p.EventType != "no-match" {
		t.Fatal(p)
	}
	p := preview(body, "accepted")
	if p.Conversation != "initial" || p.CardKey != "" || p.CardTitle != "main" || p.WorkspacePath != project.Path || p.WorkspaceName != project.Name || p.Template != def.Title || p.Version != def.Version || p.Agent != def.AgentName || p.Instruction != def.Instruction {
		t.Fatal(p)
	}
	if tasks, err := reg.List(ctx); err != nil || len(tasks) != 0 || len(receipts("one")) != 0 {
		t.Fatal("preview mutated state", tasks, err)
	}
	call("POST", hook, unmatched, src.Token, 204)
	call("POST", hook, "{}", src.Token, 400)
	var first, child map[string]string
	if err := json.Unmarshal(call("POST", hook, body, src.Token, 202), &first); err != nil {
		t.Fatal(err)
	}
	next := strings.Replace(body, `"event_id":"1"`, `"event_id":"2"`, 1)
	src.WorkspaceID = ""
	service.Configure(src)
	if p := preview(next, "accepted"); p.Conversation != "new" || p.CardKey != first["card_key"] || p.WorkspacePath != project.Path {
		t.Fatal(p)
	}
	if err := json.Unmarshal(call("POST", hook, next, src.Token, 202), &child); err != nil {
		t.Fatal(err)
	}
	if child["card_key"] != first["card_key"] || child["conversation_key"] == first["conversation_key"] {
		t.Fatal(first, child)
	}
	src.Rules = []external.HookRule{{EventType: "update", Instruction: "summarize"}}
	service.Configure(src)
	if p := preview(strings.ReplaceAll(strings.Replace(next, `"2"`, `"3"`, 1), "release", "update"), "accepted"); p.Conversation != "continue" || p.Instruction != "summarize" {
		t.Fatal(p)
	}
	if p := preview(next, "duplicate"); p.ExecutionID != child["execution_id"] || p.CardKey != first["card_key"] {
		t.Fatal(p)
	}
	call("POST", hook, next, src.Token, 200)
	conflict := strings.Replace(next, "9007199254740993", "9007199254740992", 1)
	preview(conflict, "id_conflict")
	call("POST", hook, conflict, src.Token, 409)
	src.Disabled = true
	service.Configure(src)
	preview(next, "disabled")
	call("POST", hook, next, src.Token, 409)
	rows := receipts("one")
	want := []string{"disabled", "id_conflict", "duplicate", "accepted", "accepted", "invalid", "unmatched"}
	if len(rows) != len(want) || len(receipts("two")) != 0 {
		t.Fatal(rows)
	}
	for i, r := range rows {
		if r.Outcome != want[i] || r.At <= 0 {
			t.Fatal(rows)
		}
	}
	if rows[2].ExecutionID != child["execution_id"] || rows[2].CardKey != first["card_key"] || rows[2].Code != 200 {
		t.Fatal(rows[2])
	}
	src.Disabled = false
	service.Configure(src)
	if err := reg.MarkDeleting(ctx, first["card_id"], ""); err != nil {
		t.Fatal(err)
	}
	if err := reg.FinishDelete(ctx, first["card_id"]); err != nil {
		t.Fatal(err)
	}
	preview(body, "deleted")
	call("POST", hook, body, src.Token, 410)
	if older := receipts("one")[3]; older.CardKey != "" || older.ExecutionID != "" {
		t.Fatal("stale result link", older)
	}
}
