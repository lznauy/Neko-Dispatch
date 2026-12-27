package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"nekodispatch/cards"
	"nekodispatch/external"
	"nekodispatch/obs"
	"nekodispatch/router"
	"nekodispatch/session"
	"nekodispatch/wecom"
)

// Both connections receive the same platform chat and message IDs, without
// aibotid. The reply must return on its own authenticated socket.
func TestConfiguredBotsRouteIndependentConversations(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	type packet struct {
		Command string            `json:"cmd"`
		Headers map[string]string `json:"headers"`
		Body    struct {
			BotID    string `json:"bot_id"`
			Secret   string `json:"secret"`
			ChatID   string `json:"chatid"`
			Markdown struct {
				Content string `json:"content"`
			} `json:"markdown"`
		} `json:"body"`
	}
	results := make(chan string, 2)
	reports := make(chan string, 2)
	downloading := make(chan struct{})
	downloadEnded := make(chan struct{})
	images := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(downloading)
		select {
		case <-r.Context().Done():
			close(downloadEnded)
		case <-ctx.Done():
		}
	}))
	defer images.Close()
	var upgrade websocket.Upgrader
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrade.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		var subscribe packet
		if ws.ReadJSON(&subscribe) != nil {
			return
		}
		id := subscribe.Body.BotID
		if subscribe.Command != "aibot_subscribe" || subscribe.Body.Secret != "secret-"+id {
			t.Error("wrong subscription")
			return
		}
		ack := func(p packet) error { return ws.WriteJSON(map[string]any{"headers": p.Headers, "errcode": 0}) }
		if ack(subscribe) != nil {
			return
		}
		if id == "two" {
			// Private messages on the group-only bot must not create a task.
			err = ws.WriteJSON(map[string]any{"cmd": "aibot_msg_callback", "headers": map[string]string{"req_id": "private"}, "body": map[string]any{
				"msgid": "private-message", "chattype": "single", "from": map[string]string{"userid": "private-user"}, "msgtype": "text", "text": map[string]string{"content": "work-two"},
			}})
			if err != nil {
				return
			}
		}
		err = ws.WriteJSON(map[string]any{"cmd": "aibot_msg_callback", "headers": map[string]string{"req_id": "request"}, "body": map[string]any{
			"msgid": "same-message", "chatid": "same-group", "chattype": "group", "msgtype": "text", "text": map[string]string{"content": "@" + id + " work-" + id},
		}})
		if err != nil {
			return
		}
		for {
			var p packet
			if ws.ReadJSON(&p) != nil {
				return
			}
			if ack(p) != nil {
				return
			}
			if p.Command == "aibot_send_msg" {
				if p.Body.ChatID == "private-user" {
					if id != "two" {
						t.Error("report sent by wrong bot")
					}
					reports <- p.Body.Markdown.Content
					continue
				}
				if p.Body.ChatID != "same-group" || p.Body.Markdown.Content != "reply-"+id {
					t.Errorf("misrouted result on %s: %+v", id, p.Body)
				}
				select {
				case results <- id:
				case <-ctx.Done():
					return
				}
				if id == "two" {
					if err := ws.WriteJSON(map[string]any{"cmd": "aibot_msg_callback", "headers": map[string]string{"req_id": "image-request"}, "body": map[string]any{
						"msgid": "image", "chatid": "same-group", "chattype": "group", "msgtype": "image", "image": map[string]string{"url": images.URL},
					}}); err != nil {
						return
					}
				}
			}
		}
	}))
	defer peer.Close()
	original := websocket.DefaultDialer
	websocket.DefaultDialer = &websocket.Dialer{NetDialTLSContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, peer.Listener.Addr().String())
	}}
	defer func() { websocket.DefaultDialer = original }()
	dir := t.TempDir()
	t.Setenv("WECOM_CONFIG", "")
	t.Setenv("WECOM_DATA_DIR", dir)
	payload := `{"channels":[{"type":"wecom","bot_id":"one","secret":"secret-one","names":["one"]}]}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := parseConfig(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "headless")
	script := `#!/bin/sh
while IFS= read -r frame; do
  case "$frame" in
    *'"method":"initialize"'*)
      id=$(printf '%s' "$frame" | grep -o '"request_id":"[^"]*"' | head -1 | cut -d'"' -f4)
      printf '{"type":"control_response","request_id":"%s","ok":true,"result":{"protocol_version":"nekocode-headless/3","session_id":"session-%s","model":{"provider":"openai","model":"test"},"methods":[]}}\n' "$id" "$$"
      continue ;;
    *'@'*) result=bad-mention ;;
    *'work-one'*) result=reply-one ;;
    *'review-instruction'*'work-two'*) result=reply-two ;;
    *) continue ;;
  esac
  echo "{\"type\":\"system\",\"subtype\":\"init\",\"protocol_version\":\"nekocode-headless/3\",\"session_id\":\"session-$$\",\"model\":{\"provider\":\"openai\",\"model\":\"test\"}}"
  echo "{\"type\":\"result\",\"session_id\":\"session-$$\",\"ok\":true,\"stop_reason\":\"completed\",\"result\":\"$result\"}"
done
`
	if err = os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	reg, err := cards.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	clients := map[string]*wecom.Client{}
	var ids []string
	for _, ch := range cfg.channels {
		clients[ch.BotID] = wecom.New(ch.BotID, ch.Secret)
		ids = append(ids, ch.BotID)
	}
	rt := router.New(router.Options{Cards: reg, Channels: clients, Session: session.Options{Bin: bin}, WorkDirBase: filepath.Join(dir, "work"), DataDir: dir}, nil)
	defer rt.Close()
	live := obs.NewLive()
	rt.SetObservability(nil, live)
	status := obs.NewConn(ids)
	manager := newChannelManager(ctx, cfg, rt, reg, status, clients, func(botID, _ string) wecom.ChatLookup {
		return func(context.Context, []string) (map[wecom.ChatRef]string, error) {
			return map[wecom.ChatRef]string{{Type: "group", ID: "same-group"}: "群-" + botID, {Type: "group", ID: "unactivated"}: "other"}, nil
		}
	})
	defer func() { cancel(); manager.close() }()
	template, err := reg.SaveDefinition(ctx, "", 0, "Review", "review-instruction", "default")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SaveChannel(ctx, obs.ChannelInput{MessageScope: "group", DefinitionID: template.ID, Type: "wecom", ID: "two", Secret: "secret-two", Names: []string{"two"}, Enabled: true}, true); err != nil {
		t.Fatal(err)
	}
	ids = append(ids, "two")
	got := map[string]bool{}
	for len(got) < 2 {
		select {
		case id := <-results:
			got[id] = true
		case <-ctx.Done():
			t.Fatal("did not receive both replies")
		}
	}
	seen := map[string]bool{}
	for _, id := range ids {
		key := reg.WeComKey(id, "same-group")
		c, err := reg.Lookup(ctx, key)
		if err != nil || c.BotID != id || c.Target != "same-group" || c.ChatType != "group" {
			t.Fatalf("card ownership: %+v %v", c, err)
		}
		for c.SourceTags["wecomGroupName"] != "群-"+id {
			select {
			case <-ctx.Done():
				t.Fatal("group name did not reach its own card", id, err)
			case <-time.After(10 * time.Millisecond):
			}
			c, err = reg.Lookup(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
		}
		sid, err := rt.BoundSession(key)
		if err != nil || sid == "" || seen[sid] {
			t.Fatal("bots share session", sid, err)
		}
		seen[sid] = true
	}
	rec := httptest.NewRecorder()
	obs.NewServer(nil, obs.NewLive(), status, "", "", nil).Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	var health struct{ WecomOnline, WecomTotal int }
	if json.Unmarshal(rec.Body.Bytes(), &health) != nil || health.WecomOnline != 2 || health.WecomTotal != 2 {
		t.Fatal(rec.Body.String())
	}
	select {
	case <-downloading:
	case <-ctx.Done():
		t.Fatal("image download did not start")
	}
	key := reg.WeComKey("two", "same-group")
	before, ok := live.Snapshot(key)
	if !ok || before.Pid == 0 {
		t.Fatal("missing headless session before disabling the channel")
	}
	// The group-only incoming rule still registers a private delivery destination.
	now := time.Now()
	err = reg.CreateSchedule(ctx, cards.ScheduleInput{Title: "weekly", Prompt: "report", NextAt: now.Unix() + 3, Destination: &cards.PrivateRecipient{Bot: "two", User: "private-user"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = reg.ActivateSchedule(ctx, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	report, err := reg.ClaimExecution(ctx, cards.ScheduleQueue, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = reg.CompleteExecution(ctx, report.ID, "completed", "weekly summary", "test-turn"); err != nil {
		t.Fatal(err)
	}
	deliverCtx, stopDelivery := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() { defer close(stopped); servePrivateDeliveries(deliverCtx, reg, manager) }()
	select {
	case body := <-reports:
		if body != "weekly summary" {
			t.Error(body)
		}
	case <-ctx.Done():
		t.Error("private report not sent")
	}
	// The peer may have written the ACK before the local read loop has consumed it.
	for ctx.Err() == nil {
		e, err := reg.Execution(ctx, cards.ScheduleQueue, report.ID)
		if err != nil || (e.Delivery != "sending" && e.Delivery != "pending") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	stopDelivery()
	<-stopped
	if e, err := reg.Execution(ctx, cards.ScheduleQueue, report.ID); err != nil || e.Delivery != "delivered" {
		t.Fatal(e, err)
	}
	if err := manager.SetChannelEnabled(ctx, "wecom", "two", false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-downloadEnded:
	case <-ctx.Done():
		t.Fatal("disabling the channel did not cancel its pending download")
	}
	if after, ok := live.Snapshot(key); !ok || after.Pid != before.Pid {
		t.Fatal("disabling the channel interrupted its headless session")
	}
	listed := manager.Channels()
	if len(listed) != 2 || listed[0].Status != "connected" || listed[0].MessageScope != "both" || listed[1].Status != "disabled" || listed[1].MessageScope != "group" {
		t.Fatal(listed)
	}
	all, err := reg.List(ctx)
	if err != nil || len(all) != 3 {
		t.Fatalf("unexpected tasks after filtered private message: %d, %v", len(all), err)
	}
	reloaded, err := parseConfig(nil, io.Discard)
	if err != nil || len(reloaded.channels) != 2 || !reloaded.channels[1].Disabled || reloaded.channels[1].MessageScope != "group" || reloaded.channels[1].Secret != "secret-two" || reloaded.channels[1].DefinitionID != template.ID {
		t.Fatal("disabled channel or secret did not persist", err)
	}

}

func TestWeComMessageScopes(t *testing.T) {
	group := wecom.Message{ChatType: "group", ChatID: "room"}
	single := wecom.Message{ChatType: "single", FromUserID: "sender"}
	for _, tc := range []struct {
		scope         string
		group, single bool
	}{{"", true, true}, {"both", true, true}, {"single", false, true}, {"group", true, false}, {"none", false, false}} {
		ch := channelConfig{MessageScope: tc.scope}
		if ch.acceptsMessage(group) != tc.group || ch.acceptsMessage(single) != tc.single ||
			ch.acceptsMessage(wecom.Message{ChatType: "group", FromUserID: "sender"}) || ch.acceptsMessage(wecom.Message{ChatType: "single"}) {
			t.Error("unexpected message selection for", tc.scope)
		}
	}
}

func TestConnectionSwitchPreservesRelativeConfigAndRuntime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	payload := `{"channels":[{"type":"webhook","id":"hook","token":"token-h","workspace":"relative","rules":[{"event_type":"ok","instruction":"test"}]},{"type":"external","id":"desk","token":"token-d","callback_url":"https://example.invalid/receipt"}]}`
	if err := os.WriteFile(path, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := parseConfig([]string{"-config", path}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	m := newChannelManager(ctx, cfg, nil, nil, obs.NewConn(nil), nil, nil)
	m.external = external.New(nil, cfg.externalSources, nil)
	for _, row := range m.Channels() {
		for _, on := range []bool{false, false, true, false} {
			if err := m.SetChannelEnabled(ctx, row.Type, row.ID, on); err != nil {
				t.Fatal(err)
			}
			for _, current := range m.Channels() {
				if current.ID == row.ID && (current.Enabled != on || (current.Status == "disabled") == on) {
					t.Fatal(current)
				}
			}
		}
	}
	again, err := parseConfig([]string{"-config", path}, io.Discard)
	if err != nil || !again.externalSources["hook"].Disabled || !again.externalSources["desk"].Disabled {
		t.Fatal("pause lost across reload", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved fileConfig
	if err := json.Unmarshal(raw, &saved); err != nil || saved.Channels[0].Workspace != "relative" || saved.Channels[0].Rules[0].EventType != "ok" || saved.Channels[1].CallbackURL != "https://example.invalid/receipt" {
		t.Fatal("toggle modified configuration", err)
	}
	if err := os.WriteFile(path, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.SetChannelEnabled(ctx, "external", "desk", true); !errors.Is(err, obs.ErrChannelConflict) {
		t.Fatal("stale file overwritten", err)
	}
}
