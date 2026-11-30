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
	requested := make(chan string, 10)
	pause := make(chan struct{}, 1)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		requested <- body.Model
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
	settings := []byte(fmt.Sprintf(`{"active":"openai/main","providers":[{"name":"openai","protocol":"openai","base_url":%q,"api_key":"local-test","models":[{"name":"main","model":"gpt-4o"},{"name":"alt","model":"gpt-4o-mini"}]}]}`, upstream.URL))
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
	change := func(name string) {
		t.Helper()
		if err := r.ChangeModel(ctx, ctx, c.Key, c.ID, name); err != nil {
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
	checkRequest := func(want string) {
		t.Helper()
		select {
		case m := <-requested:
			if m != want {
				t.Fatalf("requested %q, want %q", m, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	turn := func(key, model string) {
		t.Helper()
		if err := ask(key); err != nil {
			t.Fatal(err)
		}
		checkRequest(model)
	}
	change("openai/alt")
	turn(c.Key, "gpt-4o-mini")
	turn(child.Key, "gpt-4o")
	bound, err := r.BoundSession(c.Key)
	if err != nil || bound == "" {
		t.Fatalf("missing session binding: %q, %v", bound, err)
	}
	r.Close()
	r = makeRouter()
	pause <- struct{}{}
	done := make(chan error, 1)
	go func() { done <- ask(c.Key) }()
	checkRequest("gpt-4o-mini")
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
	turn(c.Key, "gpt-4o")
	pref, err := reg.ModelPreference(ctx, c.Key, c.ID)
	if err != nil || pref != "" {
		t.Fatalf("reset preference %q, %v", pref, err)
	}
	r.Close()
	after, err := os.ReadFile(configPath)
	if err != nil || !bytes.Equal(settings, after) {
		t.Fatalf("NekoCode config changed: %v", err)
	}
}
