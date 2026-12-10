package obs

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"nekodispatch/cards"
	"nekodispatch/session"
)

func TestConversationTranscriptPages(t *testing.T) {
	store, live := newTestStore(t)
	root := t.TempDir()
	h := NewServer(store, live, &Conn{}, "", root, nil).Handler()
	insert := func(chat, id string) {
		t.Helper()
		rec := session.TurnRecord{ID: "s/" + id, SessionID: "s", RunID: id, StartedAt: time.UnixMilli(20), FinishedAt: time.UnixMilli(100)}
		if id == "a" {
			rec.Attachments = []session.StoredAttachment{{Name: "附录.txt", Path: "private", SHA256: "private"}}
		}
		if err := store.insertTurn(chat, rec); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"a", "b", "c"} {
		insert("one", id)
	}
	insert("other", "x")
	dir := filepath.Join(root, "s", "runs", "a")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte("{\"type\":\"input_accepted\",\"payload\":{\"content\":\"问题\"}}\n{\"type\":\"assistant_message\",\"payload\":{\"content\":\"回复\"}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	page := func(q url.Values, ids ...string) (string, []transcriptTurn) {
		t.Helper()
		q.Set("limit", "2")
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest("GET", "/api/sessions/one/messages?"+q.Encode(), nil))
		var data struct {
			Turns []transcriptTurn
			Next  string
		}
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &data) != nil {
			t.Fatalf("invalid page: %s", r.Body)
		}
		var got []string
		for _, v := range data.Turns {
			got = append(got, v.ID)
		}
		if !slices.Equal(got, ids) {
			t.Fatalf("unexpected ids: %v; expected %v", got, ids)
		}
		return data.Next, data.Turns
	}
	next, _ := page(url.Values{"through": {"s/c"}}, "s/c", "s/b")
	if next != "s/b" {
		t.Fatal(next)
	}
	insert("one", "d")
	next, rows := page(url.Values{"before": {next}}, "s/a")
	if next != "" || rows[0].StartedAt != 20 || rows[0].FinishedAt != 100 || rows[0].UserInput != "问题" || rows[0].AssistantReply != "回复" || !slices.Equal(rows[0].Attachments, []string{"附录.txt"}) {
		t.Fatalf("bad final page: %+v", rows)
	}
	_, latest := page(url.Values{"after": {"s/c"}, "through": {"s/d"}}, "s/d")
	completions, err := store.conversationCompletions(t.Context(), []cards.Conversation{{Key: "one"}, {Key: "empty"}})
	if err != nil || len(completions) != 2 || completions["one"] != latest[0].Sequence || completions["empty"] != 0 {
		t.Fatalf("unexpected conversation completions: %v, %v", completions, err)
	}
	page(url.Values{"through": {"s/x"}})
}

func TestRecordedReplyAcrossToolCalls(t *testing.T) {
	for _, tc := range []struct{ name, event, want string }{
		{"main call", `{"type":"tool_started","payload":{"tool_name":"read"}}`, ""},
		{"child call", `{"type":"tool_started","payload":{"tool_name":"read","subagent_id":"child"}}`, "预览"},
		{"final answer", `{"type":"run_done","payload":{"output":"最终结论"}}`, "最终结论"},
		{"empty final", `{"type":"run_done","payload":{"output":""}}`, ""},
		{"legacy final", `{"type":"run_done"}`, "预览"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeRun(t, root, "s", "r", []string{`{"type":"assistant_message","payload":{"content":"预览"}}`, tc.event})
			_, got := readTurnMessages(root, "s", "r")
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOutOfOrderRecordedMessages(t *testing.T) {
	for _, tc := range []struct{ name, terminal, want string }{
		{"final output", `{"output":"结论"}`, "结论"},
		{"empty final output", `{"output":""}`, ""},
		{"legacy result without output", `{}`, "答复"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeRun(t, root, "s", "r", []string{
				`{"type":"run_started","time":"2026-01-01T00:00:00Z"}`,
				`{"sequence":8,"type":"run_done","payload":` + tc.terminal + `}`,
				`{"sequence":7,"type":"assistant_message","payload":{"content":"答复"}}`,
				`{"sequence":2,"type":"input_accepted","payload":{"content":"追加"}}`,
				`{"sequence":1,"type":"input_accepted","payload":{"content":"原问题"}}`,
				`{"sequence":3,"type":"tool_started","payload":{"tool_name":"read"}}`,
			})
			user, reply := readTurnMessages(root, "s", "r")
			rec, ok := readRunRecord(root, "s", "r")
			if !ok || user != "原问题" || rec.UserInput != user || reply != tc.want || rec.AssistantReply != reply {
				t.Fatalf("history %q/%q, rebuild %q/%q", user, reply, rec.UserInput, rec.AssistantReply)
			}
		})
	}
}
