package router

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"nekodispatch/session"
)

func TestDeletedIdleSessionReplacedOnNextMessage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TEST_SNAPSHOTS", root)
	old := filepath.Join(root, "old")
	if err := os.Mkdir(old, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "session.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "headless")
	script := `#!/bin/sh
id=${3:-new}
if [ "$2" = "--resume" ]; then
  if [ -d "$TEST_SNAPSHOTS/$id" ]; then
    printf '{"type":"system","subtype":"session_bound","session_id":"%s"}\n' "$id"
  else
    [ "$4" = "--new-if-missing" ] || exit 1
    printf '{"type":"system","subtype":"session_bound","session_id":"new","replaced_session_id":"%s","reason":"session_not_found"}\n' "$id"
    id=new
  fi
fi
read -r init_req || exit 1
req_id=$(printf '%s' "$init_req" | grep -o '"request_id":"[^"]*"' | head -1 | cut -d'"' -f4)
printf '{"type":"control_response","request_id":"%s","ok":true,"result":{"protocol_version":"nekocode-headless/3","session_id":"%s","model":{"provider":"openai","model":"test"},"methods":[]}}\n' "$req_id" "$id"
read -r input || exit 1
echo "{\"type\":\"system\",\"subtype\":\"init\",\"protocol_version\":\"nekocode-headless/3\",\"session_id\":\"$id\",\"run_id\":\"run_1\",\"model\":{\"provider\":\"openai\",\"model\":\"test\"}}"
echo "{\"type\":\"result\",\"session_id\":\"$id\",\"run_id\":\"run_1\",\"ok\":true,\"stop_reason\":\"completed\"}"
exec cat >/dev/null
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	r := New(Options{Session: session.Options{Bin: bin}, DataDir: t.TempDir(), NekocodeSessionsDir: root}, nil)
	defer r.Close()
	r.saveSessionID("chat", "old")

	send := func(want string) *session.Session {
		t.Helper()
		s, err := r.sessionFor(t.Context(), "chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Send(want, "hello"); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for s.Snapshot("chat").Turns == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if s.CurrentSession() != want || s.Snapshot("chat").Turns != 1 {
			t.Fatalf("wanted one turn in %s: %+v", want, s.Snapshot("chat"))
		}
		return s
	}
	first := send("old")
	if err := os.RemoveAll(old); err != nil {
		t.Fatal(err)
	}
	first.Stats().Send("in-flight")
	if _, err := r.sessionFor(t.Context(), "chat"); err == nil || first.Stats().State() != session.StateRunning {
		t.Fatal("deleted active session accepted more input or interrupted its current turn")
	}
	first.Stats().Finish(session.TurnRecord{})
	second := send("new")
	first.Wait()
	if first == second {
		t.Fatal("deleted session still routed")
	}
	if id, err := r.loadSessionID("chat"); err != nil || id != "new" {
		t.Fatalf("new binding = %q, %v", id, err)
	}
}

func TestResumeKeepsBindingAcrossStorageAndProcessFailures(t *testing.T) {
	for _, tc := range []struct{ name, script, want string }{
		{"process exit", "exit 1", "saved"},
		{"storage unavailable", `echo '{"type":"system","subtype":"error","fatal":true,"error":"offline","error_code":"session_unavailable"}'`, "saved"},
		{"corrupt", `echo '{"type":"system","subtype":"error","fatal":true,"error":"incomplete","error_code":"session_corrupt"}'`, "saved"},
		{"unconfirmed replacement", `echo '{"type":"system","subtype":"session_bound","session_id":"wrong"}'`, "saved"},
		{"unbound fatal", `echo '{"type":"system","subtype":"error","fatal":true,"error":"invalid session format"}'`, "saved"},
		{"bound fatal", `echo '{"type":"system","subtype":"init","session_id":"saved"}'
echo '{"type":"system","subtype":"error","fatal":true,"session_id":"saved"}'`, "saved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "temporarily-absent")
			bin := filepath.Join(t.TempDir(), "headless")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			r := New(Options{Session: session.Options{Bin: bin}, DataDir: t.TempDir(), NekocodeSessionsDir: root}, nil)
			defer r.Close()
			r.saveSessionID("chat", "saved")
			s, err := r.sessionFor(t.Context(), "chat")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Send("pending", "hello"); err == nil {
				t.Fatal("accepted input without resume acknowledgement")
			}
			s.Wait()
			if id, err := r.loadSessionID("chat"); err != nil || id != tc.want {
				t.Fatalf("binding = %q, %v; want %q", id, err, tc.want)
			}
		})
	}
}
