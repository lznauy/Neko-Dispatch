package external_test

import (
	"context"
	"encoding/json"
	"fmt"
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
	"nekodispatch/router"
	"nekodispatch/session"
)

// A real default headless worker delegates to Dispatch, whose template starts a
// second real worker with a native role. Only the model endpoint is simulated.
func TestRealRoleA2ARoundTrip(t *testing.T) {
	bin := os.Getenv("REAL_NEKOCODE_BIN")
	if bin == "" {
		t.Skip("REAL_NEKOCODE_BIN unset")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DISPATCH_TEST_A2A_TOKEN", "local-fixture")
	dir := filepath.Join(home, ".nekocode")
	write := func(file, body string) {
		t.Helper()
		path := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("roles/reader/role.yaml", "schema_version: 2\nid: reader\ndescription: Fixture reader\ninstructions: ROLE-READER-FIXTURE\ntools: [builtin/read]\n")
	var roleCalls, delegations atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Role, Content string }
			Tools    []struct{ Function struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		tools := map[string]bool{}
		for _, tool := range req.Tools {
			tools[tool.Function.Name] = true
		}
		delta := map[string]any{}
		finish := "stop"
		var messages strings.Builder
		for _, m := range req.Messages {
			messages.WriteString(m.Content + "\n")
		}
		if strings.Contains(messages.String(), "ROLE-READER-FIXTURE") {
			if len(tools) != 1 || !tools["read"] || !strings.Contains(messages.String(), "review delegated text") {
				t.Error("native role instructions, tools or delegated text missing")
			}
			roleCalls.Add(1)
			delta["content"] = "verified remote artifact"
		} else if delegations.Add(1) == 1 {
			if !tools["a2a_task"] {
				t.Error("default worker missing a2a_task")
			}
			finish = "tool_calls"
			delta["tool_calls"] = []any{map[string]any{"index": 0, "id": "delegate", "type": "function", "function": map[string]string{"name": "a2a_task", "arguments": `{"action":"send","agent":"peer","text":"review delegated text"}`}}}
		} else {
			if !strings.Contains(messages.String(), "verified remote artifact") {
				for _, m := range req.Messages {
					if m.Role == "tool" {
						t.Errorf("tool returned %s", m.Content)
					}
				}
				t.Error("remote artifact missing")
			}
			delta["content"] = "delegation complete"
		}
		w.Header().Set("Content-Type", "text/event-stream")
		data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta}}})
		fmt.Fprintf(w, "data: %s\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", data, finish)
	}))
	defer model.Close()
	write("config.json", fmt.Sprintf(`{"active":"openai/test","providers":[{"name":"openai","protocol":"openai","base_url":%q,"api_key":"fixture","models":[{"name":"test","model":"gpt-4o"}]}]}`, model.URL))
	catalog, err := session.DiscoverRoles(ctx, bin, "")
	if err != nil || !catalog.CanStart("user/reader") {
		t.Fatal(catalog, err)
	}
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	role, err := reg.SaveRole(ctx, "", "Reader", "", cards.RolePolicy{Package: "user/reader"})
	if err != nil {
		t.Fatal(err)
	}
	def, err := reg.SaveDefinition(ctx, "", 0, "Review", "Review incoming task", role.ID)
	if err != nil {
		t.Fatal(err)
	}
	peer := httptest.NewUnstartedServer(nil)
	addr := "http://" + peer.Listener.Addr().String()
	src := external.Source{ID: "peer", Token: "local-fixture", PublicURL: addr + "/a2a", DefinitionID: def.ID, Workspace: t.TempDir()}
	write(".a2a.json", fmt.Sprintf(`{"agents":{"peer":{"base_url":%q,"bearer_token_env":"DISPATCH_TEST_A2A_TOKEN","wait_for_completion":true}}}`, addr))
	opts := router.Options{Cards: reg, DataDir: t.TempDir(), Session: session.Options{Bin: bin}, WorkDirBase: t.TempDir(), NekocodeSessionsDir: filepath.Join(dir, "sessions"), ExternalPolicies: map[string]router.ExternalPolicy{src.Instance(): {Workspace: src.Workspace}}}
	makeRouter := func() *router.Router { rt := router.New(opts, nil); rt.SetObservability(nil, obs.NewLive()); return rt }
	rt := makeRouter()
	defer rt.Close()
	service := external.New(reg, map[string]external.Source{src.ID: src}, func(ctx context.Context, e cards.Execution) (session.TurnRecord, error) {
		return rt.Submit(ctx, ctx, router.Submission{Source: cards.External, Key: e.Key, CardID: e.CardID, InputID: e.ID, Policy: e.Policy, Text: e.Prompt})
	})
	peer.Config.Handler = service.Handler()
	peer.Start()
	defer peer.Close()
	lifetime, stop := context.WithCancel(ctx)
	wait := service.Start(lifetime)
	defer func() { stop(); wait() }()
	card, err := reg.Create(ctx, "Caller")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := rt.AskCard(ctx, ctx, card.Key, card.ID, "delegate the review to peer")
	if err != nil || rec.ResultText != "delegation complete" || roleCalls.Load() != 1 {
		t.Fatalf("result=%q remote turns=%d err=%v", rec.ResultText, roleCalls.Load(), err)
	}
	rt.Close()
	resumed := makeRouter()
	defer resumed.Close()
	items, err := reg.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range items {
		if c.Origin != "a2a" {
			continue
		}
		rec, err := resumed.AskCard(ctx, ctx, c.Key, c.ID, "continue the review")
		if err != nil || rec.ResultText != "verified remote artifact" || roleCalls.Load() != 2 {
			t.Fatalf("resumed result=%q err=%v", rec.ResultText, err)
		}
		return
	}
	t.Fatal("missing A2A task card")
}
