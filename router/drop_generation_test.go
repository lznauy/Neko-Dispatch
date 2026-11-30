package router

import (
	"testing"
	"nekodispatch/session"
)

func TestFailedOldSendDoesNotDropReplacement(t *testing.T) {
	r := New(Options{}, nil)
	old := session.New(session.Options{}, nil)
	replacement := session.New(session.Options{}, nil)
	r.sessions["chat"] = &entry{sess: replacement, chatID: "chat"}
	// A failed send belongs to old; the routing slot has already been replaced
	// while its caller was sending the failure notice over the network.
	r.dropSession("chat", old)
	if got := r.sessions["chat"]; got == nil || got.sess != replacement {
		t.Fatal("old send failure removed replacement session")
	}
}

func TestFailedCurrentSendDropsSession(t *testing.T) {
	r := New(Options{}, nil)
	current := session.New(session.Options{}, nil)
	r.sessions["chat"] = &entry{sess: current, chatID: "chat"}
	r.dropSession("chat", current)
	if r.Count() != 0 {
		t.Fatal("failed current session is still routed")
	}
	if err := current.Send("message", "test"); err == nil || err.Error() != "session closed" {
		t.Fatalf("failed session was not closed: %v", err)
	}
}
