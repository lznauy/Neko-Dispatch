package router

import (
	"nekodispatch/obs"
	"nekodispatch/session"
)

// chatObserver binds one session's observation callbacks to its chat identity
// and forwards lifecycle events to the router's single sink. Live state itself
// lives in session.Stats; this adapter only adds chat-scoped persistence.
type chatObserver struct {
	r      *Router
	chatID string
	live   *obs.Live
	stats  *session.Stats
	store  *obs.Store
}

func (r *Router) newObserver(chatID string, live *obs.Live, stats *session.Stats) *chatObserver {
	r.obsMu.Lock()
	store := r.store
	r.obsMu.Unlock()
	if live != nil {
		live.Register(chatID, stats)
	}
	return &chatObserver{r: r, chatID: chatID, live: live, stats: stats, store: store}
}

// SessionStarted records that a subprocess came up, and whether it continues an
// earlier conversation. Without this the event log only ever showed processes
// disappearing, never appearing.
func (o *chatObserver) SessionStarted(pid int, resumed bool) {
	detail := "new"
	if resumed {
		detail = "resumed"
	}
	o.r.emit("session_started", o.chatID, detail)
}

// SessionID records the binding in SQLite so history survives a restart.
func (o *chatObserver) SessionID(id string, init map[string]any) {
	model, _ := init["model"].(string)
	if o.store != nil {
		o.r.mu.Lock()
		defer o.r.mu.Unlock()
		if current := o.r.sessions[o.chatID]; current != nil && current.sess.Stats() == o.stats {
			o.store.UpsertSession(o.chatID, id, model)
		}
	}
}

// TurnFinished persists the settled turn; session.Stats has already folded its
// usage into the monotonic in-memory totals.
func (o *chatObserver) TurnFinished(rec session.TurnRecord) {
	if o.store != nil {
		o.store.EnqueueTurn(o.chatID, rec)
	}
}

func (o *chatObserver) SessionExited(err error, expected bool) {
	detail := "expected"
	if !expected && err != nil {
		detail = err.Error()
	}
	o.r.emit("session_exited", o.chatID, detail)
	// Drop the process from the live registry: a snapshot of an exited
	// subprocess would otherwise mask the persisted history forever. Matching
	// on identity keeps a replaced process from evicting its successor.
	if o.live != nil {
		o.live.ForgetSession(o.chatID, o.stats)
	}
}
