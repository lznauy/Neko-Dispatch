package external

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"nekodispatch/cards"
	"nekodispatch/session"
)

func TestA2AAdmissionAndResults(t *testing.T) {
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	role, err := reg.SaveRole(ctx, "", "Reader", "", cards.RolePolicy{Package: "user/reader", Approval: "deny"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := reg.SaveDefinition(ctx, "", 0, "Review", "review carefully", role.ID)
	if err != nil {
		t.Fatal(err)
	}
	src := Source{ID: "desk", Token: "fixture-token", PublicURL: "https://desk.example/a2a", Workspace: t.TempDir(), DefinitionID: d.ID}
	var runs atomic.Int32
	s := New(reg, map[string]Source{src.ID: src}, func(_ context.Context, e cards.Execution) (session.TurnRecord, error) {
		if e.Policy != role.RolePolicy || !strings.Contains(e.Prompt, d.Instruction) || !strings.Contains(e.Prompt, "incoming text") {
			return session.TurnRecord{}, fmt.Errorf("wrong execution policy or prompt")
		}
		runs.Add(1)
		return session.TurnRecord{ResultText: "reviewed"}, nil
	})
	h := s.Handler()
	call := func(method, path, token, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/a2a+json")
		req.Header.Set("A2A-Version", "1.0")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s returned %d: %s", method, path, w.Code, w.Body.String())
		}
		return w
	}
	card := call("GET", "/.well-known/agent-card.json", "", "", 200)
	if !strings.Contains(card.Body.String(), src.PublicURL) || strings.Contains(card.Body.String(), src.Token) {
		t.Fatal(card.Body.String())
	}
	const path = "/a2a/message:send"
	body := `{"message":{"role":"ROLE_USER","messageId":"one","parts":[{"text":"incoming text"}]},"configuration":{"returnImmediately":true}}`
	for _, invalid := range []struct {
		workspace, template, feedback string
	}{
		{workspace: "missing-workspace", feedback: "工作区"},
		{template: "missing-template", feedback: "模板"},
	} {
		config := src
		config.WorkspaceID, config.DefinitionID = invalid.workspace, invalid.template
		s.Configure(config)
		reply := call("POST", path, src.Token, body, http.StatusConflict)
		if !strings.Contains(reply.Body.String(), "FAILED_PRECONDITION") || !strings.Contains(reply.Body.String(), invalid.feedback) {
			t.Fatal(reply.Body.String())
		}
	}
	s.Configure(src)
	call("POST", path, "admin", body, 401)
	call("POST", "/api/external/desk/executions", src.Token, body, 401)
	call("POST", path, src.Token, strings.Replace(body, `"text":"incoming text"`, `"data":{}`, 1), 400)
	task := func(w *httptest.ResponseRecorder) *a2a.Task {
		t.Helper()
		var res struct{ Task *a2a.Task }
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.Task == nil || res.Task.ID == "" {
			t.Fatalf("task response %s", w.Body.String())
		}
		return res.Task
	}
	first := task(call("POST", path, src.Token, body, 200))
	if first.Status.State != a2a.TaskStateSubmitted || first.ContextID == "" {
		t.Fatal(first)
	}
	replay := task(call("POST", path, src.Token, body, 200))
	if replay.ID != first.ID || replay.ContextID != first.ContextID {
		t.Fatal("retry duplicated work")
	}
	call("POST", path, src.Token, strings.Replace(body, "incoming text", "other", 1), 409)
	withdraw := strings.Replace(body, "one", "withdraw", 1)
	withdrawn := task(call("POST", path, src.Token, withdraw, 200))
	cancelPath := "/a2a/tasks/" + string(withdrawn.ID) + ":cancel"
	for range 2 {
		w := call("POST", cancelPath, src.Token, "{}", 200)
		if !strings.Contains(w.Body.String(), "TASK_STATE_CANCELED") {
			t.Fatal(w.Body.String())
		}
	}
	wait := s.Start(ctx)
	defer func() { cancel(); wait() }()
	done := task(call("POST", path, src.Token, strings.Replace(body, "true", "false", 1), 200))
	if done.Status.State != a2a.TaskStateCompleted || len(done.Artifacts) != 1 || done.Artifacts[0].Parts[0].Text() != "reviewed" {
		t.Fatal(done)
	}
	call("GET", "/a2a/tasks/"+string(first.ID), src.Token, "", 200)
	call("GET", "/a2a/tasks/missing", src.Token, "", 404)
	next := strings.Replace(body, `"messageId":"one"`, fmt.Sprintf(`"messageId":"two","contextId":%q`, first.ContextID), 1)
	second := task(call("POST", path, src.Token, strings.Replace(next, "true", "false", 1), 200))
	rows, err := reg.List(ctx)
	if second.ID == first.ID || second.ContextID != first.ContextID || runs.Load() != 2 || err != nil || len(rows) != 2 {
		t.Fatalf("continuation %v, runs=%d cards=%+v err=%v", second, runs.Load(), rows, err)
	}
	for _, c := range rows {
		if c.Origin != "a2a" {
			t.Fatal(c)
		}
	}
	src.Disabled = true
	s.Configure(src)
	call("GET", "/.well-known/agent-card.json", "", "", http.StatusNotFound)
	call("POST", path, src.Token, body, 409)
}
