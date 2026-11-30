package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"mime"
	"nekodispatch/cards"
	"nekodispatch/session"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExecutionFileDownloadsOnlyRecordedWritesForThisTask(t *testing.T) {
	ctx := t.Context()
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	e, _, err := reg.AcceptTicket(ctx, "orders", "event", "subject", "request", "", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ClaimReady(ctx, []string{"orders"}); err != nil {
		t.Fatal(err)
	}
	other, err := reg.Create(ctx, "其他任务")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	dir := filepath.Join(root, "sid", "runs", "run")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Input and reply text, failed calls, blocked calls and other runs have no downloadable file.
	const recording = `{"type":"input_accepted","payload":{"content":"附件 secret.txt"}}
{"type":"tool_completed","run_id":"run","payload":{"tool_name":"shell","input":{"path":42}}}
{"type":"tool_completed","run_id":"run","payload":{"tool_name":"write","input":{"path":"报告.md","content":"first version"}}}
{"type":"tool_completed","run_id":"run","payload":{"tool_name":"edit","input":{"path":"报告.md"}}}
{"type":"tool_completed","run_id":"run","payload":{"tool_name":"write","is_error":true,"input":{"path":"fail","content":"no"}}}
{"type":"tool_completed","run_id":"run","payload":{"tool_name":"write","non_execution":{"id":"denied"},"input":{"path":"blocked","content":"no"}}}
{"type":"tool_completed","run_id":"other","payload":{"tool_name":"write","input":{"path":"wrong","content":"no"}}}
{"type":"tool_completed","session_id":"sid","run_id":"run","payload":{"tool_name":"write","input":{"path":"报告/周报.txt","content":"周报\r\n成功"}}}
{"type":"assistant_message","payload":{"content":"报告在 /etc/passwd"}}
`
	if err = os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(recording), 0600); err != nil {
		t.Fatal(err)
	}
	store, live := newTestStore(t)
	rec := sampleTurn("sid/run", time.Now(), false)
	rec.SessionID, rec.RunID = "sid", "run"
	if err = store.insertTurnContext(ctx, e.Key, rec); err != nil {
		t.Fatal(err)
	}
	if err = reg.CompleteExecution(ctx, e.ID, "completed", "报告已写入", rec.ID); err != nil {
		t.Fatal(err)
	}
	s := NewServer(store, live, nil, "test", root, nil)
	s.SetCards(reg, CardActions{})
	handler := s.Handler()
	get := func(route, file string, auth bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/api/sessions/"+route+"/executions/"+e.ID+file, nil)
		if auth {
			req.Header.Set("Authorization", "Bearer test")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	if w := get(e.Key, "", false); w.Code != 401 {
		t.Fatal(w.Code)
	}
	w := get(e.Key, "", true)
	var result struct {
		Files    []writtenFile
		Recorded bool
	}
	if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 || !result.Recorded || len(result.Files) != 2 || result.Files[0].ID != "" || result.Files[1].ID == "" {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	file := "/files/" + result.Files[1].ID
	if w = get(other.Key, file, true); w.Code != 404 {
		t.Fatal(w.Code)
	}
	w = get(e.Key, file, true)
	typ, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
	if err != nil || w.Code != 200 || typ != "attachment" || params["filename"] != "周报.txt" || !bytes.Equal(w.Body.Bytes(), []byte("周报\r\n成功")) {
		t.Fatal(w.Code, w.Body.String(), params, err)
	}
	if w = get(e.Key, "/files/anything", true); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if err = os.Remove(filepath.Join(dir, "events.jsonl")); err != nil {
		t.Fatal(err)
	}
	if w = get(e.Key, "", true); w.Code != 200 || !strings.Contains(w.Body.String(), "报告已写入") || !strings.Contains(w.Body.String(), `"recorded":false`) {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestHandoffHTTPUsesSelectedRecordingAndSurvivesLostResponse(t *testing.T) {
	ctx := t.Context()
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	role, err := reg.CreateRole(ctx, "复核", "复核周报")
	if err != nil {
		t.Fatal(err)
	}
	def, err := reg.SaveDefinition(ctx, "", 0, "周报", "生成周报", role.ID)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := reg.RunDefinition(ctx, def.ID, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	e, err := reg.ClaimReady(ctx, []string{cards.ScheduleQueue})
	if err != nil || e.ID != parent {
		t.Fatal(e, err)
	}
	store, live := newTestStore(t)
	root := t.TempDir()
	dir := filepath.Join(root, "session", "runs", "run")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	recording := filepath.Join(dir, "events.jsonl")
	if err = os.WriteFile(recording, []byte(`{"type":"tool_completed","run_id":"run","payload":{"tool_name":"write","input":{"path":"草稿.txt","content":"草稿版本甲"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	rec := sampleTurn("session/run", time.Now(), false)
	rec.SessionID, rec.RunID = "session", "run"
	if err = store.insertTurnContext(ctx, e.Key, rec); err != nil {
		t.Fatal(err)
	}
	if err = reg.CompleteExecution(ctx, e.ID, "completed", "原始草稿", rec.ID); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, live, nil, "test", root, nil)
	srv.SetCards(reg, CardActions{})
	h := srv.Handler()
	wakes := 0
	srv.SetDefinitionWake(func() { wakes++ })
	path := "/api/sessions/" + e.Key + "/executions/" + parent
	in := cards.HandoffInput{CardID: e.CardID, RoleID: role.ID, RequestID: uuid.NewString()}
	request := func(method, route string, want int) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, route, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer test")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("wanted %d, got %d: %s", want, w.Code, w.Body.String())
		}
		return w
	}
	request("POST", path+"/handoffs", 403)
	srv.SetCards(reg, CardActions{Ask: func(context.Context, string, string, string, []session.Attachment, session.PreviewHandler) (session.TurnRecord, error) {
		panic("handoffs must enqueue")
	}, Delete: func(context.Context, string, string, string) error { return nil },
		WorkspacePath: func(cards.Card) (string, bool, error) { return root, false, nil },
		RolePackages: func(_ context.Context, dir string) (session.RoleCatalog, error) {
			if dir != root {
				t.Fatalf("handoff used wrong workspace %q", dir)
			}
			return session.RoleCatalog{Roles: []session.RolePackage{{ID: "builtin/coder", Main: true}, {ID: "project/reader", Main: true}}}, nil
		}})
	var source struct{ Files []writtenFile }
	if err = json.Unmarshal(request("GET", path, 200).Body.Bytes(), &source); err != nil || len(source.Files) != 1 {
		t.Fatal(source, err)
	}
	in.FileIDs = []string{strings.Repeat("0", 64)}
	request("POST", path+"/handoffs", 409)
	in.FileIDs = []string{source.Files[0].ID}
	accepted := request("POST", path+"/handoffs", 202).Body.String()
	if err = os.Remove(recording); err != nil {
		t.Fatal(err)
	}
	if retried := request("POST", path+"/handoffs", 200).Body.String(); accepted != retried || wakes != 1 {
		t.Fatal(accepted, retried, wakes)
	}
	in.Note = "变更要求"
	request("POST", path+"/handoffs", 409)
	in.RequestID = uuid.NewString()
	request("POST", path+"/handoffs", 409)
	queued, err := reg.ClaimReady(ctx, []string{cards.HandoffQueue})
	if err != nil || !strings.Contains(queued.Prompt, "草稿版本甲") {
		t.Fatal(queued, err)
	}
	in.FileIDs = nil
	for _, selector := range []string{"builtin/coder", "project/reader", "project/other"} {
		in.RequestID = uuid.NewString()
		in.RoleID = selector
		if selector == "project/other" {
			request("POST", path+"/handoffs", 400)
			continue
		}
		var receipt cards.HandoffReceipt
		if err := json.Unmarshal(request("POST", path+"/handoffs", 202).Body.Bytes(), &receipt); err != nil {
			t.Fatal(err)
		}
		p, err := reg.ExecutionPolicy(ctx, receipt.ID)
		if err != nil || p.Package != selector {
			t.Fatal(p, err)
		}
	}

}
