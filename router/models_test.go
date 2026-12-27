package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nekodispatch/cards"
	"nekodispatch/obs"
	"nekodispatch/session"
)

// Use the installed headless binary against a local provider. Check the actual
// wire model as well as the saved preference: either can look right on its own.
func TestRealConversationModelIsolation(t *testing.T) {
	bin := os.Getenv("REAL_NEKOCODE_BIN")
	if bin == "" {
		t.Skip("REAL_NEKOCODE_BIN unset")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	type wireReq struct {
		Model           string `json:"model"`
		ReasoningEffort string `json:"reasoning_effort"`
	}
	requested := make(chan wireReq, 10)
	pause := make(chan struct{}, 1)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body wireReq
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		requested <- body
		select {
		case <-pause:
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		default:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".nekocode")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	settings := []byte(fmt.Sprintf(`{"active":"openai/main","providers":[{"name":"openai","protocol":"openai","base_url":%q,"api_key":"local-test","models":[{"name":"main","model":"gpt-5","reasoning_effort":"medium"},{"name":"alt","model":"gpt-4o-mini"}]}]}`, upstream.URL))
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, settings, 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	c, err := reg.Create(ctx, "测试卡片")
	if err != nil {
		t.Fatal(err)
	}
	child, err := reg.NewConversation(ctx, c.Key, c.ID, "第二个对话")
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Cards: reg, DataDir: t.TempDir(), WorkDirBase: t.TempDir(), NekocodeSessionsDir: filepath.Join(dir, "sessions"), Session: session.Options{Bin: bin}}
	live := obs.NewLive()
	makeRouter := func() *Router { r := New(opts, nil); r.SetObservability(nil, live); return r }
	r := makeRouter()
	defer func() { r.Close() }()
	catalog, err := r.Models(ctx)
	if err != nil || catalog.Active != "openai/main" || len(catalog.Models) != 2 || r.Count() != 0 {
		t.Fatalf("catalog=%+v err=%v workers=%d", catalog, err, r.Count())
	}
	if len(catalog.Models[0].ReasoningEfforts) == 0 || catalog.Models[0].ReasoningEffort != "medium" {
		t.Fatalf("expected reasoning metadata on gpt-5: %+v", catalog.Models[0])
	}
	change := func(name string) {
		t.Helper()
		if err := r.ChangeModel(ctx, ctx, c.Key, c.ID, name); err != nil {
			t.Fatal(err)
		}
	}
	changeEffort := func(effort string) {
		t.Helper()
		if _, err := r.ChangeModelSelection(ctx, ctx, c.Key, c.ID, nil, &effort); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(key string) error {
		rec, err := r.AskCard(ctx, ctx, key, c.ID, "reply with OK")
		if err == nil && rec.IsError {
			return fmt.Errorf("turn failed: %s", rec.Error)
		}
		return err
	}
	checkRequest := func(wantModel, wantEffort string) {
		t.Helper()
		select {
		case got := <-requested:
			if got.Model != wantModel || got.ReasoningEffort != wantEffort {
				t.Fatalf("requested %+v, want model=%q effort=%q", got, wantModel, wantEffort)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	turn := func(key, model, effort string) {
		t.Helper()
		if err := ask(key); err != nil {
			t.Fatal(err)
		}
		checkRequest(model, effort)
	}
	// Override effort on the default model; sibling conversation stays on config default.
	changeEffort("high")
	turn(c.Key, "gpt-5", "high")
	turn(child.Key, "gpt-5", "medium")
	// Restart must replay the saved effort on the root conversation.
	r.Close()
	r = makeRouter()
	turn(c.Key, "gpt-5", "high")
	// Switching to explicit auto overrides the non-empty config default.
	changeEffort("auto")
	turn(c.Key, "gpt-5", "")
	// Resetting effort restores the model's configured default (medium).
	changeEffort("")
	turn(c.Key, "gpt-5", "medium")
	// Switch model and verify restart + busy guard + reset back to default model.
	change("openai/alt")
	turn(c.Key, "gpt-4o-mini", "")
	turn(child.Key, "gpt-5", "medium")
	bound, err := r.BoundSession(c.Key)
	if err != nil || bound == "" {
		t.Fatalf("missing session binding: %q, %v", bound, err)
	}
	r.Close()
	r = makeRouter()
	pause <- struct{}{}
	done := make(chan error, 1)
	go func() { done <- ask(c.Key) }()
	checkRequest("gpt-4o-mini", "")
	err = r.ChangeModel(ctx, ctx, c.Key, c.ID, "openai/main")
	close(release)
	if err == nil {
		t.Fatal("switch accepted during turn")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if after, err := r.BoundSession(c.Key); err != nil || after != bound {
		t.Fatalf("resume changed conversation: %q %v", after, err)
	}
	// Turn settlement may follow the foreground result by a few milliseconds.
	for liveState, ok := live.Snapshot(c.Key); ok && liveState.State == session.StateRunning; liveState, ok = live.Snapshot(c.Key) {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond * 10)
	}
	change("")
	turn(c.Key, "gpt-5", "medium")
	pref, err := reg.ConversationModelPreference(ctx, c.Key, c.ID)
	if err != nil || pref != (cards.ConversationModel{}) {
		t.Fatalf("reset preference %+v, %v", pref, err)
	}
	r.Close()
	after, err := os.ReadFile(configPath)
	if err != nil || !bytes.Equal(settings, after) {
		t.Fatalf("NekoCode config changed: %v", err)
	}
}

func TestReasoningEffortSwitchingReplayAndReset(t *testing.T) {
	ctx := t.Context()
	logPath := filepath.Join(t.TempDir(), "rpc.jsonl")
	bin := filepath.Join(t.TempDir(), "fake-nekocode")
	script := fmt.Sprintf(`#!/usr/bin/env python3
import json, os, sys
log_path = %q
if len(sys.argv) >= 4 and sys.argv[1:4] == ["model", "list", "--json"]:
    print(json.dumps({
        "active": "openai/main",
        "models": [
            {"name": "openai/main", "model": "gpt-5", "reasoning_effort": "medium", "reasoning_efforts": ["low", "medium", "high"]},
            {"name": "openai/fast", "model": "gpt-4o-mini"},
        ],
    }))
    sys.exit(0)
state = {"model": "openai/main", "effort": "medium"}
defaults = {"openai/main": "medium", "openai/fast": ""}
efforts = dict(defaults)
if "--resume" in sys.argv:
    sid = sys.argv[sys.argv.index("--resume") + 1]
    print(json.dumps({"type": "system", "subtype": "session_bound", "session_id": sid}), flush=True)
for line in sys.stdin:
    msg = json.loads(line)
    if msg["type"] == "control_request" and msg.get("method") == "initialize":
        if os.environ.get("SIMULATE_LEGACY_PEER") == "1":
            print(json.dumps({"type": "control_response", "request_id": msg["request_id"], "ok": False, "error": "unsupported protocol_version; expected nekocode-headless/2"}), flush=True)
            continue
        print(json.dumps({"type": "control_response", "request_id": msg["request_id"], "ok": True, "result": {"protocol_version": "nekocode-headless/3", "session_id": "s1", "model": {"provider": "openai", "model": state["model"], "reasoning_effort": state["effort"]}, "methods": ["model.set", "observe.run"]}}), flush=True)
        continue
    if msg["type"] == "control_request" and msg.get("method") == "model.set":
        req = msg.get("params") or {}
        with open(log_path, "a") as f:
            f.write(json.dumps(req) + "\n")
        if "model" in req:
            target = "openai/main" if req["model"] == "" else req["model"]
        else:
            target = state["model"]
        if "reasoning_effort" in req:
            raw = req["reasoning_effort"]
            if raw == "":
                effort = defaults.get(target, "")
            elif raw == "auto":
                effort = ""
            else:
                if target == "openai/fast":
                    print(json.dumps({"type": "control_response", "request_id": msg["request_id"], "ok": False, "error": "unsupported effort"}), flush=True)
                    continue
                effort = raw
            efforts[target] = effort
        state["model"] = target
        state["effort"] = efforts.get(target, "")
        print(json.dumps({"type": "control_response", "request_id": msg["request_id"], "ok": True, "result": {"provider": "openai", "model": state["model"], "reasoning_effort": state["effort"]}}), flush=True)
        continue
    if msg["type"] == "user":
        with open(log_path, "a") as f:
            f.write(json.dumps({"turn": state}) + "\n")
        print(json.dumps({"type": "system", "subtype": "init", "protocol_version": "nekocode-headless/3", "session_id": "s1", "run_id": "r1", "input_id": msg["id"], "model": {"provider": "openai", "model": state["model"], "reasoning_effort": state["effort"]}}), flush=True)
        print(json.dumps({"type": "result", "session_id": "s1", "run_id": "r1", "input_id": msg["id"], "ok": True, "stop_reason": "completed", "result": "ok"}), flush=True)
`, logPath)
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	c, err := reg.Create(ctx, "思考强度")
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Cards: reg, DataDir: t.TempDir(), WorkDirBase: t.TempDir(), Session: session.Options{Bin: bin}}
	live := obs.NewLive()
	r := New(opts, nil)
	r.SetObservability(nil, live)
	defer func() { r.Close() }()

	high := "high"
	pref, err := r.ChangeModelSelection(ctx, ctx, c.Key, c.ID, nil, &high)
	if err != nil || pref != (cards.ConversationModel{ReasoningEffort: "high"}) {
		t.Fatalf("set effort high: pref=%+v err=%v", pref, err)
	}
	if snap, ok := live.Snapshot(c.Key); !ok || snap.ReasoningEffort != "high" {
		t.Fatalf("live snapshot effort = %+v (%t)", snap, ok)
	}
	// Switching model resets effort to the new model's default.
	fast := "openai/fast"
	pref, err = r.ChangeModelSelection(ctx, ctx, c.Key, c.ID, &fast, nil)
	if err != nil || pref != (cards.ConversationModel{Model: "openai/fast", ReasoningEffort: ""}) {
		t.Fatalf("switch model: pref=%+v err=%v", pref, err)
	}
	// Switching back to openai/main in the same process resets its earlier in-process "high" override to config default "medium".
	main := "openai/main"
	pref, err = r.ChangeModelSelection(ctx, ctx, c.Key, c.ID, &main, nil)
	if err != nil || pref != (cards.ConversationModel{Model: "openai/main", ReasoningEffort: ""}) {
		t.Fatalf("switch back to main: pref=%+v err=%v", pref, err)
	}
	if snap, ok := live.Snapshot(c.Key); !ok || snap.ReasoningEffort != "medium" {
		t.Fatalf("expected reset to configured default medium, got %+v", snap)
	}
	// Explicit auto overrides config default medium and survives router restart.
	auto := "auto"
	pref, err = r.ChangeModelSelection(ctx, ctx, c.Key, c.ID, nil, &auto)
	if err != nil || pref != (cards.ConversationModel{Model: "openai/main", ReasoningEffort: "auto"}) {
		t.Fatalf("set auto: pref=%+v err=%v", pref, err)
	}
	r.Close()
	r = New(opts, nil)
	r.SetObservability(nil, live)
	if rec, err := r.AskCard(ctx, ctx, c.Key, c.ID, "hello"); err != nil || rec.IsError {
		t.Fatalf("replay turn failed: %+v %v", rec, err)
	}
	if snap, ok := live.Snapshot(c.Key); !ok || snap.ReasoningEffort != "" {
		t.Fatalf("replayed auto effort = %+v", snap)
	}
	// Source-driven executions overriding the model must not inherit an incompatible manual effort.
	if _, err := r.ChangeModelSelection(ctx, ctx, c.Key, c.ID, nil, &high); err != nil {
		t.Fatal(err)
	}
	if rec, err := r.Submit(ctx, ctx, Submission{Source: cards.Dashboard, Key: c.Key, CardID: c.ID, InputID: "exec-1", Text: "run", Policy: cards.RolePolicy{Model: "openai/fast"}}); err != nil || rec.IsError {
		t.Fatalf("source override failed with saved manual effort: %+v %v", rec, err)
	}
	// Legacy peer ignoring reasoning_effort must fail instead of silently succeeding.
	r.Close()
	t.Setenv("SIMULATE_LEGACY_PEER", "1")
	r = New(opts, nil)
	r.SetObservability(nil, live)
	if _, err := r.ChangeModelSelection(ctx, ctx, c.Key, c.ID, &main, &high); err == nil {
		t.Fatal("legacy peer silently accepted reasoning_effort")
	}
}
