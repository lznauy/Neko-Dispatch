package router

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekodispatch/cards"
	"nekodispatch/obs"
	"nekodispatch/session"
)

// Drive the same HTTP handlers and native control frames used by the daemon.
// The fixture owns only the snapshots below the test's temporary directory.
func newCardTestPeer(t *testing.T) (root, bin string) {
	t.Helper()
	root = t.TempDir()
	t.Setenv("CARD_TEST_ROOT", root)
	bin = filepath.Join(t.TempDir(), "peer")
	script := `#!/usr/bin/env python3
import json, os, shutil, sys
root=os.environ["CARD_TEST_ROOT"]
sid=sys.argv[sys.argv.index("--resume")+1] if "--resume" in sys.argv else "session-"+str(os.getpid())
role=sys.argv[sys.argv.index("--role")+1] if "--role" in sys.argv else ""
def emit(x): print(json.dumps(x),flush=True)
if "--resume" in sys.argv:
    frame={"type":"system","subtype":"session_bound"}
    if not os.path.isdir(os.path.join(root,sid)) and "--new-if-missing" in sys.argv:
        frame.update(replaced_session_id=sid,reason="session_not_found")
        sid="session-"+str(os.getpid())
    emit(dict(frame,session_id=sid))
for line in sys.stdin:
    msg=json.loads(line)
    if msg["type"]=="control_request":
        method=msg.get("method","")
        params=msg.get("params") or {}
        if method=="initialize":
            emit({"type":"control_response","request_id":msg["request_id"],"ok":True,"result":{"protocol_version":"nekocode-headless/3","session_id":sid,"model":{"provider":"openai","model":"default"},"methods":["model.set","session.delete"]}})
        if method=="model.set":
            emit({"type":"control_response","request_id":msg["request_id"],"ok":True,"result":{"provider":"openai","model":"alt"}})
        if method=="session.delete":
            target=params["session_id"]
            if os.path.exists(os.path.join(root,"fail")):
                emit({"type":"control_response","request_id":msg["request_id"],"ok":False,"error":"busy"})
            else:
                path=os.path.join(root,target)
                if os.path.isdir(path): shutil.rmtree(path)
                emit({"type":"control_response","request_id":msg["request_id"],"ok":True,"result":{"deleted":target}})
        continue
    with open(os.path.join(root,"inputs"),"a") as f: f.write(json.dumps([sid,msg["id"],os.getcwd()])+"\n")
    with open(os.path.join(root,"role-inputs"),"a") as f: f.write(json.dumps([role,os.getcwd(),msg["content"]])+"\n")
    os.makedirs(os.path.join(root,sid),exist_ok=True)
    with open(os.path.join(root,sid,"session.json"),"w") as f: f.write("{}")
    emit({"type":"system","subtype":"init","protocol_version":"nekocode-headless/3","session_id":sid,"run_id":"r"+msg["id"],"input_id":msg["id"],"model":{"provider":"openai","model":"default"}})
    emit({"type":"result","session_id":sid,"run_id":"r"+msg["id"],"input_id":msg["id"],"ok":True,"stop_reason":"completed","result":"answer"})
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return root, bin
}

func TestCardManagementLifecycle(t *testing.T) {
	ctx := t.Context()
	data := t.TempDir()
	root, bin := newCardTestPeer(t)
	reg, err := cards.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	live := obs.NewLive()
	store, err := obs.OpenStore(ctx, data, live)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	opts := Options{Cards: reg, DataDir: data, WorkDirBase: t.TempDir(), NekocodeSessionsDir: root, Session: session.Options{Bin: bin}}
	r := New(opts, nil)
	defer func() { r.Close() }()
	r.SetObservability(store, live)
	s := obs.NewServer(store, live, nil, "secret", root, nil)
	s.SetCards(reg, obs.CardActions{SessionBindings: r.SessionBindings, BoundSession: r.BoundSession, Delete: func(ctx context.Context, key, id, sid string) error { return r.DeleteCard(ctx, key, id, sid) }, DeleteConversation: func(ctx context.Context, key, id, sid string) error { return r.DeleteConversation(ctx, key, id, sid) }, NewConversation: r.NewConversation, Ask: func(req context.Context, key, id, text string, files []session.Attachment, preview session.PreviewHandler) (session.TurnRecord, error) {
		return r.Submit(ctx, req, Submission{Source: cards.Dashboard, Key: key, CardID: id, Text: text, Attachments: files, Preview: preview})
	}})
	handler := s.Handler()
	call := func(method, path string, input any, want int) []byte {
		t.Helper()
		body, _ := json.Marshal(input)
		req := httptest.NewRequest(method, path, strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, out.Code, out.Body.String())
		}
		return out.Body.Bytes()
	}
	post := func(key, id string) string {
		t.Helper()
		call("POST", "/api/sessions/"+key+"/messages", map[string]string{"text": "hello", "cardId": id}, 200)
		if err := store.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		sid, err := r.loadSessionID(key)
		if err != nil || sid == "" {
			t.Fatalf("missing binding %q %v", sid, err)
		}
		return sid
	}
	// A restored map can predate the observation index. Both dashboard entry
	// points must use the same session ID when confirming a deletion.
	project, err := reg.RegisterWorkspace(ctx, "待移动的项目", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	restored, err := reg.CreateInWorkspace(ctx, "导入的任务", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	restoredThread, err := reg.NewConversation(ctx, restored.Key, restored.ID, "导入的对话")
	if err != nil {
		t.Fatal(err)
	}
	r.saveSessionID(restoredThread.Key, "restored-binding")
	if err := os.Mkdir(filepath.Join(root, "restored-binding"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "restored-binding", "session.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	var list struct{ Sessions []obs.SessionRow }
	if err := json.Unmarshal(call("GET", "/api/sessions", nil, 200), &list); err != nil {
		t.Fatal(err)
	}
	var listed *obs.SessionRow
	for i := range list.Sessions {
		if list.Sessions[i].ChatID == restoredThread.Key {
			listed = &list.Sessions[i]
			break
		}
	}
	if listed == nil || listed.SessionID != "restored-binding" || listed.SnapshotState != session.SnapshotPresent || listed.Card == nil || listed.Card.ID != restored.ID {
		t.Fatalf("imported thread lost its binding in the task list: %+v", listed)
	}
	// The saved session is in NekoCode's store even after its project moves.
	if err := os.Rename(project.Path, filepath.Join(t.TempDir(), "moved")); err != nil {
		t.Fatal(err)
	}
	call("DELETE", "/api/sessions/"+listed.ChatID, map[string]string{"cardId": restored.ID, "sessionId": listed.SessionID}, 204)
	if _, err := os.Stat(project.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("delete recreated the workspace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, listed.SessionID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot survived deletion: %v", err)
	}
	// A model-only worker acknowledges readiness without sending any turn/init.
	modelOnly, err := reg.Create(ctx, "未发消息")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.ChangeModel(ctx, ctx, modelOnly.Key, modelOnly.ID, "local/alt"); err != nil {
		t.Fatal(err)
	}
	if snap, ok := live.Snapshot(modelOnly.Key); !ok || snap.State != session.StateIdle || snap.Turns != 0 {
		t.Fatalf("model-only session not ready: %+v", snap)
	}
	modelPath := "/api/sessions/" + modelOnly.Key
	input := map[string]string{"cardId": modelOnly.ID, "sessionId": ""}
	release := r.reserveInput(modelOnly.Key)
	call("DELETE", modelPath, input, http.StatusConflict)
	release()
	call("DELETE", modelPath, input, http.StatusNoContent)
	call("GET", modelPath, nil, http.StatusNotFound)
	var manual cards.Card
	if err := json.Unmarshal(call("POST", "/api/sessions", map[string]string{"title": "排查"}, 201), &manual); err != nil {
		t.Fatal(err)
	}
	if manual.Source != cards.Dashboard {
		t.Fatal(manual)
	}
	path := "/api/sessions/" + manual.Key
	call("GET", path, nil, 200)
	var thread cards.Conversation
	if err := json.Unmarshal(call("POST", path+"/conversations", map[string]string{"cardId": manual.ID, "title": "第二段"}, 201), &thread); err != nil {
		t.Fatal(err)
	}
	first := post(manual.Key, manual.ID)
	second := post(thread.Key, manual.ID)
	if first == second {
		t.Fatal("manual conversations share context")
	}
	group, err := reg.EnsureGroup(ctx, "group")
	if err != nil {
		t.Fatal(err)
	}
	call("POST", "/api/sessions/group/conversations", map[string]string{"cardId": group.ID, "title": "第二段"}, 409)
	// Rename and delete individual conversations using a separate task with real
	// bindings. Rejected or interrupted deletes must leave its sibling usable.
	var single cards.Card
	if err := json.Unmarshal(call("POST", "/api/sessions", map[string]string{"title": "对话管理"}, 201), &single); err != nil {
		t.Fatal(err)
	}
	base := "/api/sessions/" + single.Key
	// The last visible conversation must survive even when a stale client submits DELETE.
	blocked := call("DELETE", base+"/conversation", map[string]string{"cardId": single.ID, "sessionId": ""}, 409)
	if !strings.Contains(string(blocked), "至少保留一段对话") {
		t.Fatalf("unexpected deletion error: %s", blocked)
	}
	var sibling cards.Conversation
	if err := json.Unmarshal(call("POST", base+"/conversations", map[string]string{"cardId": single.ID, "title": "保留"}, 201), &sibling); err != nil {
		t.Fatal(err)
	}
	rootSID := post(single.Key, single.ID)
	siblingSID := post(sibling.Key, single.ID)
	call("PATCH", base+"/conversation", map[string]string{"cardId": single.ID, "title": "重新命名"}, 204)
	call("DELETE", base+"/conversation", map[string]string{"cardId": single.ID, "sessionId": "stale"}, 409)
	call("DELETE", "/api/sessions/"+sibling.Key+"/conversation", map[string]string{"cardId": manual.ID, "sessionId": siblingSID}, 409)
	releaseThread := r.reserveInput(single.Key)
	call("DELETE", base+"/conversation", map[string]string{"cardId": single.ID, "sessionId": rootSID}, 409)
	releaseThread()
	if err := os.WriteFile(filepath.Join(root, "fail"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	removeOne := map[string]string{"cardId": single.ID, "sessionId": rootSID}
	call("DELETE", base+"/conversation", removeOne, 409)
	call("POST", base+"/messages", map[string]string{"cardId": single.ID, "text": "blocked"}, 409)
	call("DELETE", "/api/sessions/"+sibling.Key+"/conversation", map[string]string{"cardId": single.ID, "sessionId": siblingSID}, 409)
	if got := post(sibling.Key, single.ID); got != siblingSID {
		t.Fatal("sibling changed during retry")
	}
	if err := os.Remove(filepath.Join(root, "fail")); err != nil {
		t.Fatal(err)
	}
	call("DELETE", base+"/conversation", removeOne, 204)
	if _, err := os.Stat(filepath.Join(root, rootSID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("root snapshot survived", err)
	}
	if got := post(sibling.Key, single.ID); got != siblingSID {
		t.Fatal("sibling binding lost")
	}
	call("POST", base+"/messages", map[string]string{"cardId": single.ID, "text": "stale"}, 409)
	call("DELETE", "/api/sessions/"+sibling.Key+"/conversation", map[string]string{"cardId": single.ID, "sessionId": siblingSID}, 409)
	var remaining struct{ Conversations []cards.Conversation }
	if err := json.Unmarshal(call("GET", base, nil, 200), &remaining); err != nil || len(remaining.Conversations) != 1 || remaining.Conversations[0].Key == single.Key || remaining.Conversations[0].Key != sibling.Key {
		t.Fatal(remaining, err)
	}
	if got := post(remaining.Conversations[0].Key, single.ID); got != siblingSID {
		t.Fatal("refused deletion changed the remaining conversation session")
	}
	original := post("group", group.ID)
	r.Close()
	r = New(opts, nil)
	r.SetObservability(store, live)
	if err := r.ImportCards(ctx); err != nil {
		t.Fatal(err)
	}
	if id := post("group", group.ID); id != original {
		t.Fatal("restart replaced group binding")
	}
	if err := os.RemoveAll(filepath.Join(root, original)); err != nil {
		t.Fatal(err)
	}
	replaced := post("group", group.ID)
	if replaced == original {
		t.Fatal("deleted snapshot was reused")
	}
	if err := os.WriteFile(filepath.Join(root, "fail"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	del := map[string]string{"cardId": manual.ID, "sessionId": second}
	call("DELETE", "/api/sessions/"+thread.Key, del, 409)
	call("POST", path+"/messages", map[string]string{"text": "blocked", "cardId": manual.ID}, 409)
	if err := os.Remove(filepath.Join(root, "fail")); err != nil {
		t.Fatal(err)
	}
	call("DELETE", "/api/sessions/"+thread.Key, del, 204)
	call("GET", path, nil, 404)
	call("GET", "/api/sessions/"+thread.Key, nil, 404)
	for _, sid := range []string{first, second} {
		if _, err := os.Stat(filepath.Join(root, sid)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("surviving snapshot", sid)
		}
	}
	if post("group", group.ID) != replaced {
		t.Fatal("deleting manual card changed group")
	}
	del = map[string]string{"cardId": group.ID, "sessionId": replaced}
	call("DELETE", "/api/sessions/group", del, 204)
	if _, err := reg.Lookup(ctx, "group"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("group still registered", err)
	}
	if _, err := r.sessionFor(ctx, "group"); err != nil {
		t.Fatal(err)
	}
	fresh, err := reg.Lookup(ctx, "group")
	if err != nil || fresh.ID == group.ID {
		t.Fatal("group card was not recreated")
	}
	if post("group", fresh.ID) == replaced {
		t.Fatal("group session was not recreated")
	}
	call("DELETE", "/api/sessions/group", del, http.StatusConflict)
}

func TestConflictingPersistedRoutesCannotResumeSameSession(t *testing.T) {
	data := t.TempDir()
	root, bin := newCardTestPeer(t)
	reg, err := cards.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	store, err := obs.OpenStore(t.Context(), data, obs.NewLive())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	r := New(Options{Cards: reg, DataDir: data, NekocodeSessionsDir: root, Session: session.Options{Bin: bin}}, nil)
	r.SetObservability(store, store.Live)
	defer r.Close()
	const sid = "shared"
	if err := os.Mkdir(filepath.Join(root, sid), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, sid, "session.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"first", "second", "third"} {
		if _, err := reg.EnsureGroup(t.Context(), key); err != nil {
			t.Fatal(err)
		}
	}
	r.saveSessionID("first", sid)
	r.saveSessionID("second", sid)
	store.UpsertSession("third", sid, "")
	if err := store.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"third", "first", "second"} {
		if _, err := r.sessionFor(t.Context(), key); err == nil {
			t.Errorf("route %s resumed another route's session", key)
		}
	}
}

func TestManualConversationRoleOnFirstTurnAndResume(t *testing.T) {
	ctx := t.Context()
	root, bin := newCardTestPeer(t)
	dir := t.TempDir()
	reg, err := cards.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	w, err := reg.RegisterWorkspace(ctx, "test project", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	projectRole, err := reg.SelectConversationRole(ctx, "project/reviewer")
	if err != nil {
		t.Fatal(err)
	}
	task, err := reg.CreateTask(ctx, "project task", w.ID, projectRole)
	if err != nil {
		t.Fatal(err)
	}
	custom, err := reg.SaveRole(ctx, "", "Editor", "CUSTOM-INSTRUCTION", cards.RolePolicy{Package: "builtin/coder", Approval: "deny"})
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Cards: reg, DataDir: dir, NekocodeSessionsDir: root, Session: session.Options{Bin: bin}}
	rt := New(opts, nil)
	defer func() { rt.Close() }()
	child, err := rt.NewConversation(ctx, task.Key, task.ID, "editor thread", custom)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(key string) {
		t.Helper()
		if _, err := rt.AskCard(ctx, ctx, key, task.ID, "hello"); err != nil {
			t.Fatal(err)
		}
	}
	ask(task.Key)
	ask(child.Key)
	rt.Close()
	rt = New(opts, nil)
	ask(child.Key)
	ask(task.Key)
	original, err := rt.BoundSession(task.Key)
	if err != nil || original == "" {
		t.Fatal(original, err)
	}
	release := rt.reserveInput(task.Key)
	err = rt.ChangeRole(ctx, task.Key, task.ID, custom)
	release()
	if err == nil {
		t.Fatal("role changed during a submission")
	}
	if err := rt.ChangeRole(ctx, task.Key, task.ID, custom); err != nil {
		t.Fatal(err)
	}
	ask(task.Key)
	if err := rt.ChangeRole(ctx, task.Key, task.ID, cards.AgentRole{}); err != nil {
		t.Fatal(err)
	}
	ask(task.Key)
	if current, err := rt.BoundSession(task.Key); err != nil || current != original {
		t.Fatalf("changed session: %q -> %q (%v)", original, current, err)
	}
	wire, err := os.ReadFile(filepath.Join(root, "role-inputs"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(wire)), "\n")
	want := []string{"project/reviewer", "builtin/coder", "builtin/coder", "project/reviewer", "builtin/coder", ""}
	if len(lines) != len(want) {
		t.Fatal(lines)
	}
	for i, line := range lines {
		var frame []json.RawMessage
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatal(err)
		}
		if string(frame[0]) != fmt.Sprintf("%q", want[i]) || string(frame[1]) != fmt.Sprintf("%q", w.Path) || strings.Contains(string(frame[2]), "CUSTOM-INSTRUCTION") != (want[i] == "builtin/coder") {
			t.Fatal(line)
		}
	}
	if err := reg.DeleteRole(ctx, custom.ID); !errors.Is(err, cards.ErrRoleInUse) {
		t.Fatal(err)
	}
	threads, err := reg.Conversations(ctx, task)
	if err != nil || len(threads) != 2 || threads[0].RoleID != "" || threads[1].RoleID != custom.ID || threads[1].RoleName != "Editor" {
		t.Fatal(threads, err)
	}
}

func TestDeleteConversationAndCardRemovesAttachmentDir(t *testing.T) {
	ctx := t.Context()
	data := t.TempDir()
	projectDir := t.TempDir()
	root, bin := newCardTestPeer(t)
	reg, err := cards.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	live := obs.NewLive()
	store, err := obs.OpenStore(ctx, data, live)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	r := New(Options{Cards: reg, DataDir: data, NekocodeSessionsDir: root, Session: session.Options{Bin: bin}}, nil)
	defer r.Close()
	r.SetObservability(store, live)

	w, err := reg.RegisterWorkspace(ctx, "项目", projectDir)
	if err != nil {
		t.Fatal(err)
	}
	card, err := reg.CreateInWorkspace(ctx, "带附件的任务", w.ID)
	if err != nil {
		t.Fatal(err)
	}
	extra, err := reg.NewConversation(ctx, card.Key, card.ID, "第二段对话")
	if err != nil {
		t.Fatal(err)
	}
	upload := func(key string) string {
		t.Helper()
		rec, err := r.Submit(ctx, ctx, Submission{
			Source: cards.Dashboard, Key: key, CardID: card.ID, Text: "请分析",
			Attachments: []session.Attachment{{Name: "note.txt", Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("body")), nil }}},
		})
		if err != nil || len(rec.Attachments) != 1 {
			t.Fatalf("submit %s: rec=%+v err=%v", key, rec, err)
		}
		if err := store.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		sid, err := r.BoundSession(key)
		if err != nil || sid == "" {
			t.Fatalf("bound session for %s: %q %v", key, sid, err)
		}
		return sid
	}
	mainSID := upload(card.Key)
	extraSID := upload(extra.Key)

	// Workspace must remain completely clean.
	if entries, err := os.ReadDir(projectDir); err != nil || len(entries) != 0 {
		t.Fatalf("project workspace polluted: entries=%v err=%v", entries, err)
	}
	mainAtt := filepath.Join(data, "attachments", card.Key)
	extraAtt := filepath.Join(data, "attachments", extra.Key)
	if _, err := os.Stat(mainAtt); err != nil {
		t.Fatalf("missing main attachment dir: %v", err)
	}
	if _, err := os.Stat(extraAtt); err != nil {
		t.Fatalf("missing extra attachment dir: %v", err)
	}

	// Deleting one conversation removes only its own attachment directory.
	if err := r.DeleteConversation(ctx, extra.Key, card.ID, extraSID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(extraAtt); !os.IsNotExist(err) {
		t.Fatalf("deleted conversation attachment dir still exists: %v", err)
	}
	if _, err := os.Stat(mainAtt); err != nil {
		t.Fatalf("surviving conversation attachment dir was removed: %v", err)
	}

	// Deleting the card removes the remaining conversation's attachment directory.
	if err := r.DeleteCard(ctx, card.Key, card.ID, mainSID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mainAtt); !os.IsNotExist(err) {
		t.Fatalf("deleted card attachment dir still exists: %v", err)
	}
}
